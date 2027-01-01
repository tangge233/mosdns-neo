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
 * along with this program.  If not, see <http://www.gnu.org/licenses/>.
 */

package cache

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/proto"
)

func slotExpAndMsgExp(t *testing.T, st *store, key []byte) (int64, int64) {
	t.Helper()
	hash := hashKey(key)
	sd := &st.shards[st.shardIndex(hash)]
	sd.mu.RLock()
	defer sd.mu.RUnlock()
	idx := sd.findLocked(key, hash)
	if idx < 0 {
		t.Fatal("key not found in store")
	}
	return sd.slots[idx].exp, sd.slots[idx].it.msgExp
}

func testResponseMsg(rcode int, ttl uint32, answer bool) *dns.Msg {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	r := new(dns.Msg)
	r.SetReply(q)
	r.Rcode = rcode
	if answer {
		r.Answer = []dns.RR{&dns.A{
			Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl},
			A:   net.ParseIP("192.0.2.1").To4(),
		}}
	}
	return r
}

func TestSaveRespCacheLazyRetention(t *testing.T) {
	t.Run("lazy shorter than message ttl", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 300, true)
		before := time.Now()
		if !saveRespToCache([]byte("lazy-1"), resp, nil, st, 60) {
			t.Fatal("response was not cached")
		}
		after := time.Now()
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("lazy-1"))
		if got := slotExp - msgExp; got != int64(60*time.Second) {
			t.Fatalf("cache ttl - msg ttl = %v, want 60s", time.Duration(got))
		}
		if msgExp < before.Add(300*time.Second).UnixNano() || msgExp > after.Add(300*time.Second).UnixNano() {
			t.Fatalf("msgExp = %d, want now+300s in [%d,%d]", msgExp, before.Add(300*time.Second).UnixNano(), after.Add(300*time.Second).UnixNano())
		}
		if it, fixed, lazy := lookupCachedItem([]byte("lazy-1"), st, 5, msgExp+1); it == nil || fixed != 5 || !lazy {
			t.Fatalf("expected stale lazy hit after msg TTL: got it=%v fixed=%d lazy=%v", it, fixed, lazy)
		}
		if it, _, lazy := lookupCachedItem([]byte("lazy-1"), st, 5, slotExp+1); it != nil || lazy {
			t.Fatal("entry should be gone after cache slot expiration")
		}
	})

	t.Run("lazy longer than message ttl", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 300, true)
		if !saveRespToCache([]byte("lazy-2"), resp, nil, st, 86400) {
			t.Fatal("response was not cached")
		}
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("lazy-2"))
		if got := slotExp - msgExp; got != int64(86400*time.Second) {
			t.Fatalf("cache ttl - msg ttl = %v, want 86400s", time.Duration(got))
		}
	})

	t.Run("lazy disabled", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 300, true)
		if !saveRespToCache([]byte("lazy-0"), resp, nil, st, 0) {
			t.Fatal("response was not cached")
		}
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("lazy-0"))
		if slotExp != msgExp {
			t.Fatalf("slotExp=%d != msgExp=%d with lazy disabled", slotExp, msgExp)
		}
	})
}

func TestSaveRespCacheLazyAppliesToAllCacheableResponses(t *testing.T) {
	t.Run("NXDOMAIN", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeNameError, 0, false)
		before := time.Now()
		if !saveRespToCache([]byte("nx"), resp, nil, st, 60) {
			t.Fatal("NXDOMAIN was not cached")
		}
		after := time.Now()
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("nx"))
		if slotExp-msgExp != int64(60*time.Second) {
			t.Fatalf("lazy retention = %v, want 60s", time.Duration(slotExp-msgExp))
		}
		if msgExp < before.Add(30*time.Second).UnixNano() || msgExp > after.Add(30*time.Second).UnixNano() {
			t.Fatal("NXDOMAIN message TTL is not 30s")
		}
	})

	t.Run("SERVFAIL", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeServerFailure, 0, false)
		before := time.Now()
		if !saveRespToCache([]byte("sf"), resp, nil, st, 60) {
			t.Fatal("SERVFAIL was not cached")
		}
		after := time.Now()
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("sf"))
		if slotExp-msgExp != int64(60*time.Second) {
			t.Fatalf("lazy retention = %v, want 60s", time.Duration(slotExp-msgExp))
		}
		if msgExp < before.Add(5*time.Second).UnixNano() || msgExp > after.Add(5*time.Second).UnixNano() {
			t.Fatal("SERVFAIL message TTL is not 5s")
		}
	})

	t.Run("NOERROR empty answer with SOA", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 0, false)
		soa := dnsutils.FakeSOA("example.com.")
		soa.Hdr.Ttl = 100
		resp.Ns = []dns.RR{soa}
		before := time.Now()
		if !saveRespToCache([]byte("nodata"), resp, nil, st, 60) {
			t.Fatal("NODATA was not cached")
		}
		after := time.Now()
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("nodata"))
		if slotExp-msgExp != int64(60*time.Second) {
			t.Fatalf("lazy retention = %v, want 60s", time.Duration(slotExp-msgExp))
		}
		if msgExp < before.Add(100*time.Second).UnixNano() || msgExp > after.Add(100*time.Second).UnixNano() {
			t.Fatal("NODATA message TTL is not min(minTTL,300)=100s")
		}
	})

	t.Run("NOERROR empty answer without records not cached", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 0, false)
		if saveRespToCache([]byte("empty"), resp, nil, st, 60) {
			t.Fatal("empty record-less NOERROR should not be cached")
		}
	})
}

func TestSaveRespCacheRetentionCaps(t *testing.T) {
	t.Run("large record ttl capped", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 400_000_000, true) // > 10 years in seconds
		before := time.Now()
		if !saveRespToCache([]byte("cap-ttl"), resp, nil, st, 0) {
			t.Fatal("response was not cached")
		}
		after := time.Now()
		_, msgExp := slotExpAndMsgExp(t, st, []byte("cap-ttl"))
		if msgExp < before.Add(maxDumpExpiration).UnixNano() || msgExp > after.Add(maxDumpExpiration).UnixNano() {
			t.Fatalf("msgExp = %d, want capped near now+maxDumpExpiration", msgExp)
		}
	})

	t.Run("message ttl plus lazy capped", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		resp := testResponseMsg(dns.RcodeSuccess, 300, true)
		before := time.Now()
		if !saveRespToCache([]byte("cap-lazy"), resp, nil, st, int(maxCacheTTLSeconds)) {
			t.Fatal("response was not cached")
		}
		after := time.Now()
		slotExp, msgExp := slotExpAndMsgExp(t, st, []byte("cap-lazy"))
		if slotExp < before.Add(maxDumpExpiration).UnixNano() || slotExp > after.Add(maxDumpExpiration).UnixNano() {
			t.Fatalf("slotExp = %d, want capped near now+maxDumpExpiration", slotExp)
		}
		if msgExp > slotExp {
			t.Fatal("msgExp exceeds cache slot expiration")
		}
	})
}

func encodeRawDump(t *testing.T, blocks ...*CacheDumpBlock) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	gw.Name = dumpHeader
	for _, block := range blocks {
		b, err := proto.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var header [8]byte
		binary.BigEndian.PutUint64(header[:], uint64(len(b)))
		if _, err := gw.Write(header[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := gw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func dumpMsg(t *testing.T) []byte {
	t.Helper()
	resp := testResponseMsg(dns.RcodeSuccess, 300, true)
	b, err := resp.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadDumpRejectsInvalidMetadataAtomically(t *testing.T) {
	nowSec := time.Now().Unix()
	validMsg := dumpMsg(t)
	validEntry := func(key string) *CachedEntry {
		return &CachedEntry{
			Key:                 []byte(key),
			Msg:                 validMsg,
			CacheExpirationTime: nowSec + 3600,
			MsgExpirationTime:   nowSec + 3600,
			MsgStoredTime:       nowSec - 10,
		}
	}

	tests := []struct {
		name    string
		blocks  []*CacheDumpBlock
		wantErr string
	}{
		{
			name: "cache expiration too far future",
			blocks: []*CacheDumpBlock{{Entries: []*CachedEntry{{
				Key:                 []byte("k"),
				Msg:                 validMsg,
				CacheExpirationTime: nowSec + maxCacheTTLSeconds + 100,
				MsgExpirationTime:   nowSec + 3600,
				MsgStoredTime:       nowSec,
			}}}},
			wantErr: "invalid cache expiration time",
		},
		{
			name: "negative msg expiration",
			blocks: []*CacheDumpBlock{{Entries: []*CachedEntry{{
				Key:                 []byte("k"),
				Msg:                 validMsg,
				CacheExpirationTime: nowSec + 3600,
				MsgExpirationTime:   -1,
				MsgStoredTime:       nowSec,
			}}}},
			wantErr: "invalid cache expiration time",
		},
		{
			name: "max int64 expiration overflow",
			blocks: []*CacheDumpBlock{{Entries: []*CachedEntry{{
				Key:                 []byte("k"),
				Msg:                 validMsg,
				CacheExpirationTime: math.MaxInt64,
				MsgExpirationTime:   nowSec + 3600,
				MsgStoredTime:       nowSec,
			}}}},
			wantErr: "invalid cache expiration time",
		},
		{
			name: "stored time too far future",
			blocks: []*CacheDumpBlock{{Entries: []*CachedEntry{{
				Key:                 []byte("k"),
				Msg:                 validMsg,
				CacheExpirationTime: nowSec + 3600,
				MsgExpirationTime:   nowSec + 3600,
				MsgStoredTime:       nowSec + maxCacheTTLSeconds + 100,
			}}}},
			wantErr: "invalid cache stored time",
		},
		{
			name: "later invalid block does not commit earlier block",
			blocks: []*CacheDumpBlock{
				{Entries: []*CachedEntry{validEntry("good")}},
				{Entries: []*CachedEntry{{
					Key:                 []byte("bad"),
					Msg:                 validMsg,
					CacheExpirationTime: nowSec + maxCacheTTLSeconds + 100,
					MsgExpirationTime:   nowSec + 3600,
					MsgStoredTime:       nowSec,
				}}},
			},
			wantErr: "invalid cache expiration time",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newStore(1024, time.Hour, evictionSieve)
			defer st.Close()
			c := &Cache{backend: st}
			raw := encodeRawDump(t, tt.blocks...)
			if _, err := c.readDump(bytes.NewReader(raw)); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("readDump error = %v, want %q", err, tt.wantErr)
			}
			if got := st.Len(); got != 0 {
				t.Fatalf("failed dump left %d partially loaded entries", got)
			}
		})
	}
}

func TestReadDumpLegacyCompatibilityAndClamping(t *testing.T) {
	now := time.Now()
	nowSec := now.Unix()
	msg := dumpMsg(t)

	t.Run("cache expiration before msg expiration clamped", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		c := &Cache{backend: st}
		key := []byte("legacy")
		cacheExp := nowSec + 3600
		msgExp := nowSec + 7200
		raw := encodeRawDump(t, &CacheDumpBlock{Entries: []*CachedEntry{{
			Key:                 key,
			Msg:                 msg,
			CacheExpirationTime: cacheExp,
			MsgExpirationTime:   msgExp,
			MsgStoredTime:       nowSec - 30,
		}}})
		en, err := c.readDump(bytes.NewReader(raw))
		if err != nil || en != 1 {
			t.Fatalf("readDump = %d, %v; want 1, nil", en, err)
		}
		it, ok := st.get(key, now.UnixNano())
		if !ok {
			t.Fatal("legacy dump entry was not loaded")
		}
		if it.msgExp != cacheExp*int64(time.Second) {
			t.Fatalf("msgExp = %d, want clamped to cacheExp %d", it.msgExp, cacheExp*int64(time.Second))
		}
	})

	t.Run("future stored time clamped to now", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		c := &Cache{backend: st}
		key := []byte("future-stored")
		raw := encodeRawDump(t, &CacheDumpBlock{Entries: []*CachedEntry{{
			Key:                 key,
			Msg:                 msg,
			CacheExpirationTime: nowSec + 3600,
			MsgExpirationTime:   nowSec + 3600,
			MsgStoredTime:       nowSec + 1800,
		}}})
		beforeLoad := time.Now().UnixNano()
		if _, err := c.readDump(bytes.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
		it, ok := st.get(key, time.Now().UnixNano())
		if !ok {
			t.Fatal("entry not loaded")
		}
		if it.storedAt > time.Now().UnixNano() || it.storedAt < beforeLoad-int64(time.Second) {
			t.Fatalf("storedAt = %d not clamped near load time %d", it.storedAt, beforeLoad)
		}
	})

	t.Run("expired entry skipped", func(t *testing.T) {
		st := newStore(1024, time.Hour, evictionSieve)
		defer st.Close()
		c := &Cache{backend: st}
		key := []byte("expired")
		raw := encodeRawDump(t, &CacheDumpBlock{Entries: []*CachedEntry{{
			Key:                 key,
			Msg:                 msg,
			CacheExpirationTime: nowSec - 10,
			MsgExpirationTime:   nowSec - 10,
			MsgStoredTime:       nowSec - 100,
		}}})
		en, err := c.readDump(bytes.NewReader(raw))
		if err != nil || en != 1 {
			t.Fatalf("readDump = %d, %v; want 1, nil", en, err)
		}
		if st.Len() != 0 {
			t.Fatalf("expired dump entry was loaded, len=%d", st.Len())
		}
	})
}

func TestDumpRoundTripAllAlgorithms(t *testing.T) {
	for _, kind := range testEvictionKinds {
		t.Run(kind.String(), func(t *testing.T) {
			c, err := NewCache(&Args{Size: 4096, Algorithm: kind.String()}, Opts{})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			resp := testResponseMsg(dns.RcodeSuccess, 300, true)
			now := time.Now()
			for i := 0; i < 20; i++ {
				key := []byte("dump-key-" + string(rune('a'+i)))
				it, err := newItemFromMsg(key, resp, nil, now, now.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				c.backend.put(it, now.Add(time.Hour).UnixNano(), now.UnixNano())
			}
			var buf bytes.Buffer
			wrote, err := c.writeDump(&buf)
			if err != nil || wrote != 20 {
				t.Fatalf("writeDump = %d, %v; want 20, nil", wrote, err)
			}
			c.backend.Flush()
			loaded, err := c.readDump(bytes.NewReader(buf.Bytes()))
			if err != nil || loaded != wrote {
				t.Fatalf("readDump = %d, %v; want %d, nil", loaded, err, wrote)
			}
			if got := c.backend.Len(); got != 20 {
				t.Fatalf("cache len after dump load = %d, want 20", got)
			}
		})
	}
}

func TestGetMsgKeyConcurrentSharedClientOpt(t *testing.T) {
	qCtx := newCacheTestContext(true, "192.0.2.1", "")
	clientOpt := qCtx.ClientOpt()
	clientOpt.Hdr.Ttl = 0x01008000
	clientOpt.Hdr.Rdlength = 123
	want := mustMsgKey(t, qCtx)
	origTTL := clientOpt.Hdr.Ttl
	origRdlength := clientOpt.Hdr.Rdlength

	const workers = 8
	const iterations = 100
	ctxs := make([]*query_context.Context, workers)
	for i := range ctxs {
		ctxs[i] = qCtx.Copy()
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(ctx *query_context.Context) {
			defer wg.Done()
			<-start
			for j := 0; j < iterations; j++ {
				key, buf, ok := getMsgKey(ctx)
				if !ok {
					errs <- errors.New("getMsgKey returned ok=false")
					return
				}
				if string(key) != want {
					pool.ReleaseBuf(buf)
					errs <- errors.New("getMsgKey produced a different key")
					return
				}
				pool.ReleaseBuf(buf)
			}
		}(ctxs[i])
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent getMsgKey failed: %v", err)
	}
	if clientOpt.Hdr.Ttl != origTTL || clientOpt.Hdr.Rdlength != origRdlength {
		t.Fatalf("getMsgKey mutated shared clientOpt: ttl=%x rdlength=%d", clientOpt.Hdr.Ttl, clientOpt.Hdr.Rdlength)
	}
}

func TestCacheExecAllAlgorithms(t *testing.T) {
	for _, kind := range testEvictionKinds {
		t.Run(kind.String(), func(t *testing.T) {
			c := mustNewCache(t, &Args{Size: 1024, Algorithm: kind.String()})
			seedCtx := newCacheTestContext(false, "", "")
			resp := testResponseMsg(dns.RcodeSuccess, 300, true)
			msgKey := mustMsgKey(t, seedCtx)
			if !saveRespToCache([]byte(msgKey), resp, nil, c.backend, 0) {
				t.Fatal("seed response was not cached")
			}

			qCtx := newCacheTestContext(false, "", "")
			var got *dns.Msg
			walker := sequence.NewChainWalker([]*sequence.ChainNode{{
				E: sequence.ExecutableFunc(func(_ context.Context, q *query_context.Context) error {
					if !q.HasResponse() {
						t.Error("cache hit did not attach response")
					}
					got = q.R()
					return nil
				}),
			}}, nil)
			if err := c.Exec(context.Background(), qCtx, walker); err != nil {
				t.Fatal(err)
			}
			if got == nil || len(got.Answer) != 1 {
				t.Fatalf("cached response = %v, want one answer", got)
			}

			replacement := testResponseMsg(dns.RcodeSuccess, 300, true)
			replacement.Answer[0].(*dns.A).A = net.ParseIP("192.0.2.99").To4()
			walker2 := sequence.NewChainWalker([]*sequence.ChainNode{{
				E: sequence.ExecutableFunc(func(_ context.Context, q *query_context.Context) error {
					q.SetResponse(replacement)
					return nil
				}),
			}}, nil)
			if err := c.Exec(context.Background(), newCacheTestContext(false, "", ""), walker2); err != nil {
				t.Fatal(err)
			}
			after, ok := lookupRaw([]byte(msgKey), c.backend)
			if !ok || after == nil {
				t.Fatal("cached entry missing after replacement")
			}
			m := after.Unpack(1, 0)
			if m == nil || len(m.Answer) != 1 || m.Answer[0].(*dns.A).A.String() != "192.0.2.99" {
				t.Fatalf("replacement answer = %v, want 192.0.2.99", m)
			}
		})
	}
}

func TestCacheLazyUpdateCloseCancelsAndWaits(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024, LazyCacheTTL: 60})
	qCtx := newCacheTestContext(false, "", "")
	msgKey := mustMsgKey(t, qCtx)

	started := make(chan struct{})
	var once sync.Once
	walker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(ctx context.Context, _ *query_context.Context) error {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return ctx.Err()
		}),
	}}, nil)

	c.doLazyUpdate([]byte(msgKey), qCtx, walker)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("lazy update did not start")
	}

	done := make(chan struct{})
	go func() {
		_ = c.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Cache.Close did not cancel and wait for lazy update")
	}

	c.lazyMu.Lock()
	inflight := len(c.lazyInflight)
	closing := c.lazyClosing
	c.lazyMu.Unlock()
	if inflight != 0 || !closing {
		t.Fatalf("after close: inflight=%d closing=%v, want 0/true", inflight, closing)
	}
	if c.beginLazyUpdate("late") {
		c.endLazyUpdate("late")
		t.Fatal("lazy update accepted after Close")
	}
}

func TestLazyUpdateRateAndConcurrencyCaps(t *testing.T) {
	c := mustNewCache(t, &Args{
		Size:                 1024,
		LazyCacheTTL:         60,
		LazyUpdateQPS:        ptrFloat(1000),
		LazyUpdateConcurrent: 2,
	})
	// Burst 1 with a fast refill exercises the rate gate deterministically.
	c.lazyLimiter = rate.NewLimiter(rate.Limit(1000), 1)

	if !c.beginLazyUpdate("a") {
		t.Fatal("first lazy update rejected")
	}
	if c.beginLazyUpdate("b") {
		c.endLazyUpdate("b")
		t.Fatal("rate-limited lazy update accepted")
	}
	c.endLazyUpdate("a")

	deadline := time.Now().Add(time.Second)
	for !c.beginLazyUpdate("b") {
		if time.Now().After(deadline) {
			t.Fatal("rate limiter did not refill")
		}
		time.Sleep(time.Millisecond)
	}
	// Disable the rate gate to exercise the concurrency cap in isolation.
	c.lazyLimiter = rate.NewLimiter(rate.Inf, maxConcurrentLazyUpdates)
	if !c.beginLazyUpdate("c") {
		c.endLazyUpdate("b")
		t.Fatal("second concurrent lazy update rejected")
	}
	if c.beginLazyUpdate("d") {
		c.endLazyUpdate("d")
		t.Fatal("lazy update beyond concurrency cap accepted")
	}
	c.endLazyUpdate("b")
	c.endLazyUpdate("c")
}

func TestLazyUpdateFailureCooldown(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024, LazyCacheTTL: 60, LazyRetryInterval: 30})
	c.lazyRetryInterval = 30 * time.Millisecond

	qCtx := newCacheTestContext(false, "", "")
	walker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(context.Context, *query_context.Context) error {
			return errors.New("upstream timeout")
		}),
	}}, nil)

	if !c.doLazyUpdate([]byte("failed-key"), qCtx, walker) {
		t.Fatal("initial lazy update rejected")
	}

	deadline := time.Now().Add(time.Second)
	for {
		c.lazyMu.Lock()
		inflight := len(c.lazyInflight)
		c.lazyMu.Unlock()
		if inflight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lazy update did not finish")
		}
		time.Sleep(time.Millisecond)
	}

	if c.beginLazyUpdate("failed-key") {
		c.endLazyUpdate("failed-key")
		t.Fatal("failed key retried immediately without cooldown")
	}
	if !c.beginLazyUpdate("other-key") {
		t.Fatal("other key blocked by failed key cooldown")
	}
	c.endLazyUpdate("other-key")

	deadline = time.Now().Add(time.Second)
	for !c.beginLazyUpdate("failed-key") {
		if time.Now().After(deadline) {
			t.Fatal("failed key was not retried after cooldown")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.endLazyUpdate("failed-key")
}

func waitLazyInflightZero(t *testing.T, c *Cache) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		c.lazyMu.Lock()
		inflight := len(c.lazyInflight)
		c.lazyMu.Unlock()
		if inflight == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("lazy update did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLazyMaxRetryExpiresSlot(t *testing.T) {
	c := mustNewCache(t, &Args{
		Size:                 1024,
		LazyCacheTTL:         60,
		LazyUpdateQPS:        ptrFloat(1000),
		LazyUpdateConcurrent: 4,
		LazyRetryInterval:    1,
		LazyMaxRetry:         2,
	})
	c.lazyRetryInterval = 10 * time.Millisecond

	qCtx := newCacheTestContext(false, "", "")
	msgKey := mustMsgKey(t, qCtx)
	now := time.Now()
	resp := new(dns.Msg)
	resp.SetReply(qCtx.Q())
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: qCtx.Q().Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 1},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	it, err := newItemFromMsg([]byte(msgKey), resp, nil, now.Add(-time.Hour), now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	storeItem(msgKey, it, now.Add(time.Hour), c.backend)

	failWalker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(context.Context, *query_context.Context) error {
			return errors.New("upstream timeout")
		}),
	}}, nil)

	for attempt := 1; attempt <= 2; attempt++ {
		if !c.doLazyUpdate([]byte(msgKey), qCtx, failWalker) {
			t.Fatalf("lazy update #%d rejected", attempt)
		}
		waitLazyInflightZero(t, c)
		_, _, lazyHit := lookupCachedItem([]byte(msgKey), c.backend, expiredMsgTtl, time.Now().UnixNano())
		if attempt < 2 && !lazyHit {
			t.Fatalf("slot expired before lazy_max_retry was reached (attempt %d)", attempt)
		}
		if attempt == 2 && lazyHit {
			t.Fatal("slot still serves lazy hits after lazy_max_retry was exhausted")
		}
		if attempt < 2 {
			deadline := time.Now().Add(time.Second)
			for !c.beginLazyUpdate(msgKey) {
				if time.Now().After(deadline) {
					t.Fatal("cooldown did not expire between retries")
				}
				time.Sleep(2 * time.Millisecond)
			}
			c.endLazyUpdate(msgKey)
		}
	}

	// Foreground cache miss must now go upstream and store a fresh response.
	fresh := new(dns.Msg)
	fresh.SetReply(qCtx.Q())
	fresh.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: qCtx.Q().Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.ParseIP("192.0.2.2").To4(),
	}}
	foregroundWalker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(_ context.Context, q *query_context.Context) error {
			q.SetResponse(fresh.Copy())
			return nil
		}),
	}}, nil)
	if err := c.Exec(context.Background(), qCtx, foregroundWalker); err != nil {
		t.Fatal(err)
	}
	got, _, lazyHit := lookupCachedItem([]byte(msgKey), c.backend, expiredMsgTtl, time.Now().UnixNano())
	if got == nil || lazyHit {
		t.Fatalf("fresh foreground response not cached: it=%v lazyHit=%v", got, lazyHit)
	}
	if m := got.Unpack(qCtx.Q().Id, 0); m == nil || len(m.Answer) != 1 || m.Answer[0].(*dns.A).A.String() != "192.0.2.2" {
		t.Fatalf("cached answer = %v, want 192.0.2.2", m)
	}
}

func TestLazyUpdateDisabledAndTimeout(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024, LazyCacheTTL: 60, LazyUpdateQPS: ptrFloat(0)})
	if c.doLazyUpdate([]byte("k"), newCacheTestContext(false, "", ""), sequence.NewChainWalker(nil, nil)) {
		t.Fatal("lazy update started with lazy_update_qps=0")
	}
	if c.lazyTimeout != defaultLazyUpdateTimeout {
		t.Fatalf("default lazyTimeout = %v, want %v", c.lazyTimeout, defaultLazyUpdateTimeout)
	}

	custom, err := NewCache(&Args{Size: 1024, LazyCacheTTL: 60}, Opts{QueryTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer custom.Close()
	if custom.lazyTimeout != 3*time.Second {
		t.Fatalf("lazyTimeout = %v, want 3s", custom.lazyTimeout)
	}
}
