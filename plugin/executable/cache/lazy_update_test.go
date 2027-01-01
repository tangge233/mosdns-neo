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

package cache

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/mlog"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"golang.org/x/time/rate"
)

func storeExpiredLazyItem(t *testing.T, c *Cache, qCtx *query_context.Context, ip string) {
	t.Helper()
	msgKey := mustMsgKey(t, qCtx)
	now := time.Now()
	resp := new(dns.Msg)
	resp.SetReply(qCtx.Q())
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: qCtx.Q().Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 1},
		A:   parseTestIP(t, ip),
	}}
	it, err := newItemFromMsg([]byte(msgKey), resp, nil, now.Add(-time.Hour), now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	storeItem(msgKey, it, now.Add(time.Hour), c.backend)
}

func parseTestIP(t *testing.T, s string) net.IP {
	t.Helper()
	addr := net.ParseIP(s).To4()
	if addr == nil {
		t.Fatalf("invalid IPv4 %q", s)
	}
	return addr
}

func TestLazyUpdateSuccessRefreshesAndClearsFailure(t *testing.T) {
	c := mustNewCache(t, &Args{
		Size:                 1024,
		LazyCacheTTL:         60,
		LazyUpdateQPS:        ptrFloat(1000),
		LazyUpdateConcurrent: 4,
		LazyRetryInterval:    1,
		LazyMaxRetry:         3,
	})
	c.lazyRetryInterval = 10 * time.Millisecond
	qCtx := newCacheTestContext(false, "", "")
	msgKey := mustMsgKey(t, qCtx)
	storeExpiredLazyItem(t, c, qCtx, "192.0.2.1")

	failWalker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(context.Context, *query_context.Context) error {
			return errors.New("upstream timeout")
		}),
	}}, nil)
	if !c.doLazyUpdate([]byte(msgKey), qCtx, failWalker) {
		t.Fatal("initial lazy update rejected")
	}
	waitLazyInflightZero(t, c)
	if _, _, ok := c.lazyCooldown.Get(lazyKey(msgKey)); !ok {
		t.Fatal("failure state missing after failed refresh")
	}

	deadline := time.Now().Add(time.Second)
	for !c.beginLazyUpdate(msgKey) {
		if time.Now().After(deadline) {
			t.Fatal("cooldown did not expire")
		}
		time.Sleep(2 * time.Millisecond)
	}
	c.endLazyUpdate(msgKey)

	fresh := new(dns.Msg)
	fresh.SetReply(qCtx.Q())
	fresh.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: qCtx.Q().Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   parseTestIP(t, "192.0.2.9"),
	}}
	okWalker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(_ context.Context, q *query_context.Context) error {
			q.SetResponse(fresh.Copy())
			return nil
		}),
	}}, nil)
	if !c.doLazyUpdate([]byte(msgKey), qCtx, okWalker) {
		t.Fatal("successful lazy update rejected")
	}
	waitLazyInflightZero(t, c)

	got, _, lazyHit := lookupCachedItem([]byte(msgKey), c.backend, expiredMsgTtl, time.Now().UnixNano())
	if got == nil || lazyHit {
		t.Fatalf("refreshed entry = %v, lazyHit = %v", got, lazyHit)
	}
	m := got.Unpack(qCtx.Q().Id, 0)
	if m == nil || len(m.Answer) != 1 || m.Answer[0].(*dns.A).A.String() != "192.0.2.9" {
		t.Fatalf("refreshed answer = %v, want 192.0.2.9", m)
	}
	if _, _, ok := c.lazyCooldown.Get(lazyKey(msgKey)); ok {
		t.Fatal("failure state not cleared after successful refresh")
	}
}

func TestLazyUpdateConcurrentBegin(t *testing.T) {
	c := mustNewCache(t, &Args{
		Size:                 1024,
		LazyCacheTTL:         60,
		LazyUpdateQPS:        ptrFloat(1000),
		LazyUpdateConcurrent: 2,
	})
	c.lazyLimiter = rate.NewLimiter(rate.Inf, maxConcurrentLazyUpdates)

	start := make(chan struct{})
	var sameOK atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if c.beginLazyUpdate("same") {
				sameOK.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := sameOK.Load(); got != 1 {
		t.Fatalf("concurrent same-key updates accepted = %d, want 1", got)
	}
	c.endLazyUpdate("same")

	var distinctOK atomic.Int32
	start = make(chan struct{})
	var accepted []string
	var mu sync.Mutex
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			<-start
			if c.beginLazyUpdate(k) {
				distinctOK.Add(1)
				mu.Lock()
				accepted = append(accepted, k)
				mu.Unlock()
			}
		}(strconv.Itoa(i))
	}
	close(start)
	wg.Wait()
	for _, k := range accepted {
		c.endLazyUpdate(k)
	}
	if got := distinctOK.Load(); got != 2 {
		t.Fatalf("distinct concurrent updates accepted = %d, want 2", got)
	}
}

func TestLazyFailureStateTTLCap(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024, LazyCacheTTL: 60, LazyUpdateQPS: ptrFloat(1000)})
	c.lazyRetryInterval = time.Second
	if got := c.lazyFailureStateTTL(); got != 61*time.Second {
		t.Fatalf("lazyFailureStateTTL() = %v, want 61s", got)
	}
	c.args.LazyCacheTTL = int((48 * time.Hour) / time.Second)
	if got := c.lazyFailureStateTTL(); got != maxLazyFailureStateTTL {
		t.Fatalf("capped lazyFailureStateTTL() = %v, want %v", got, maxLazyFailureStateTTL)
	}
}

func gatherMetricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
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
				return m.GetCounter().GetValue()
			}
			if m.GetGauge() != nil {
				return m.GetGauge().GetValue()
			}
		}
	}
	t.Fatalf("metric %s with labels %v not found", name, labels)
	return 0
}

func newRegisteredCache(t *testing.T, args *Args) (*Cache, *prometheus.Registry) {
	t.Helper()
	c := mustNewCache(t, args)
	reg := prometheus.NewRegistry()
	if err := c.RegMetricsTo(prometheus.WrapRegistererWithPrefix("mosdns_neo_cache_", reg)); err != nil {
		t.Fatal(err)
	}
	return c, reg
}

func TestLazyUpdateSkipReasonsAndInflight(t *testing.T) {
	const skippedMetric = "mosdns_neo_cache_lazy_update_skipped_total"
	t.Run("disabled", func(t *testing.T) {
		c, reg := newRegisteredCache(t, &Args{Size: 1024, LazyCacheTTL: 60, LazyUpdateQPS: ptrFloat(0)})
		if c.doLazyUpdate([]byte("k"), newCacheTestContext(false, "", ""), sequence.NewChainWalker(nil, nil)) {
			t.Fatal("lazy update started while disabled")
		}
		if got := gatherMetricValue(t, reg, skippedMetric, map[string]string{"reason": "disabled"}); got != 1 {
			t.Fatalf("skipped{disabled} = %v, want 1", got)
		}
	})

	t.Run("cooldown", func(t *testing.T) {
		c, reg := newRegisteredCache(t, &Args{Size: 1024, LazyCacheTTL: 60, LazyUpdateQPS: ptrFloat(1000)})
		now := time.Now()
		c.lazyCooldown.Store(lazyKey("k"), lazyFailureState{attempts: 1, cooldownUntil: now.Add(time.Minute).UnixNano()}, now.Add(time.Minute))
		if c.doLazyUpdate([]byte("k"), newCacheTestContext(false, "", ""), sequence.NewChainWalker(nil, nil)) {
			t.Fatal("lazy update started during cooldown")
		}
		if got := gatherMetricValue(t, reg, skippedMetric, map[string]string{"reason": "cooldown"}); got != 1 {
			t.Fatalf("skipped{cooldown} = %v, want 1", got)
		}
	})

	t.Run("rate_limit", func(t *testing.T) {
		c, reg := newRegisteredCache(t, &Args{Size: 1024, LazyCacheTTL: 60, LazyUpdateQPS: ptrFloat(1000)})
		c.lazyLimiter = rate.NewLimiter(0, 0)
		if c.doLazyUpdate([]byte("k"), newCacheTestContext(false, "", ""), sequence.NewChainWalker(nil, nil)) {
			t.Fatal("lazy update started while rate limited")
		}
		if got := gatherMetricValue(t, reg, skippedMetric, map[string]string{"reason": "rate_limit"}); got != 1 {
			t.Fatalf("skipped{rate_limit} = %v, want 1", got)
		}
	})

	t.Run("inflight and concurrency", func(t *testing.T) {
		c, reg := newRegisteredCache(t, &Args{
			Size:                 1024,
			LazyCacheTTL:         60,
			LazyUpdateQPS:        ptrFloat(1000),
			LazyUpdateConcurrent: 2,
		})
		t.Cleanup(c.abort)
		started := make(chan struct{}, 2)
		walker := sequence.NewChainWalker([]*sequence.ChainNode{{
			E: sequence.ExecutableFunc(func(ctx context.Context, _ *query_context.Context) error {
				started <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}),
		}}, nil)
		qCtx := newCacheTestContext(false, "", "")
		if !c.doLazyUpdate([]byte("a"), qCtx, walker) {
			t.Fatal("first lazy update rejected")
		}
		<-started
		if c.doLazyUpdate([]byte("a"), qCtx, walker) {
			t.Fatal("duplicate inflight lazy update accepted")
		}
		if !c.doLazyUpdate([]byte("b"), qCtx, walker) {
			t.Fatal("second lazy update rejected")
		}
		<-started
		if c.doLazyUpdate([]byte("c"), qCtx, walker) {
			t.Fatal("lazy update beyond concurrency cap accepted")
		}
		if got := gatherMetricValue(t, reg, skippedMetric, map[string]string{"reason": "inflight"}); got != 1 {
			t.Fatalf("skipped{inflight} = %v, want 1", got)
		}
		if got := gatherMetricValue(t, reg, skippedMetric, map[string]string{"reason": "concurrency"}); got != 1 {
			t.Fatalf("skipped{concurrency} = %v, want 1", got)
		}
		if got := gatherMetricValue(t, reg, "mosdns_neo_cache_lazy_update_inflight", nil); got != 2 {
			t.Fatalf("lazy_update_inflight = %v, want 2", got)
		}
		c.abort()
		if got := gatherMetricValue(t, reg, "mosdns_neo_cache_lazy_update_inflight", nil); got != 0 {
			t.Fatalf("lazy_update_inflight after abort = %v, want 0", got)
		}
	})
}

func TestCacheInitMetricsAndAbort(t *testing.T) {
	m, err := coremain.NewMosdnsNeo(&coremain.Config{Log: mlog.LogConfig{Level: "error"}, QueryTimeout: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		m.GetSafeClose().SendCloseSignal(nil)
		_ = m.GetSafeClose().WaitClosed()
	}()

	bp := coremain.NewBP("cache-init", m)
	plugin, err := Init(bp, &Args{Size: 1024, LazyCacheTTL: 60})
	if err != nil {
		t.Fatal(err)
	}
	p := plugin.(*Cache)
	if p.lazyTimeout != 3*time.Second {
		t.Fatalf("lazyTimeout = %v, want 3s", p.lazyTimeout)
	}
	// The cache API must be mounted by Init.
	rec := httptest.NewRecorder()
	m.GetAPIRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/plugins/cache-init/flush", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("flush api status = %d, want 200", rec.Code)
	}

	reg := prometheus.NewRegistry()
	if err := p.RegMetricsTo(prometheus.WrapRegistererWithPrefix("mosdns_neo_cache_", reg)); err != nil {
		t.Fatal(err)
	}
	if err := p.RegMetricsTo(prometheus.WrapRegistererWithPrefix("mosdns_neo_cache_", reg)); err == nil {
		t.Fatal("duplicate RegMetricsTo succeeded")
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"mosdns_neo_cache_query_total":                 true,
		"mosdns_neo_cache_hit_total":                   true,
		"mosdns_neo_cache_lazy_hit_total":              true,
		"mosdns_neo_cache_lazy_update_total":           true,
		"mosdns_neo_cache_lazy_update_err_total":       true,
		"mosdns_neo_cache_lazy_update_exhausted_total": true,
		"mosdns_neo_cache_lazy_update_inflight":        true,
		"mosdns_neo_cache_size_current":                true,
	}
	for _, f := range families {
		delete(want, f.GetName())
	}
	if len(want) != 0 {
		t.Fatalf("missing metrics: %v", want)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	// abort must cancel in-flight lazy updates without writing a dump file.
	dumpFile := filepath.Join(t.TempDir(), "cache.dump")
	aborted, err := NewCache(&Args{Size: 1024, LazyCacheTTL: 60, DumpFile: dumpFile}, Opts{})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan struct{})
	walker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(ctx context.Context, _ *query_context.Context) error {
			close(started)
			<-ctx.Done()
			close(done)
			return ctx.Err()
		}),
	}}, nil)
	if !aborted.doLazyUpdate([]byte("abort-key"), newCacheTestContext(false, "", ""), walker) {
		t.Fatal("lazy update rejected before abort")
	}
	<-started
	aborted.abort()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("abort did not cancel lazy update")
	}
	if _, err := os.Stat(dumpFile); !os.IsNotExist(err) {
		t.Fatalf("abort wrote dump file, stat err = %v", err)
	}
}
