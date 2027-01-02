package dynamic_domain_set

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/mlog"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/data_provider"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type ruleResponder struct {
	mu           sync.Mutex
	status       int
	body         string
	etag         string
	lastModified string
	requests     int
}

func (rr *ruleResponder) set(status int, body, etag string) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rr.status = status
	rr.body = body
	rr.etag = etag
}

func (rr *ruleResponder) requestCount() int {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.requests
}

func (rr *ruleResponder) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	rr.mu.Lock()
	rr.requests++
	status, body, etag, lm := rr.status, rr.body, rr.etag, rr.lastModified
	rr.mu.Unlock()

	if status == 0 {
		status = http.StatusOK
	}
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	if lm != "" {
		w.Header().Set("Last-Modified", lm)
	}
	w.WriteHeader(status)
	if status == http.StatusOK {
		_, _ = w.Write([]byte(body))
	}
}

func newRuleResponderServer(t *testing.T, rr *ruleResponder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(rr)
	t.Cleanup(srv.Close)
	return srv
}

func newTestPlugin(t *testing.T, files []string, logger *zap.Logger) *DynamicDomainSet {
	t.Helper()
	p, err := NewDynamicDomainSet(&Args{Files: files, Timeout: 2}, Opts{Logger: logger, MetricsTag: "dds"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func metricValueOf(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) (float64, bool) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, m := range family.GetMetric() {
			got := make(map[string]string, len(m.GetLabel()))
			for _, lp := range m.GetLabel() {
				got[lp.GetName()] = lp.GetValue()
			}
			matched := true
			for k, v := range labels {
				if got[k] != v {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
			if m.GetCounter() != nil {
				return m.GetCounter().GetValue(), true
			}
			if m.GetGauge() != nil {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func mustMetricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	v, ok := metricValueOf(t, reg, name, labels)
	if !ok {
		t.Fatalf("metric %s with labels %v not found", name, labels)
	}
	return v
}

func freeMetricNames(t *testing.T, reg *prometheus.Registry) map[string]bool {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool, len(families))
	for _, family := range families {
		names[family.GetName()] = true
	}
	return names
}

func TestArgsInitValidateAndDecode(t *testing.T) {
	a := &Args{Files: []string{"https://example.com/rules.txt"}}
	a.init()
	if a.Timeout != defaultTimeoutSeconds {
		t.Fatalf("default timeout = %d, want %d", a.Timeout, defaultTimeoutSeconds)
	}
	if a.UpdateInterval != 0 {
		t.Fatalf("default update_interval = %d, want 0", a.UpdateInterval)
	}
	if err := a.validate(); err != nil {
		t.Fatalf("default validate(): %v", err)
	}

	var decoded Args
	input := map[string]any{
		"files":           []any{"http://127.0.0.1:8080/rules.txt"},
		"update_interval": 120,
		"timeout":         15,
	}
	if err := utils.WeakDecode(input, &decoded); err != nil {
		t.Fatal(err)
	}
	decoded.init()
	if len(decoded.Files) != 1 || decoded.UpdateInterval != 120 || decoded.Timeout != 15 {
		t.Fatalf("decoded args = %+v", decoded)
	}
	if err := utils.WeakDecode(map[string]any{
		"files": []string{"https://example.com/rules.txt"},
		"bogus": true,
	}, &decoded); err == nil {
		t.Fatal("WeakDecode accepted unknown field")
	}

	valid := []struct {
		name string
		args Args
	}{
		{"startup only", Args{Files: []string{"https://example.com/a"}, Timeout: 30}},
		{"min interval and timeout", Args{Files: []string{"http://127.0.0.1:1/a"}, UpdateInterval: 60, Timeout: 1}},
		{"max interval and timeout", Args{Files: []string{"https://example.com/a"}, UpdateInterval: maxUpdateIntervalSeconds, Timeout: maxTimeoutSeconds}},
	}
	for _, tt := range valid {
		t.Run("valid/"+tt.name, func(t *testing.T) {
			if err := tt.args.validate(); err != nil {
				t.Fatalf("validate(): %v", err)
			}
		})
	}

	invalid := []struct {
		name    string
		args    Args
		wantErr string
	}{
		{"empty files", Args{Timeout: 30}, "files must not be empty"},
		{"invalid url", Args{Files: []string{"not a url"}, Timeout: 30}, "files[0]"},
		{"ftp url", Args{Files: []string{"ftp://example.com/a"}, Timeout: 30}, "files[0]"},
		{"negative interval", Args{Files: []string{"https://example.com/a"}, UpdateInterval: -1, Timeout: 30}, "update_interval"},
		{"interval too small", Args{Files: []string{"https://example.com/a"}, UpdateInterval: 59, Timeout: 30}, "update_interval"},
		{"interval too large", Args{Files: []string{"https://example.com/a"}, UpdateInterval: maxUpdateIntervalSeconds + 1, Timeout: 30}, "update_interval"},
		{"zero timeout", Args{Files: []string{"https://example.com/a"}}, "timeout"},
		{"timeout too large", Args{Files: []string{"https://example.com/a"}, Timeout: maxTimeoutSeconds + 1}, "timeout"},
		{"negative timeout", Args{Files: []string{"https://example.com/a"}, Timeout: -1}, "timeout"},
	}
	for _, tt := range invalid {
		t.Run("invalid/"+tt.name, func(t *testing.T) {
			err := tt.args.validate()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validate() error = %v, want contains %q", err, tt.wantErr)
			}
		})
	}
}

func TestNewDynamicDomainSetStartup(t *testing.T) {
	const body = "||ads.example^\n@@||safe.ads.example^\n0.0.0.0 hosts.example\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != requestUserAgent {
			t.Errorf("User-Agent = %q, want %q", ua, requestUserAgent)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	p, err := NewDynamicDomainSet(&Args{
		Files:   []string{srv.URL + "/rules?token=secret"},
		Timeout: 2,
	}, Opts{Logger: zap.NewNop(), MetricsTag: "dds"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	var provider data_provider.DomainMatcherProvider = p
	m1 := provider.GetDomainMatcher()
	m2 := provider.GetDomainMatcher()
	if m1 != m2 {
		t.Fatal("GetDomainMatcher() did not return a stable matcher")
	}
	for _, host := range []string{"ads.example", "sub.ads.example", "hosts.example"} {
		if _, ok := m1.Match(host); !ok {
			t.Fatalf("Match(%q) = false, want true", host)
		}
	}
	if _, ok := m1.Match("safe.ads.example"); ok {
		t.Fatal("Match(safe.ads.example) = true, want false")
	}
	if p.interval != 0 {
		t.Fatalf("startup-only interval = %v, want 0", p.interval)
	}
	p.start() // no-op in startup-only mode
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNewDynamicDomainSetStartupFailures(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"http status", http.StatusInternalServerError, "", "unexpected HTTP status 500"},
		{"empty body", http.StatusOK, "", "no usable DNS rules"},
		{"html response", http.StatusOK, "<!DOCTYPE html><html></html>", "response looks like HTML"},
		{"cosmetic only", http.StatusOK, "example.com##.banner\n", "no usable DNS rules"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				if tt.status == http.StatusOK {
					_, _ = w.Write([]byte(tt.body))
				}
			}))
			defer srv.Close()
			p, err := NewDynamicDomainSet(&Args{
				Files:   []string{srv.URL + "/private-path?token=private-token"},
				Timeout: 2,
			}, Opts{Logger: zap.NewNop(), MetricsTag: "dds"})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewDynamicDomainSet() = (%v, %v), want error containing %q", p, err, tt.wantErr)
			}
			for _, secret := range []string{"private-path", "private-token"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaks %q: %v", secret, err)
				}
			}
		})
	}
}

func TestNewDynamicDomainSetStartupTimeout(t *testing.T) {
	handlerDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		<-r.Context().Done()
	}))
	defer srv.Close()

	_, err := NewDynamicDomainSet(&Args{
		Files:   []string{srv.URL},
		Timeout: 1,
	}, Opts{Logger: zap.NewNop(), MetricsTag: "dds"})
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("NewDynamicDomainSet() error = %v, want deadline exceeded", err)
	}
	select {
	case <-handlerDone:
	case <-time.After(time.Second):
		t.Fatal("server handler did not observe timeout")
	}
}

func TestNewDynamicDomainSetStartupCancelsSiblings(t *testing.T) {
	started := make(chan struct{})
	failRelease := make(chan struct{})
	blockedDone := make(chan struct{})
	go func() {
		<-started
		close(failRelease)
	}()

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-failRelease
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(blockedDone)
	}))
	defer blockSrv.Close()

	_, err := NewDynamicDomainSet(&Args{
		Files:   []string{failSrv.URL, blockSrv.URL},
		Timeout: 2,
	}, Opts{Logger: zap.NewNop(), MetricsTag: "dds"})
	if err == nil || !strings.Contains(err.Error(), "initial load failed") {
		t.Fatalf("NewDynamicDomainSet() error = %v, want initial load failure", err)
	}
	select {
	case <-blockedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("sibling request was not canceled after startup failure")
	}
}

func TestRefreshCycleUpdatesAndMetrics(t *testing.T) {
	rr := &ruleResponder{}
	rr.set(http.StatusOK, "||v1.example^\n", "\"v1\"")
	srv := newRuleResponderServer(t, rr)

	core, logs := observer.New(zapcore.DebugLevel)
	p := newTestPlugin(t, []string{srv.URL + "/secret-path?token=private-token"}, zap.New(core))

	reg := prometheus.NewRegistry()
	wrapped := prometheus.WrapRegistererWithPrefix(PluginType+"_", reg)
	if err := p.RegMetricsTo(wrapped); err != nil {
		t.Fatal(err)
	}
	if err := p.RegMetricsTo(wrapped); err == nil {
		t.Fatal("duplicate RegMetricsTo() succeeded")
	}
	names := freeMetricNames(t, reg)
	for _, name := range []string{
		"dynamic_domain_set_refresh_total",
		"dynamic_domain_set_refresh_err_total",
		"dynamic_domain_set_last_success_timestamp_seconds",
		"dynamic_domain_set_rules_current",
		"dynamic_domain_set_source_rules_current",
		"dynamic_domain_set_source_last_success_timestamp_seconds",
	} {
		if !names[name] {
			t.Fatalf("metric %s not registered", name)
		}
	}

	tag := map[string]string{"tag": "dds"}
	source0 := map[string]string{"tag": "dds", "source": "0"}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_total", tag); got != 1 {
		t.Fatalf("initial refresh_total = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_err_total", tag); got != 0 {
		t.Fatalf("initial refresh_err_total = %v, want 0", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_rules_current", tag); got != 1 {
		t.Fatalf("initial rules_current = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_rules_current", source0); got != 1 {
		t.Fatalf("initial source_rules_current = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_last_success_timestamp_seconds", tag); got <= 0 {
		t.Fatalf("initial last_success = %v, want > 0", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_last_success_timestamp_seconds", source0); got <= 0 {
		t.Fatalf("initial source_last_success = %v, want > 0", got)
	}

	rr.set(http.StatusOK, "||v2.example^\n||v2b.example^\n", "\"v2\"")
	if err := p.refresh(context.Background(), false); err != nil {
		t.Fatalf("refresh after update: %v", err)
	}
	if _, ok := p.Match("v2b.example"); !ok {
		t.Fatal("new rule v2b.example not matched")
	}
	if _, ok := p.Match("v1.example"); ok {
		t.Fatal("old rule v1.example still matched")
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_total", tag); got != 2 {
		t.Fatalf("refresh_total after update = %v, want 2", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_rules_current", tag); got != 2 {
		t.Fatalf("rules_current after update = %v, want 2", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_rules_current", source0); got != 2 {
		t.Fatalf("source_rules_current after update = %v, want 2", got)
	}

	lastSuccessBefore := p.lastSuccessUnix.Load()
	sourceLastBefore := mustMetricValue(t, reg, "dynamic_domain_set_source_last_success_timestamp_seconds", source0)
	rr.set(http.StatusInternalServerError, "", "")
	if err := p.refresh(context.Background(), false); err != nil {
		t.Fatalf("periodic source failure must not be fatal: %v", err)
	}
	if _, ok := p.Match("v2.example"); !ok {
		t.Fatal("snapshot lost after failed refresh")
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_total", tag); got != 3 {
		t.Fatalf("refresh_total after failure = %v, want 3", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_err_total", tag); got != 1 {
		t.Fatalf("refresh_err_total after failure = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_fetch_err_total", source0); got != 1 {
		t.Fatalf("source_fetch_err_total after failure = %v, want 1", got)
	}
	if got := p.lastSuccessUnix.Load(); got != lastSuccessBefore {
		t.Fatalf("last_success changed on failed cycle: %d -> %d", lastSuccessBefore, got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_last_success_timestamp_seconds", source0); got != sourceLastBefore {
		t.Fatalf("source_last_success changed on failed cycle: %v -> %v", sourceLastBefore, got)
	}

	rr.set(http.StatusOK, "||v3.example^\n", "\"v3\"")
	if err := p.refresh(context.Background(), false); err != nil {
		t.Fatalf("refresh after recovery: %v", err)
	}
	if _, ok := p.Match("v3.example"); !ok {
		t.Fatal("recovered rule v3.example not matched")
	}
	if _, ok := p.Match("v2.example"); ok {
		t.Fatal("old rule v2.example still matched after recovery")
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_err_total", tag); got != 1 {
		t.Fatalf("refresh_err_total after recovery = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_fetch_err_total", source0); got != 1 {
		t.Fatalf("source_fetch_err_total after recovery = %v, want 1", got)
	}

	for _, entry := range logs.All() {
		text := entry.Message + fmt.Sprint(entry.ContextMap())
		for _, secret := range []string{"private-path", "private-token"} {
			if strings.Contains(text, secret) {
				t.Fatalf("log leaks %q: %s", secret, text)
			}
		}
	}
}

func TestRefreshPartialSourceFailure(t *testing.T) {
	rrA := &ruleResponder{}
	rrA.set(http.StatusOK, "||a1.example^\n", "\"a1\"")
	rrB := &ruleResponder{}
	rrB.set(http.StatusOK, "||b1.example^\n", "\"b1\"")
	srvA := newRuleResponderServer(t, rrA)
	srvB := newRuleResponderServer(t, rrB)

	p := newTestPlugin(t, []string{srvA.URL, srvB.URL}, zap.NewNop())
	reg := prometheus.NewRegistry()
	if err := p.RegMetricsTo(prometheus.WrapRegistererWithPrefix(PluginType+"_", reg)); err != nil {
		t.Fatal(err)
	}

	rrA.set(http.StatusInternalServerError, "", "")
	rrB.set(http.StatusOK, "||b2.example^\n", "\"b2\"")
	if err := p.refresh(context.Background(), false); err != nil {
		t.Fatalf("partial failure must not be fatal: %v", err)
	}
	if _, ok := p.Match("a1.example"); !ok {
		t.Fatal("healthy source old rule a1.example not kept")
	}
	if _, ok := p.Match("b2.example"); !ok {
		t.Fatal("healthy source update b2.example not applied")
	}
	if _, ok := p.Match("b1.example"); ok {
		t.Fatal("old rule b1.example still matched on updated source")
	}

	sourceA := map[string]string{"tag": "dds", "source": "0"}
	sourceB := map[string]string{"tag": "dds", "source": "1"}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_fetch_err_total", sourceA); got != 1 {
		t.Fatalf("source A fetch_err_total = %v, want 1", got)
	}
	if got, ok := metricValueOf(t, reg, "dynamic_domain_set_source_fetch_err_total", sourceB); ok && got != 0 {
		t.Fatalf("source B fetch_err_total = %v, want 0", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_rules_current", sourceA); got != 1 {
		t.Fatalf("source A rules_current = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_source_rules_current", sourceB); got != 1 {
		t.Fatalf("source B rules_current = %v, want 1", got)
	}
	if got := mustMetricValue(t, reg, "dynamic_domain_set_refresh_err_total", map[string]string{"tag": "dds"}); got != 1 {
		t.Fatalf("refresh_err_total = %v, want 1", got)
	}

	rrA.set(http.StatusOK, "||a2.example^\n", "\"a2\"")
	if err := p.refresh(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Match("a2.example"); !ok {
		t.Fatal("recovered source rule a2.example not matched")
	}
	if _, ok := p.Match("a1.example"); ok {
		t.Fatal("old rule a1.example still matched after source recovery")
	}
	if _, ok := p.Match("b2.example"); !ok {
		t.Fatal("other source rule b2.example lost after refresh")
	}
}

func TestRefreshNotModifiedSkipsRebuild(t *testing.T) {
	const (
		etag  = "\"etag1\""
		lm    = "Wed, 01 Jan 2025 00:00:00 GMT"
		rules = "||etag.example^\n"
	)
	var conditional atomic.Bool
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("If-None-Match") == etag && r.Header.Get("If-Modified-Since") == lm {
			conditional.Store(true)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", lm)
		_, _ = w.Write([]byte(rules))
	}))
	defer srv.Close()

	p := newTestPlugin(t, []string{srv.URL}, zap.NewNop())
	before := p.snapshot.Load()
	p.lastSuccessUnix.Store(1)
	if err := p.refresh(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !conditional.Load() {
		t.Fatal("conditional headers were not sent")
	}
	if p.snapshot.Load() != before {
		t.Fatal("snapshot was rebuilt on 304")
	}
	if p.lastSuccessUnix.Load() <= 1 {
		t.Fatal("last success timestamp was not updated on 304")
	}
	if _, ok := p.Match("etag.example"); !ok {
		t.Fatal("rule lost after 304")
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestDynamicDomainSetPeriodicLoopAndClose(t *testing.T) {
	var requests atomic.Int32
	second := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			_, _ = w.Write([]byte("||v1.example^\n"))
			return
		}
		if n == 2 {
			close(second)
		}
		_, _ = w.Write([]byte("||v2.example^\n"))
	}))
	defer srv.Close()

	p, err := NewDynamicDomainSet(&Args{Files: []string{srv.URL}, UpdateInterval: 60, Timeout: 2}, Opts{Logger: zap.NewNop()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if p.interval != time.Minute {
		t.Fatalf("interval = %v, want 1m", p.interval)
	}
	p.interval = 5 * time.Millisecond
	p.start()
	p.start()

	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic refresh did not run")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := p.Match("v2.example"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("periodic refresh did not publish v2 snapshot")
		}
		time.Sleep(time.Millisecond)
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if p.ctx.Err() == nil {
		t.Fatal("Close did not cancel context")
	}
	after := requests.Load()
	time.Sleep(50 * time.Millisecond)
	if got := requests.Load(); got != after {
		t.Fatalf("requests continued after Close: %d -> %d", after, got)
	}
}

func TestCloseDuringRefreshCancelsRequest(t *testing.T) {
	var requests atomic.Int32
	started := make(chan struct{})
	canceled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = w.Write([]byte("||v1.example^\n"))
			return
		}
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	defer srv.Close()

	p, err := NewDynamicDomainSet(&Args{Files: []string{srv.URL}, UpdateInterval: 60, Timeout: 5}, Opts{Logger: zap.NewNop()})
	if err != nil {
		t.Fatal(err)
	}
	p.interval = 5 * time.Millisecond
	p.start()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic refresh did not start")
	}

	done := make(chan error, 1)
	go func() { done <- p.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return while a refresh was in flight")
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight HTTP request was not canceled")
	}
	if _, ok := p.Match("v1.example"); !ok {
		t.Fatal("published snapshot lost after Close")
	}
}

func TestCoremainIntegrationAndUnknownArgs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("||wired.example^\n"))
	}))
	defer srv.Close()

	m, err := coremain.NewMosdnsNeo(&coremain.Config{
		Log: mlog.LogConfig{Level: "error"},
		Plugins: []coremain.PluginConfig{{
			Tag:  "dds",
			Type: "dynamic_domain_set",
			Args: map[string]any{"files": []string{srv.URL}, "timeout": 2},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.GetSafeClose().SendCloseSignal(nil)
		_ = m.GetSafeClose().WaitClosed()
	})

	p, ok := m.GetPlugin("dds").(*DynamicDomainSet)
	if !ok {
		t.Fatalf("plugin type = %T, want *DynamicDomainSet", m.GetPlugin("dds"))
	}
	if _, ok := p.Match("wired.example"); !ok {
		t.Fatal("wired.example did not match")
	}
	rec := httptest.NewRecorder()
	m.GetAPIRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	metricsBody := rec.Body.String()
	for _, want := range []string{
		"mosdns_neo_dynamic_domain_set_rules_current",
		"mosdns_neo_dynamic_domain_set_refresh_total",
		"tag=\"dds\"",
	} {
		if !strings.Contains(metricsBody, want) {
			t.Fatalf("metrics output missing %q", want)
		}
	}

	m.GetSafeClose().SendCloseSignal(nil)
	_ = m.GetSafeClose().WaitClosed()
	if p.ctx.Err() == nil {
		t.Fatal("MosdnsNeo shutdown did not close plugin")
	}

	if _, err := coremain.NewMosdnsNeo(&coremain.Config{
		Log: mlog.LogConfig{Level: "error"},
		Plugins: []coremain.PluginConfig{{
			Tag:  "bad",
			Type: "dynamic_domain_set",
			Args: map[string]any{"files": []string{srv.URL}, "bogus": true},
		}},
	}); err == nil {
		t.Fatal("unknown plugin arg field accepted")
	}
}

func TestRefreshCancelError(t *testing.T) {
	rr := &ruleResponder{}
	rr.set(http.StatusOK, "||v1.example^\n", "")
	srv := newRuleResponderServer(t, rr)
	p := newTestPlugin(t, []string{srv.URL}, zap.NewNop())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := p.refresh(ctx, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("refresh() error = %v, want context.Canceled", err)
	}
}
