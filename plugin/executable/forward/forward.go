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

package fastforward

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/upstream"
	"github.com/tangge233/mosdns-neo/pkg/upstream/bootstrap"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

const PluginType = "forward"

func init() {
	coremain.RegNewPluginFunc(PluginType, Init, func() any { return new(Args) })
	sequence.MustRegExecQuickSetup(PluginType, quickSetup)
}

const (
	AlgorithmRandom   = "random"
	AlgorithmSerial   = "serial"
	AlgorithmParallel = "parallel"

	AlgorithmRTTWeighted         = "rtt_weighted"
	AlgorithmSuccessRateWeighted = "success_rate_weighted"
	AlgorithmSmartWeighted       = "smart_weighted"

	defaultParallelConcurrent = 3
	defaultLearningRate       = 0.2
	defaultConcurrentWhenLow  = 1
	defaultLowWeightRatio     = 0.5
	defaultQueryTimeout       = time.Second * 10
)

// AlgorithmArgs holds parameters for the selected algorithm. Fields that do not
// apply to that algorithm are ignored.
type AlgorithmArgs struct {
	Concurrent        *int     `yaml:"concurrent"`          // parallel only, >0, default 3
	LearningRate      *float64 `yaml:"learning_rate"`       // weighted only, (0,1], default 0.2
	ConcurrentWhenLow *int     `yaml:"concurrent_when_low"` // weighted only, >=0, default 1; 0 disables hedging
	LowWeightRatio    *float64 `yaml:"low_weight_ratio"`    // weighted only, (0,1], default 0.5
}

type Args struct {
	Upstreams     []UpstreamConfig `yaml:"upstreams"`
	Algorithm     string           `yaml:"algorithm"` // random(default)|serial|parallel|rtt_weighted|success_rate_weighted|smart_weighted
	AlgorithmArgs *AlgorithmArgs   `yaml:"algorithm_args"`

	// Global options.
	Socks5        string `yaml:"socks5"`
	SoMark        int    `yaml:"so_mark"`
	BindToDevice  string `yaml:"bind_to_device"`
	Bootstrap     string `yaml:"bootstrap"`
	BootstrapExec string `yaml:"bootstrap_exec"`
	BootstrapVer  int    `yaml:"bootstrap_version"`
}

type UpstreamConfig struct {
	Tag         string  `yaml:"tag"`
	Addr        string  `yaml:"addr"` // Required.
	DialAddr    string  `yaml:"dial_addr"`
	IdleTimeout int     `yaml:"idle_timeout"`
	QPS         float64 `yaml:"qps"`
	Burst       int     `yaml:"burst"`

	// Deprecated: This option has no affect.
	// TODO: (v6) Remove this option.
	MaxConns           int  `yaml:"max_conns"`
	EnablePipeline     bool `yaml:"enable_pipeline"`
	EnableHTTP3        bool `yaml:"enable_http3"`
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`

	Socks5        string `yaml:"socks5"`
	SoMark        int    `yaml:"so_mark"`
	BindToDevice  string `yaml:"bind_to_device"`
	Bootstrap     string `yaml:"bootstrap"`
	BootstrapExec string `yaml:"bootstrap_exec"`
	BootstrapVer  int    `yaml:"bootstrap_version"`
}

func Init(bp *coremain.BP, args any) (any, error) {
	f, err := NewForward(args.(*Args), Opts{
		Logger:       bp.L(),
		MetricsTag:   bp.Tag(),
		Manager:      bp.M(),
		QueryTimeout: bp.M().QueryTimeout(),
	})
	if err != nil {
		return nil, err
	}
	if err := f.RegisterMetricsTo(prometheus.WrapRegistererWithPrefix(PluginType+"_", bp.M().GetMetricsReg())); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

var _ sequence.Executable = (*Forward)(nil)
var _ sequence.QuickConfigurableExec = (*Forward)(nil)

type Forward struct {
	args             *Args
	selection        selectionConfig
	queryTimeout     time.Duration
	rnd              func() float64 // nil means rand.Float64; overridable for deterministic tests.
	logger           *zap.Logger
	us               []*upstreamWrapper
	tag2Upstream     map[string]*upstreamWrapper // for fast tag lookup only.
	metricsTag       string
	requestsTotal    *prometheus.CounterVec
	rateLimitedTotal *prometheus.CounterVec
}

type selectionConfig struct {
	algorithm         string
	parallel          int
	learningRate      float64
	concurrentWhenLow int
	lowWeightRatio    float64
}

type Opts struct {
	Logger       *zap.Logger
	MetricsTag   string
	Manager      *coremain.MosdnsNeo
	QueryTimeout time.Duration
}

// normalizeSelection resolves the effective selection configuration. Fields in
// algorithm_args that do not apply to the selected algorithm are ignored.
func normalizeSelection(algorithm string, aa *AlgorithmArgs) (selectionConfig, error) {
	algorithm = strings.ToLower(strings.TrimSpace(algorithm))
	if algorithm == "" {
		algorithm = AlgorithmRandom
	}
	switch algorithm {
	case AlgorithmRandom, AlgorithmSerial:
		return selectionConfig{algorithm: algorithm, learningRate: defaultLearningRate}, nil
	case AlgorithmParallel:
		cfg := selectionConfig{
			algorithm:    algorithm,
			parallel:     defaultParallelConcurrent,
			learningRate: defaultLearningRate,
		}
		if aa != nil && aa.Concurrent != nil {
			v := *aa.Concurrent
			if v <= 0 {
				return selectionConfig{}, fmt.Errorf("invalid algorithm_args concurrent %d: must be > 0", v)
			}
			cfg.parallel = v
		}
		return cfg, nil
	case AlgorithmRTTWeighted, AlgorithmSuccessRateWeighted, AlgorithmSmartWeighted:
		cfg := selectionConfig{
			algorithm:         algorithm,
			learningRate:      defaultLearningRate,
			concurrentWhenLow: defaultConcurrentWhenLow,
			lowWeightRatio:    defaultLowWeightRatio,
		}
		if aa != nil {
			if aa.LearningRate != nil {
				v := *aa.LearningRate
				if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1 {
					return selectionConfig{}, fmt.Errorf("invalid algorithm_args learning_rate %v: must be in (0, 1]", v)
				}
				cfg.learningRate = v
			}
			if aa.ConcurrentWhenLow != nil {
				v := *aa.ConcurrentWhenLow
				if v < 0 {
					return selectionConfig{}, fmt.Errorf("invalid algorithm_args concurrent_when_low %d: must be >= 0", v)
				}
				cfg.concurrentWhenLow = v
			}
			if aa.LowWeightRatio != nil {
				v := *aa.LowWeightRatio
				if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1 {
					return selectionConfig{}, fmt.Errorf("invalid algorithm_args low_weight_ratio %v: must be in (0, 1]", v)
				}
				cfg.lowWeightRatio = v
			}
		}
		return cfg, nil
	default:
		return selectionConfig{}, fmt.Errorf("invalid algorithm %q", algorithm)
	}
}

// NewForward inits a Forward from given args.
// args must contain at least one upstream.
func NewForward(args *Args, opt Opts) (*Forward, error) {
	if len(args.Upstreams) == 0 {
		return nil, errors.New("no upstream is configured")
	}
	if opt.Logger == nil {
		opt.Logger = zap.NewNop()
	}

	selection, err := normalizeSelection(args.Algorithm, args.AlgorithmArgs)
	if err != nil {
		return nil, err
	}
	queryTimeout := opt.QueryTimeout
	if queryTimeout <= 0 {
		queryTimeout = defaultQueryTimeout
	}

	f := &Forward{
		args:         args,
		selection:    selection,
		queryTimeout: queryTimeout,
		logger:       opt.Logger,
		tag2Upstream: make(map[string]*upstreamWrapper),
		metricsTag:   opt.MetricsTag,
	}
	f.initMetrics()

	applyGlobal := func(c *UpstreamConfig) {
		utils.SetDefaultString(&c.Socks5, args.Socks5)
		utils.SetDefaultUnsignNum(&c.SoMark, args.SoMark)
		utils.SetDefaultString(&c.BindToDevice, args.BindToDevice)
		if strings.TrimSpace(c.Bootstrap) == "" && strings.TrimSpace(c.BootstrapExec) == "" {
			c.Bootstrap = args.Bootstrap
			c.BootstrapExec = args.BootstrapExec
		}
		utils.SetDefaultUnsignNum(&c.BootstrapVer, args.BootstrapVer)
	}

	type resolvedConfig struct {
		cfg      UpstreamConfig
		resolver bootstrap.Resolver
	}
	execResolvers := make(map[string]bootstrap.Resolver)
	configs := make([]resolvedConfig, 0, len(args.Upstreams))

	for i := range args.Upstreams {
		c := args.Upstreams[i]
		if len(c.Addr) == 0 {
			return nil, fmt.Errorf("#%d upstream invalid args, addr is required", i)
		}
		applyGlobal(&c)

		if math.IsNaN(c.QPS) || math.IsInf(c.QPS, 0) || c.QPS < 0 {
			return nil, fmt.Errorf("#%d upstream invalid args, invalid qps %v", i, c.QPS)
		}
		if c.Burst < 0 {
			return nil, fmt.Errorf("#%d upstream invalid args, invalid burst %d", i, c.Burst)
		}
		if c.QPS > 0 && c.Burst == 0 {
			c.Burst = 1
		}

		c.Bootstrap = strings.TrimSpace(c.Bootstrap)
		if strings.EqualFold(c.Bootstrap, "system") {
			c.Bootstrap = ""
		}
		c.BootstrapExec = strings.TrimSpace(c.BootstrapExec)
		if c.Bootstrap != "" && c.BootstrapExec != "" {
			return nil, fmt.Errorf("#%d upstream invalid args, bootstrap and bootstrap_exec cannot both be set", i)
		}
		if c.Bootstrap != "" || c.BootstrapExec != "" {
			switch c.BootstrapVer {
			case 0, 4, 6:
			default:
				return nil, fmt.Errorf("#%d upstream invalid args, invalid bootstrap_version %d", i, c.BootstrapVer)
			}
		}

		var resolver bootstrap.Resolver
		if c.BootstrapExec != "" {
			tag := c.BootstrapExec
			r, ok := execResolvers[tag]
			if !ok {
				if opt.Manager == nil {
					return nil, fmt.Errorf("cannot find bootstrap executable %s", tag)
				}
				p := opt.Manager.GetPlugin(tag)
				if p == nil {
					return nil, fmt.Errorf("cannot find bootstrap executable %s", tag)
				}
				exec := sequence.ToExecutable(p)
				if exec == nil {
					return nil, fmt.Errorf("plugin %s is not executable", tag)
				}
				r = newExecBootstrapResolver(exec, tag)
				execResolvers[tag] = r
			}
			resolver = r
		}
		configs = append(configs, resolvedConfig{cfg: c, resolver: resolver})
	}

	for i, rc := range configs {
		c := rc.cfg
		uw := newWrapper(c, opt.MetricsTag)
		if c.QPS > 0 {
			uw.limiter = rate.NewLimiter(rate.Limit(c.QPS), c.Burst)
		}
		uOpt := upstream.Opt{
			DialAddr:          c.DialAddr,
			Socks5:            c.Socks5,
			SoMark:            c.SoMark,
			BindToDevice:      c.BindToDevice,
			IdleTimeout:       time.Duration(c.IdleTimeout) * time.Second,
			EnablePipeline:    c.EnablePipeline,
			EnableHTTP3:       c.EnableHTTP3,
			Bootstrap:         c.Bootstrap,
			BootstrapResolver: rc.resolver,
			BootstrapVer:      c.BootstrapVer,
			TLSConfig: &tls.Config{
				InsecureSkipVerify: c.InsecureSkipVerify,
				ClientSessionCache: tls.NewLRUClientSessionCache(4),
			},
			Logger:        opt.Logger,
			EventObserver: uw,
		}

		u, err := upstream.NewUpstream(c.Addr, uOpt)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("failed to init upstream #%d: %w", i, err)
		}
		uw.u = u
		f.us = append(f.us, uw)

		if len(c.Tag) > 0 {
			if _, dup := f.tag2Upstream[c.Tag]; dup {
				_ = f.Close()
				return nil, fmt.Errorf("duplicated upstream tag %s", c.Tag)
			}
			f.tag2Upstream[c.Tag] = uw
		}
	}

	return f, nil
}

func (f *Forward) initMetrics() {
	lb := map[string]string{"tag": f.metricsTag}
	f.requestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name:        "requests_total",
		Help:        "The total number of forward exchanges by query source",
		ConstLabels: lb,
	}, []string{"source"})
	f.rateLimitedTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name:        "rate_limited_total",
		Help:        "The total number of forward exchanges that failed because all upstreams were rate limited",
		ConstLabels: lb,
	}, []string{"source"})
}

func (f *Forward) RegisterMetricsTo(r prometheus.Registerer) error {
	if len(f.metricsTag) > 0 {
		if err := r.Register(f.requestsTotal); err != nil {
			return err
		}
		if err := r.Register(f.rateLimitedTotal); err != nil {
			return err
		}
	}
	for _, wu := range f.us {
		// Only register metrics for upstream that has a tag.
		if len(wu.cfg.Tag) == 0 {
			continue
		}
		if err := wu.registerMetricsTo(r); err != nil {
			return err
		}
	}
	return nil
}

func (f *Forward) Exec(ctx context.Context, qCtx *query_context.Context) (err error) {
	r, err := f.exchange(ctx, qCtx, f.us)
	if err != nil {
		return err
	}
	qCtx.SetResponse(r)
	return nil
}

// QuickConfigureExec format: [upstream_tag]...
func (f *Forward) QuickConfigureExec(args string) (any, error) {
	var us []*upstreamWrapper
	if len(args) == 0 { // No args, use all upstreams.
		us = f.us
	} else { // Pick up upstreams by tags.
		for _, tag := range strings.Fields(args) {
			u := f.tag2Upstream[tag]
			if u == nil {
				return nil, fmt.Errorf("cannot find upstream by tag %s", tag)
			}
			us = append(us, u)
		}
	}
	var execFunc sequence.ExecutableFunc = func(ctx context.Context, qCtx *query_context.Context) error {
		r, err := f.exchange(ctx, qCtx, us)
		if err != nil {
			return err
		}
		qCtx.SetResponse(r)
		return nil
	}
	return execFunc, nil
}

func (f *Forward) timeout() time.Duration {
	if f.queryTimeout <= 0 {
		return defaultQueryTimeout
	}
	return f.queryTimeout
}

func (f *Forward) Close() error {
	for _, u := range f.us {
		_ = u.Close()
	}
	return nil
}

func (f *Forward) exchange(ctx context.Context, qCtx *query_context.Context, us []*upstreamWrapper) (*dns.Msg, error) {
	if len(us) == 0 {
		return nil, errors.New("no upstream to exchange")
	}

	q := qCtx.Q()
	queryPayload, err := pool.PackBuffer(q)
	if err != nil {
		return nil, err
	}
	defer pool.ReleaseBuf(queryPayload)

	question := qCtx.QQuestion()
	// Compare against the wire-format QNAME so rewritten/escaped labels match.
	question.Name, _, err = dns.UnpackDomainName(*queryPayload, dnsutils.DnsHeaderLen)
	if err != nil {
		return nil, err
	}
	opcode, wantID, uqid := q.Opcode, q.Id, qCtx.Id()

	exchangeCtx, cancelExchange := context.WithCancel(ctx)
	st := &exchangeState{
		f:            f,
		callerCtx:    ctx,
		ctx:          exchangeCtx,
		question:     question,
		opcode:       opcode,
		wantID:       wantID,
		uqid:         uqid,
		payload:      queryPayload,
		resCh:        make(chan attemptResult, len(us)),
		waitDeadline: time.Now().Add(f.timeout()),
	}
	defer func() {
		cancelExchange()
		st.wg.Wait()
	}()

	candidates := append([]*upstreamWrapper(nil), us...)
	source := string(query_context.QuerySourceFromContext(ctx))
	f.requestsTotal.WithLabelValues(source).Inc()
	var r *dns.Msg
	switch f.selection.algorithm {
	case AlgorithmSerial:
		r, err = st.runSerial(candidates)
	case AlgorithmRTTWeighted:
		r, err = st.runWeighted(candidates, weightByRTT)
	case AlgorithmSuccessRateWeighted:
		r, err = st.runWeighted(candidates, weightBySuccessRate)
	case AlgorithmSmartWeighted:
		r, err = st.runWeighted(candidates, weightBySmart)
	case AlgorithmParallel:
		shuffleUpstreams(candidates)
		r, err = st.runParallel(candidates)
	default:
		shuffleUpstreams(candidates)
		r, err = st.runSerial(candidates)
	}
	if errors.Is(err, errAllUpstreamsRateLimited) {
		f.rateLimitedTotal.WithLabelValues(source).Inc()
	}
	return r, err
}

func validateResponse(r *dns.Msg, opcode int, question dns.Question, wantID uint16) error {
	switch {
	case r == nil:
		return errors.New("invalid upstream response: nil message")
	case !r.Response:
		return errors.New("invalid upstream response: QR bit is not set")
	case r.Id != wantID:
		return errors.New("invalid upstream response: transaction ID mismatch")
	case r.Opcode != opcode:
		return errors.New("invalid upstream response: opcode mismatch")
	case len(r.Question) != 1:
		return errors.New("invalid upstream response: expected one question")
	}

	got := r.Question[0]
	switch {
	case dns.CanonicalName(got.Name) != dns.CanonicalName(question.Name):
		return errors.New("invalid upstream response: question name mismatch")
	case got.Qtype != question.Qtype:
		return errors.New("invalid upstream response: question type mismatch")
	case got.Qclass != question.Qclass:
		return errors.New("invalid upstream response: question class mismatch")
	}
	return nil
}

func quickSetup(bq sequence.BQ, s string) (any, error) {
	args := new(Args)
	for _, u := range strings.Fields(s) {
		args.Upstreams = append(args.Upstreams, UpstreamConfig{Addr: u})
	}
	return NewForward(args, Opts{Logger: bq.L()})
}
