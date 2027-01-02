/*
 * Copyright (C) 2020-2022, IrineSistiana
 *
 * This file is part of mosdns-neo.
 *
 * mosdns-neo is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * mosdns-neo is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package dynamic_domain_set

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AdguardTeam/urlfilter"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/pkg/matcher/domain"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/data_provider"
	"go.uber.org/zap"
)

const PluginType = "dynamic_domain_set"

const (
	defaultTimeoutSeconds    = 30
	maxTimeoutSeconds        = 300
	minUpdateIntervalSeconds = 60
	maxUpdateIntervalSeconds = 315360000
	maxFetchWorkers          = 4
)

func init() {
	coremain.RegNewPluginFunc(PluginType, Init, func() any { return new(Args) })
}

func Init(bp *coremain.BP, args any) (any, error) {
	p, err := NewDynamicDomainSet(args.(*Args), Opts{
		Logger:     bp.L(),
		MetricsTag: bp.Tag(),
	})
	if err != nil {
		return nil, err
	}
	if err := p.RegMetricsTo(prometheus.WrapRegistererWithPrefix(PluginType+"_", bp.M().GetMetricsReg())); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("failed to register metrics, %w", err)
	}
	p.start()
	return p, nil
}

type Args struct {
	// Files is a list of remote HTTP(S) URLs serving AdGuard DNS filtering rules.
	Files []string `yaml:"files"`
	// UpdateInterval is the refresh interval in seconds. Zero (default) loads
	// the lists only at startup; positive values enable periodic refresh.
	UpdateInterval int `yaml:"update_interval"`
	// Timeout is the per-source download timeout in seconds.
	Timeout int `yaml:"timeout"`
}

func (a *Args) init() {
	utils.SetDefaultNum(&a.Timeout, defaultTimeoutSeconds)
}

func (a *Args) validate() error {
	if len(a.Files) == 0 {
		return errors.New("files must not be empty")
	}
	for i, raw := range a.Files {
		if _, err := parseSourceURL(raw); err != nil {
			return fmt.Errorf("files[%d]: %w", i, err)
		}
	}
	if a.UpdateInterval != 0 &&
		(a.UpdateInterval < minUpdateIntervalSeconds || a.UpdateInterval > maxUpdateIntervalSeconds) {
		return fmt.Errorf("invalid update_interval %d: must be 0 or in [%d, %d]",
			a.UpdateInterval, minUpdateIntervalSeconds, maxUpdateIntervalSeconds)
	}
	if a.Timeout < 1 || a.Timeout > maxTimeoutSeconds {
		return fmt.Errorf("invalid timeout %d: must be in [1, %d]", a.Timeout, maxTimeoutSeconds)
	}
	return nil
}

type Opts struct {
	Logger     *zap.Logger
	MetricsTag string
}

type sourceState struct {
	index        int
	url          *url.URL
	label        string
	text         string
	rules        int
	etag         string
	lastModified string
	hasText      bool
}

type sourceOutcome struct {
	notModified  bool
	text         string
	rules        int
	etag         string
	lastModified string
	err          error
}

var (
	_ data_provider.DomainMatcherProvider = (*DynamicDomainSet)(nil)
	_ domain.Matcher[struct{}]            = (*DynamicDomainSet)(nil)
)

// DynamicDomainSet provides a hot-reloadable AdGuard-rule-based domain matcher.
type DynamicDomainSet struct {
	args     *Args
	logger   *zap.Logger
	timeout  time.Duration
	interval time.Duration
	client   *http.Client

	sources []sourceState
	metrics *metricSet

	snapshot   atomic.Pointer[snapshot]
	resultPool sync.Pool

	lastSuccessUnix atomic.Int64
	rulesCurrent    atomic.Int64

	ctx       context.Context
	cancel    context.CancelFunc
	startOnce sync.Once
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func NewDynamicDomainSet(args *Args, opts Opts) (*DynamicDomainSet, error) {
	args.init()
	if err := args.validate(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &DynamicDomainSet{
		args:     args,
		logger:   logger,
		timeout:  time.Duration(args.Timeout) * time.Second,
		interval: time.Duration(args.UpdateInterval) * time.Second,
		client:   newHTTPClient(),
		sources:  make([]sourceState, len(args.Files)),
		ctx:      ctx,
		cancel:   cancel,
	}
	for i, raw := range args.Files {
		u, err := parseSourceURL(raw)
		if err != nil {
			_ = d.Close()
			return nil, fmt.Errorf("files[%d]: %w", i, err)
		}
		d.sources[i] = sourceState{
			index: i,
			url:   u,
			label: sourceLabel(i, u),
		}
	}
	d.metrics = newMetricSet(opts.MetricsTag, d)
	if err := d.refresh(ctx, true); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

// GetDomainMatcher returns the stable proxy matcher captured by qname/cname.
func (d *DynamicDomainSet) GetDomainMatcher() domain.Matcher[struct{}] {
	return d
}

// Match reports whether the AdGuard DNS engine would block hostname s.
func (d *DynamicDomainSet) Match(s string) (struct{}, bool) {
	snap := d.snapshot.Load()
	if snap == nil {
		return struct{}{}, false
	}
	host := domain.NormalizeDomain(s)
	if host == "" {
		return struct{}{}, false
	}

	res, _ := d.resultPool.Get().(*urlfilter.DNSResult)
	if res == nil {
		res = &urlfilter.DNSResult{}
	}
	req := urlfilter.DNSRequest{Hostname: host}
	matched := snap.engine.MatchRequestInto(&req, res)
	blocked := false
	if matched {
		if res.NetworkRule != nil {
			blocked = !res.NetworkRule.Whitelist
		} else {
			blocked = len(res.HostRulesV4) > 0 || len(res.HostRulesV6) > 0
		}
	}
	res.Reset()
	d.resultPool.Put(res)
	return struct{}{}, blocked
}

func (d *DynamicDomainSet) RegMetricsTo(r prometheus.Registerer) error {
	for _, c := range d.metrics.collectors() {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

// start launches the periodic refresh loop. It is a no-op when update_interval
// is zero (startup-only mode).
func (d *DynamicDomainSet) start() {
	if d.interval <= 0 {
		return
	}
	d.startOnce.Do(func() {
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			ticker := time.NewTicker(d.interval)
			defer ticker.Stop()
			for {
				select {
				case <-d.ctx.Done():
					return
				case <-ticker.C:
					if err := d.refresh(d.ctx, false); err != nil && d.ctx.Err() == nil {
						d.logger.Warn("failed to refresh dynamic domain set", zap.Error(err))
					}
				}
			}
		}()
	})
}

func (d *DynamicDomainSet) Close() error {
	d.closeOnce.Do(func() {
		d.cancel()
		d.wg.Wait()
		d.client.CloseIdleConnections()
	})
	return nil
}

func (d *DynamicDomainSet) refresh(ctx context.Context, initial bool) error {
	d.metrics.refreshTotal.Inc()
	failed, err := d.refreshCycle(ctx, initial)
	if failed && ctx.Err() == nil {
		d.metrics.refreshErrTotal.Inc()
	}
	return err
}

func (d *DynamicDomainSet) refreshCycle(ctx context.Context, initial bool) (failed bool, err error) {
	jobs := make([]sourceJob, len(d.sources))
	for i := range d.sources {
		s := &d.sources[i]
		jobs[i] = sourceJob{
			index:        i,
			url:          s.url,
			etag:         s.etag,
			lastModified: s.lastModified,
			hasText:      s.hasText,
		}
	}
	outcomes := d.fetchAll(ctx, jobs, initial)
	if err := ctx.Err(); err != nil {
		return false, err
	}

	proposed := make([]string, len(d.sources))
	for i := range d.sources {
		proposed[i] = d.sources[i].text
	}
	changed := initial
	var sourceErrs []error
	for i := range outcomes {
		out := outcomes[i]
		if out.err != nil {
			// During initial load, a failing source cancels the remaining
			// in-flight fetches; do not report those cancellations as failures.
			if errors.Is(out.err, context.Canceled) && ctx.Err() == nil {
				continue
			}
			failed = true
			d.metrics.sourceFetchErr.WithLabelValues(sourceLabelValue(i)).Inc()
			d.logger.Warn("failed to load dynamic domain set source",
				zap.String("source", d.sources[i].label), zap.Error(out.err))
			sourceErrs = append(sourceErrs, fmt.Errorf("%s: %w", d.sources[i].label, out.err))
			continue
		}
		if !out.notModified && out.text != d.sources[i].text {
			changed = true
		}
		if !out.notModified {
			proposed[i] = out.text
		}
	}
	if initial && len(sourceErrs) > 0 {
		return true, fmt.Errorf("initial load failed: %w", errors.Join(sourceErrs...))
	}

	var newSnap *snapshot
	if initial || changed {
		newSnap, err = buildSnapshot(proposed)
		if err != nil {
			return true, fmt.Errorf("build DNS engine: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	now := time.Now().Unix()
	for i := range outcomes {
		out := outcomes[i]
		if out.err != nil {
			continue
		}
		s := &d.sources[i]
		if out.notModified {
			if out.etag != "" {
				s.etag = out.etag
			}
			if out.lastModified != "" {
				s.lastModified = out.lastModified
			}
		} else {
			s.text = out.text
			s.rules = out.rules
			s.etag = out.etag
			s.lastModified = out.lastModified
			s.hasText = true
			d.metrics.sourceRules.WithLabelValues(sourceLabelValue(i)).Set(float64(out.rules))
		}
		d.metrics.sourceLastSuccess.WithLabelValues(sourceLabelValue(i)).Set(float64(now))
	}

	if newSnap != nil {
		d.snapshot.Store(newSnap)
		d.rulesCurrent.Store(int64(newSnap.rules))
	}
	if !failed {
		d.lastSuccessUnix.Store(now)
	}
	return failed, nil
}

func (d *DynamicDomainSet) fetchAll(ctx context.Context, jobs []sourceJob, cancelOnErr bool) []sourceOutcome {
	outcomes := make([]sourceOutcome, len(jobs))
	if len(jobs) == 0 {
		return outcomes
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobCh := make(chan int)
	workers := min(len(jobs), maxFetchWorkers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for idx := range jobCh {
				out := d.fetchOne(fetchCtx, jobs[idx])
				outcomes[idx] = out
				if cancelOnErr && out.err != nil {
					cancel()
				}
			}
		}()
	}
	for i := range jobs {
		jobCh <- i
	}
	close(jobCh)
	wg.Wait()
	return outcomes
}

func (d *DynamicDomainSet) fetchOne(ctx context.Context, job sourceJob) sourceOutcome {
	out, err := fetchSource(ctx, d.client, job, d.timeout, maxResponseBytes)
	if err != nil {
		return sourceOutcome{err: err}
	}
	if out.notModified {
		return sourceOutcome{
			notModified:  true,
			etag:         out.etag,
			lastModified: out.lastModified,
		}
	}
	if looksLikeHTML(out.text) {
		return sourceOutcome{err: errors.New("response looks like HTML")}
	}
	rules := countDNSRules(out.text, sourceListID(job.index))
	if rules == 0 {
		return sourceOutcome{err: errors.New("response has no usable DNS rules")}
	}
	return sourceOutcome{
		text:         out.text,
		rules:        rules,
		etag:         out.etag,
		lastModified: out.lastModified,
	}
}
