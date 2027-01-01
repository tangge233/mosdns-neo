package fastforward

import (
	"context"
	"errors"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/mlog"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/utils"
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
	ptrFloat := func(v float64) *float64 { return &v }
	ptrInt := func(v int) *int { return &v }
	weightedDefaults := func(algorithm string) selectionConfig {
		return selectionConfig{
			algorithm:         algorithm,
			learningRate:      defaultLearningRate,
			concurrentWhenLow: defaultConcurrentWhenLow,
			lowWeightRatio:    defaultLowWeightRatio,
		}
	}

	tests := []struct {
		name      string
		algorithm string
		aa        *AlgorithmArgs
		want      selectionConfig
		wantErr   string
	}{
		{
			name: "empty defaults to random",
			want: selectionConfig{algorithm: AlgorithmRandom, learningRate: defaultLearningRate},
		},
		{
			name: "empty algorithm ignores algorithm_args",
			aa: &AlgorithmArgs{
				Concurrent:        ptrInt(2),
				LearningRate:      ptrFloat(0.5),
				ConcurrentWhenLow: ptrInt(2),
				LowWeightRatio:    ptrFloat(0.8),
			},
			want: selectionConfig{algorithm: AlgorithmRandom, learningRate: defaultLearningRate},
		},
		{
			name: "empty with explicit zero concurrent stays random",
			aa:   &AlgorithmArgs{Concurrent: ptrInt(0)},
			want: selectionConfig{algorithm: AlgorithmRandom, learningRate: defaultLearningRate},
		},
		{
			name:      "parallel default",
			algorithm: "parallel",
			want:      selectionConfig{algorithm: AlgorithmParallel, parallel: defaultParallelConcurrent, learningRate: defaultLearningRate},
		},
		{
			name:      "parallel custom",
			algorithm: " Parallel ",
			aa:        &AlgorithmArgs{Concurrent: ptrInt(7)},
			want:      selectionConfig{algorithm: AlgorithmParallel, parallel: 7, learningRate: defaultLearningRate},
		},
		{
			name:      "parallel ignores weighted args",
			algorithm: "parallel",
			aa: &AlgorithmArgs{
				Concurrent:        ptrInt(2),
				LearningRate:      ptrFloat(0),
				ConcurrentWhenLow: ptrInt(-1),
				LowWeightRatio:    ptrFloat(0),
			},
			want: selectionConfig{algorithm: AlgorithmParallel, parallel: 2, learningRate: defaultLearningRate},
		},
		{
			name:      "random ignores algorithm_args",
			algorithm: "random",
			aa: &AlgorithmArgs{
				Concurrent:        ptrInt(2),
				LearningRate:      ptrFloat(0),
				ConcurrentWhenLow: ptrInt(-1),
				LowWeightRatio:    ptrFloat(0),
			},
			want: selectionConfig{algorithm: AlgorithmRandom, learningRate: defaultLearningRate},
		},
		{
			name:      "serial ignores algorithm_args",
			algorithm: "serial",
			aa: &AlgorithmArgs{
				Concurrent:        ptrInt(2),
				LearningRate:      ptrFloat(0),
				ConcurrentWhenLow: ptrInt(-1),
				LowWeightRatio:    ptrFloat(0),
			},
			want: selectionConfig{algorithm: AlgorithmSerial, learningRate: defaultLearningRate},
		},
		{
			name:      "rtt default args",
			algorithm: "rtt_weighted",
			want:      weightedDefaults(AlgorithmRTTWeighted),
		},
		{
			name:      "success_rate default args",
			algorithm: " Success_Rate_Weighted ",
			want:      weightedDefaults(AlgorithmSuccessRateWeighted),
		},
		{
			name:      "smart default args",
			algorithm: "smart_weighted",
			want:      weightedDefaults(AlgorithmSmartWeighted),
		},
		{
			name:      "weighted custom args",
			algorithm: "smart_weighted",
			aa: &AlgorithmArgs{
				LearningRate:      ptrFloat(0.5),
				ConcurrentWhenLow: ptrInt(2),
				LowWeightRatio:    ptrFloat(0.8),
			},
			want: selectionConfig{
				algorithm:         AlgorithmSmartWeighted,
				learningRate:      0.5,
				concurrentWhenLow: 2,
				lowWeightRatio:    0.8,
			},
		},
		{
			name:      "weighted ignores concurrent",
			algorithm: "rtt_weighted",
			aa: &AlgorithmArgs{
				Concurrent:   ptrInt(9),
				LearningRate: ptrFloat(0.4),
			},
			want: selectionConfig{
				algorithm:         AlgorithmRTTWeighted,
				learningRate:      0.4,
				concurrentWhenLow: defaultConcurrentWhenLow,
				lowWeightRatio:    defaultLowWeightRatio,
			},
		},
		{
			name:      "weighted boundary args",
			algorithm: "rtt_weighted",
			aa: &AlgorithmArgs{
				LearningRate:      ptrFloat(1),
				ConcurrentWhenLow: ptrInt(0),
				LowWeightRatio:    ptrFloat(1),
			},
			want: selectionConfig{
				algorithm:         AlgorithmRTTWeighted,
				learningRate:      1,
				concurrentWhenLow: 0,
				lowWeightRatio:    1,
			},
		},
		{
			name:      "parallel concurrent zero",
			algorithm: "parallel",
			aa:        &AlgorithmArgs{Concurrent: ptrInt(0)},
			wantErr:   "invalid algorithm_args concurrent 0: must be > 0",
		},
		{
			name:      "parallel concurrent negative",
			algorithm: "parallel",
			aa:        &AlgorithmArgs{Concurrent: ptrInt(-1)},
			wantErr:   "invalid algorithm_args concurrent -1: must be > 0",
		},
		{
			name:      "learning_rate zero",
			algorithm: "rtt_weighted",
			aa:        &AlgorithmArgs{LearningRate: ptrFloat(0)},
			wantErr:   "invalid algorithm_args learning_rate",
		},
		{
			name:      "learning_rate negative",
			algorithm: "rtt_weighted",
			aa:        &AlgorithmArgs{LearningRate: ptrFloat(-0.1)},
			wantErr:   "invalid algorithm_args learning_rate",
		},
		{
			name:      "learning_rate above one",
			algorithm: "rtt_weighted",
			aa:        &AlgorithmArgs{LearningRate: ptrFloat(1.1)},
			wantErr:   "invalid algorithm_args learning_rate",
		},
		{
			name:      "learning_rate NaN",
			algorithm: "rtt_weighted",
			aa:        &AlgorithmArgs{LearningRate: ptrFloat(math.NaN())},
			wantErr:   "invalid algorithm_args learning_rate",
		},
		{
			name:      "low_weight_ratio zero",
			algorithm: "success_rate_weighted",
			aa:        &AlgorithmArgs{LowWeightRatio: ptrFloat(0)},
			wantErr:   "invalid algorithm_args low_weight_ratio",
		},
		{
			name:      "low_weight_ratio above one",
			algorithm: "success_rate_weighted",
			aa:        &AlgorithmArgs{LowWeightRatio: ptrFloat(1.1)},
			wantErr:   "invalid algorithm_args low_weight_ratio",
		},
		{
			name:      "negative concurrent_when_low",
			algorithm: "smart_weighted",
			aa:        &AlgorithmArgs{ConcurrentWhenLow: ptrInt(-1)},
			wantErr:   "invalid algorithm_args concurrent_when_low",
		},
		{
			name:      "removed weighted algorithm",
			algorithm: "weighted",
			wantErr:   `invalid algorithm "weighted"`,
		},
		{
			name:      "invalid algorithm",
			algorithm: "fastest",
			wantErr:   `invalid algorithm "fastest"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeSelection(tt.algorithm, tt.aa)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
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

func TestForwardInitUsesConfiguredQueryTimeout(t *testing.T) {
	m, err := coremain.NewMosdnsNeo(&coremain.Config{
		Log:          mlog.LogConfig{Level: "error"},
		QueryTimeout: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		m.GetSafeClose().SendCloseSignal(nil)
		_ = m.GetSafeClose().WaitClosed()
	}()

	p, err := Init(coremain.NewBP("fwd", m), &Args{
		Upstreams: []UpstreamConfig{{Tag: "u", Addr: "tls://example.invalid"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := p.(*Forward)
	defer f.Close()
	if got := f.timeout(); got != 2*time.Second {
		t.Fatalf("Init timeout() = %v, want 2s", got)
	}
}

func TestForwardQueryTimeout(t *testing.T) {
	tests := []struct {
		name string
		opt  time.Duration
		want time.Duration
	}{
		{"default", 0, defaultQueryTimeout},
		{"configured", 20 * time.Second, 20 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := NewForward(&Args{Upstreams: []UpstreamConfig{{Addr: "tls://example.com"}}}, Opts{
				Logger:       zap.NewNop(),
				QueryTimeout: tt.opt,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if got := f.timeout(); got != tt.want {
				t.Fatalf("timeout() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestForwardConfigDecode(t *testing.T) {
	t.Run("nested algorithm_args", func(t *testing.T) {
		var args Args
		input := map[string]any{
			"algorithm": "smart_weighted",
			"algorithm_args": map[string]any{
				"concurrent":          4,
				"learning_rate":       0.35,
				"concurrent_when_low": 2,
				"low_weight_ratio":    0.75,
			},
		}
		if err := utils.WeakDecode(input, &args); err != nil {
			t.Fatal(err)
		}
		if args.Algorithm != AlgorithmSmartWeighted || args.AlgorithmArgs == nil {
			t.Fatalf("decoded args = %+v", args)
		}
		aa := args.AlgorithmArgs
		if aa.Concurrent == nil || *aa.Concurrent != 4 ||
			aa.LearningRate == nil || *aa.LearningRate != 0.35 ||
			aa.ConcurrentWhenLow == nil || *aa.ConcurrentWhenLow != 2 ||
			aa.LowWeightRatio == nil || *aa.LowWeightRatio != 0.75 {
			t.Fatalf("decoded algorithm_args = %+v", aa)
		}
	})

	t.Run("concurrent_when_low zero stays zero", func(t *testing.T) {
		var args Args
		if err := utils.WeakDecode(map[string]any{
			"algorithm":      "rtt_weighted",
			"algorithm_args": map[string]any{"concurrent_when_low": 0},
		}, &args); err != nil {
			t.Fatal(err)
		}
		if args.AlgorithmArgs == nil || args.AlgorithmArgs.ConcurrentWhenLow == nil || *args.AlgorithmArgs.ConcurrentWhenLow != 0 {
			t.Fatalf("decoded algorithm_args = %+v", args.AlgorithmArgs)
		}
		if args.AlgorithmArgs.Concurrent != nil || args.AlgorithmArgs.LearningRate != nil || args.AlgorithmArgs.LowWeightRatio != nil {
			t.Fatalf("omitted fields should stay nil: %+v", args.AlgorithmArgs)
		}
	})

	t.Run("parallel concurrent selects parallel", func(t *testing.T) {
		var args Args
		if err := utils.WeakDecode(map[string]any{
			"algorithm":      "parallel",
			"algorithm_args": map[string]any{"concurrent": 2},
		}, &args); err != nil {
			t.Fatal(err)
		}
		sel, err := normalizeSelection(args.Algorithm, args.AlgorithmArgs)
		if err != nil {
			t.Fatal(err)
		}
		if sel.algorithm != AlgorithmParallel || sel.parallel != 2 {
			t.Fatalf("selection = %+v", sel)
		}
	})

	t.Run("omitted algorithm_args stays nil", func(t *testing.T) {
		var args Args
		if err := utils.WeakDecode(map[string]any{"algorithm": "random"}, &args); err != nil {
			t.Fatal(err)
		}
		if args.AlgorithmArgs != nil {
			t.Fatalf("algorithm_args = %+v, want nil", args.AlgorithmArgs)
		}
	})

	t.Run("unknown nested key rejected", func(t *testing.T) {
		var args Args
		err := utils.WeakDecode(map[string]any{
			"algorithm":      "rtt_weighted",
			"algorithm_args": map[string]any{"unknown_key": 1},
		}, &args)
		if err == nil {
			t.Fatal("expected error for unknown nested key")
		}
	})
}
