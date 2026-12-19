package fastforward

import (
	"context"
	"errors"
	"math"
	"net"
	"strings"
	"testing"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
)

func bootstrapExecFn(mutate func(r *dns.Msg)) sequence.ExecutableFunc {
	return func(ctx context.Context, qCtx *query_context.Context) error {
		q := qCtx.Q()
		r := new(dns.Msg)
		r.SetReply(q)
		switch q.Question[0].Qtype {
		case dns.TypeA:
			r.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 600},
				A:   net.ParseIP("192.0.2.53").To4(),
			}}
		case dns.TypeAAAA:
			r.Answer = []dns.RR{&dns.AAAA{
				Hdr:  dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 600},
				AAAA: net.ParseIP("2001:db8::53"),
			}}
		}
		if mutate != nil {
			mutate(r)
		}
		qCtx.SetResponse(r)
		return nil
	}
}

func TestExecBootstrapResolver(t *testing.T) {
	t.Run("addresses", func(t *testing.T) {
		resolver := newExecBootstrapResolver(bootstrapExecFn(nil), "boot")
		ctx := context.Background()

		addr, ttl, err := resolver(ctx, "bootstrap.example.", dns.TypeA)
		if err != nil {
			t.Fatal(err)
		}
		if addr.String() != "192.0.2.53" || ttl != 600 {
			t.Fatalf("A got addr=%s ttl=%d", addr, ttl)
		}

		addr, ttl, err = resolver(ctx, "bootstrap.example.", dns.TypeAAAA)
		if err != nil {
			t.Fatal(err)
		}
		if addr.String() != "2001:db8::53" || ttl != 600 {
			t.Fatalf("AAAA got addr=%s ttl=%d", addr, ttl)
		}
	})

	t.Run("nil response", func(t *testing.T) {
		exec := sequence.ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
			return nil
		})
		resolver := newExecBootstrapResolver(exec, "boot")
		if _, _, err := resolver(context.Background(), "bootstrap.example.", dns.TypeA); err == nil {
			t.Fatal("expected error for nil response")
		}
	})

	t.Run("error rcode", func(t *testing.T) {
		resolver := newExecBootstrapResolver(bootstrapExecFn(func(r *dns.Msg) {
			r.Rcode = dns.RcodeServerFailure
		}), "boot")
		if _, _, err := resolver(context.Background(), "bootstrap.example.", dns.TypeA); err == nil {
			t.Fatal("expected error for error rcode")
		}
	})

	t.Run("mismatched question", func(t *testing.T) {
		resolver := newExecBootstrapResolver(bootstrapExecFn(func(r *dns.Msg) {
			r.Question[0].Name = "other.example."
		}), "boot")
		if _, _, err := resolver(context.Background(), "bootstrap.example.", dns.TypeA); err == nil {
			t.Fatal("expected error for mismatched question")
		}
	})

	t.Run("exec error", func(t *testing.T) {
		exec := sequence.ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
			return errors.New("boom")
		})
		resolver := newExecBootstrapResolver(exec, "boot")
		_, _, err := resolver(context.Background(), "bootstrap.example.", dns.TypeA)
		if err == nil || !strings.Contains(err.Error(), "bootstrap executable boot") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestForwardBootstrapExecConfig(t *testing.T) {
	plugins := make(map[string]any)
	m := coremain.NewTestMosdnsNeoWithPlugins(plugins)
	seq, err := sequence.NewSequence(coremain.NewBP("test", m), []sequence.RuleArgs{{Exec: []string{"accept"}}})
	if err != nil {
		t.Fatal(err)
	}
	plugins["seq"] = seq
	plugins["exec"] = bootstrapExecFn(nil)
	plugins["notexec"] = struct{}{}

	basicOpts := func() Opts {
		return Opts{Logger: zap.NewNop(), Manager: m}
	}

	for _, tag := range []string{"seq", "exec"} {
		t.Run("valid tag "+tag, func(t *testing.T) {
			f, err := NewForward(&Args{
				Upstreams: []UpstreamConfig{{Addr: "tls://example.com", BootstrapExec: tag}},
			}, basicOpts())
			if err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
		})
	}

	t.Run("missing manager", func(t *testing.T) {
		_, err := NewForward(&Args{
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", BootstrapExec: "seq"}},
		}, Opts{Logger: zap.NewNop()})
		if err == nil || !strings.Contains(err.Error(), "cannot find bootstrap executable seq") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing tag", func(t *testing.T) {
		_, err := NewForward(&Args{
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", BootstrapExec: "missing"}},
		}, basicOpts())
		if err == nil || !strings.Contains(err.Error(), "cannot find bootstrap executable missing") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("not executable", func(t *testing.T) {
		_, err := NewForward(&Args{
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", BootstrapExec: "notexec"}},
		}, basicOpts())
		if err == nil || !strings.Contains(err.Error(), "plugin notexec is not executable") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("bootstrap and bootstrap_exec conflict", func(t *testing.T) {
		_, err := NewForward(&Args{
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", Bootstrap: "127.0.0.1", BootstrapExec: "seq"}},
		}, basicOpts())
		if err == nil || !strings.Contains(err.Error(), "bootstrap and bootstrap_exec cannot both be set") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("invalid bootstrap_version", func(t *testing.T) {
		_, err := NewForward(&Args{
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", BootstrapExec: "seq", BootstrapVer: 7}},
		}, basicOpts())
		if err == nil || !strings.Contains(err.Error(), "invalid bootstrap_version") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("global bootstrap_exec inherited", func(t *testing.T) {
		f, err := NewForward(&Args{
			BootstrapExec: "seq",
			Upstreams:     []UpstreamConfig{{Addr: "tls://example.com"}},
		}, basicOpts())
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.us[0].cfg.BootstrapExec != "seq" || f.us[0].cfg.Bootstrap != "" {
			t.Fatalf("inherited cfg = %+v", f.us[0].cfg)
		}
	})

	t.Run("local bootstrap overrides global bootstrap_exec", func(t *testing.T) {
		f, err := NewForward(&Args{
			BootstrapExec: "seq",
			Upstreams:     []UpstreamConfig{{Addr: "tls://example.com", Bootstrap: "127.0.0.1"}},
		}, basicOpts())
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.us[0].cfg.Bootstrap != "127.0.0.1" || f.us[0].cfg.BootstrapExec != "" {
			t.Fatalf("cfg = %+v", f.us[0].cfg)
		}
	})

	t.Run("local bootstrap_exec overrides global bootstrap", func(t *testing.T) {
		f, err := NewForward(&Args{
			Bootstrap: "127.0.0.1",
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", BootstrapExec: "seq"}},
		}, basicOpts())
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.us[0].cfg.Bootstrap != "" || f.us[0].cfg.BootstrapExec != "seq" {
			t.Fatalf("cfg = %+v", f.us[0].cfg)
		}
	})

	t.Run("system normalized and ignores version", func(t *testing.T) {
		f, err := NewForward(&Args{
			Upstreams: []UpstreamConfig{{Addr: "tls://example.com", Bootstrap: " SYSTEM ", BootstrapVer: 7}},
		}, basicOpts())
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.us[0].cfg.Bootstrap != "" {
			t.Fatalf("bootstrap = %q, want empty", f.us[0].cfg.Bootstrap)
		}
	})
}

func TestNormalizeSelectionConfig(t *testing.T) {
	tests := []struct {
		name       string
		algorithm  string
		concurrent int
		wantAlg    string
		wantPar    int
		wantErr    bool
	}{
		{"empty concurrent 0", "", 0, AlgorithmRandom, 0, false},
		{"empty concurrent 2", "", 2, AlgorithmParallel, 2, false},
		{"parallel default", "parallel", 0, AlgorithmParallel, 3, false},
		{"parallel custom", " Parallel ", 7, AlgorithmParallel, 7, false},
		{"random concurrent", "random", 2, "", 0, true},
		{"serial concurrent", "serial", 1, "", 0, true},
		{"weighted concurrent", "weighted", 1, "", 0, true},
		{"invalid algorithm", "fastest", 0, "", 0, true},
		{"negative concurrent", "", -1, "", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotAlg, gotPar, err := normalizeSelection(tt.algorithm, tt.concurrent)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if gotAlg != tt.wantAlg || gotPar != tt.wantPar {
				t.Fatalf("got (%s, %d), want (%s, %d)", gotAlg, gotPar, tt.wantAlg, tt.wantPar)
			}
		})
	}

	t.Run("qps and burst validation", func(t *testing.T) {
		bad := map[string]UpstreamConfig{
			"negative qps":   {Addr: "tls://example.com", QPS: -1},
			"nan qps":        {Addr: "tls://example.com", QPS: math.NaN()},
			"inf qps":        {Addr: "tls://example.com", QPS: math.Inf(1)},
			"negative burst": {Addr: "tls://example.com", QPS: 1, Burst: -1},
		}
		for name, cfg := range bad {
			t.Run(name, func(t *testing.T) {
				args := &Args{Upstreams: []UpstreamConfig{cfg}}
				if _, err := NewForward(args, Opts{Logger: zap.NewNop()}); err == nil {
					t.Fatal("expected error")
				}
			})
		}

		f, err := NewForward(&Args{Upstreams: []UpstreamConfig{{Addr: "tls://example.com", QPS: 10}}}, Opts{Logger: zap.NewNop()})
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.us[0].limiter == nil || f.us[0].limiter.Burst() != 1 || float64(f.us[0].limiter.Limit()) != 10 {
			t.Fatalf("limiter = %+v", f.us[0].limiter)
		}

		f2, err := NewForward(&Args{Upstreams: []UpstreamConfig{{Addr: "tls://example.com", QPS: 0, Burst: 5}}}, Opts{Logger: zap.NewNop()})
		if err != nil {
			t.Fatal(err)
		}
		defer f2.Close()
		if f2.us[0].limiter != nil {
			t.Fatal("expected nil limiter when qps is 0")
		}
	})
}
