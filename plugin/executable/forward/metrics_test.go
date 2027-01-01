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
	"errors"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

func newMetricForward(t *testing.T, args *Args) (*Forward, *prometheus.Registry) {
	t.Helper()
	f, err := NewForward(args, Opts{Logger: zap.NewNop(), MetricsTag: "fwd-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	reg := prometheus.NewRegistry()
	if err := f.RegisterMetricsTo(prometheus.WrapRegistererWithPrefix("mosdns_neo_forward_", reg)); err != nil {
		t.Fatal(err)
	}
	return f, reg
}

func forwardMetricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) (float64, bool) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			got := map[string]string{}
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
			if m.GetHistogram() != nil {
				return float64(m.GetHistogram().GetSampleCount()), true
			}
		}
	}
	return 0, false
}

func mustForwardMetricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	v, ok := forwardMetricValue(t, reg, name, labels)
	if !ok {
		t.Fatalf("metric %s with labels %v not found", name, labels)
	}
	return v
}

func mustForwardHistogramCount(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) uint64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			got := map[string]string{}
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
			if matched && m.GetHistogram() != nil {
				return m.GetHistogram().GetSampleCount()
			}
		}
	}
	t.Fatalf("histogram %s with labels %v not found", name, labels)
	return 0
}

func TestForwardAttemptMetrics(t *testing.T) {
	t.Run("success with lazy source", func(t *testing.T) {
		f, reg := newMetricForward(t, &Args{Upstreams: []UpstreamConfig{{Tag: "u1", Addr: "udp://127.0.0.1:1"}}})
		f.us[0].u = &testUpstream{exchange: echoReply(nil)}
		ctx := query_context.WithQuerySource(context.Background(), query_context.QuerySourceLazy)
		qCtx := query_context.NewContext(func() *dns.Msg {
			q := new(dns.Msg)
			q.SetQuestion("example.org.", dns.TypeA)
			return q
		}())
		if _, err := f.exchange(ctx, qCtx, f.us); err != nil {
			t.Fatal(err)
		}
		if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_requests_total", map[string]string{"tag": "fwd-test", "source": "lazy"}); got != 1 {
			t.Fatalf("requests_total{lazy} = %v, want 1", got)
		}
		if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_query_total", map[string]string{"upstream": "u1", "source": "lazy"}); got != 1 {
			t.Fatalf("query_total{lazy} = %v, want 1", got)
		}
		if got, ok := forwardMetricValue(t, reg, "mosdns_neo_forward_err_total", map[string]string{"upstream": "u1", "source": "lazy"}); ok && got != 0 {
			t.Fatalf("err_total{lazy} = %v, want none", got)
		}
		latencyLabels := map[string]string{"upstream": "u1", "source": "lazy", "outcome": "ok"}
		if got := mustForwardHistogramCount(t, reg, "mosdns_neo_forward_response_latency_millisecond", latencyLabels); got != 1 {
			t.Fatalf("latency count{ok} = %v, want 1", got)
		}
		// The histogram must have a finite bucket covering the 10s query budget.
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, fam := range families {
			if fam.GetName() != "mosdns_neo_forward_response_latency_millisecond" {
				continue
			}
			buckets := fam.GetMetric()[0].GetHistogram().GetBucket()
			if len(buckets) == 0 || buckets[len(buckets)-1].GetUpperBound() < 10000 {
				t.Fatalf("last bucket upper bound = %v, want >= 10000", buckets)
			}
		}
		if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_upstream_rtt_millisecond", map[string]string{"upstream": "u1"}); got <= 0 {
			t.Fatalf("upstream_rtt_millisecond = %v, want > 0", got)
		}
		if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_upstream_success_rate", map[string]string{"upstream": "u1"}); got != 1 {
			t.Fatalf("upstream_success_rate = %v, want 1", got)
		}
	})

	t.Run("timeout reason", func(t *testing.T) {
		f, reg := newMetricForward(t, &Args{Upstreams: []UpstreamConfig{{Tag: "u1", Addr: "udp://127.0.0.1:1"}}})
		f.queryTimeout = 30 * time.Millisecond
		f.us[0].u = &testUpstream{exchange: func(ctx context.Context, _ []byte) (*[]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		qCtx := query_context.NewContext(func() *dns.Msg {
			q := new(dns.Msg)
			q.SetQuestion("example.org.", dns.TypeA)
			return q
		}())
		if _, err := f.exchange(context.Background(), qCtx, f.us); err == nil {
			t.Fatal("expected timeout error")
		}
		if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_err_total", map[string]string{"upstream": "u1", "source": "foreground", "reason": "timeout"}); got != 1 {
			t.Fatalf("err_total{timeout} = %v, want 1", got)
		}
		if got := mustForwardHistogramCount(t, reg, "mosdns_neo_forward_response_latency_millisecond", map[string]string{"upstream": "u1", "source": "foreground", "outcome": "error"}); got != 1 {
			t.Fatalf("latency count{error} = %v, want 1", got)
		}
	})

	t.Run("invalid response reason", func(t *testing.T) {
		f, reg := newMetricForward(t, &Args{Upstreams: []UpstreamConfig{{Tag: "u1", Addr: "udp://127.0.0.1:1"}}})
		f.us[0].u = &testUpstream{exchange: echoReply(func(r *dns.Msg) { r.Response = false })}
		qCtx := query_context.NewContext(func() *dns.Msg {
			q := new(dns.Msg)
			q.SetQuestion("example.org.", dns.TypeA)
			return q
		}())
		if _, err := f.exchange(context.Background(), qCtx, f.us); err == nil {
			t.Fatal("expected error for invalid response")
		}
		if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_err_total", map[string]string{"upstream": "u1", "source": "foreground", "reason": "invalid_response"}); got != 1 {
			t.Fatalf("err_total{invalid_response} = %v, want 1", got)
		}
	})
}

func TestForwardRateLimitedMetric(t *testing.T) {
	f, reg := newMetricForward(t, &Args{Upstreams: []UpstreamConfig{{Tag: "u1", Addr: "udp://127.0.0.1:1"}}})
	f.queryTimeout = 30 * time.Millisecond
	f.us[0].limiter = rate.NewLimiter(0, 0)
	qCtx := query_context.NewContext(func() *dns.Msg {
		q := new(dns.Msg)
		q.SetQuestion("example.org.", dns.TypeA)
		return q
	}())
	if _, err := f.exchange(context.Background(), qCtx, f.us); !errors.Is(err, errAllUpstreamsRateLimited) {
		t.Fatalf("err = %v, want %v", err, errAllUpstreamsRateLimited)
	}
	if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_rate_limited_total", map[string]string{"tag": "fwd-test", "source": "foreground"}); got != 1 {
		t.Fatalf("rate_limited_total = %v, want 1", got)
	}
}

func TestForwardHedgeMetric(t *testing.T) {
	f, reg := newMetricForward(t, &Args{
		Algorithm: AlgorithmSmartWeighted,
		Upstreams: []UpstreamConfig{
			{Tag: "slow", Addr: "udp://127.0.0.1:1"},
			{Tag: "fast", Addr: "udp://127.0.0.1:2"},
		},
	})
	slow := &testUpstream{exchange: func(ctx context.Context, _ []byte) (*[]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	fast := &testUpstream{exchange: echoReply(nil)}
	f.us[0].u = slow
	f.us[1].u = fast
	f.us[0].stats.recordSuccess(1000*time.Millisecond, defaultLearningRate)
	f.us[1].stats.recordSuccess(10*time.Millisecond, defaultLearningRate)
	f.rnd = func() float64 { return 0 } // pick slow as primary, hedge fast

	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	qCtx := query_context.NewContext(q)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := f.exchange(ctx, qCtx, f.us)
	if err != nil {
		t.Fatal(err)
	}
	if r == nil || r.Rcode != dns.RcodeSuccess {
		t.Fatalf("r = %v", r)
	}
	if got := mustForwardMetricValue(t, reg, "mosdns_neo_forward_hedge_total", map[string]string{"upstream": "fast"}); got != 1 {
		t.Fatalf("hedge_total{fast} = %v, want 1", got)
	}
}
