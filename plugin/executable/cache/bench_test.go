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
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
)

func benchQueryContext() *query_context.Context {
	q := new(dns.Msg)
	q.SetQuestion("www.example.com.", dns.TypeA)
	q.SetEdns0(1232, false)
	return query_context.NewContext(q)
}

func benchResponse() (*dns.Msg, *dns.OPT) {
	resp := new(dns.Msg)
	resp.SetQuestion("www.example.com.", dns.TypeA)
	resp.Response = true
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "www.example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	opt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1232}}
	return resp, opt
}

func BenchmarkGetMsgKey(b *testing.B) {
	qCtx := benchQueryContext()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key, buf, ok := getMsgKey(qCtx)
		if !ok || len(key) == 0 {
			b.Fatal("getMsgKey failed")
		}
		pool.ReleaseBuf(buf)
	}
}

func BenchmarkStoreGet(b *testing.B) {
	for _, kind := range testEvictionKinds {
		b.Run(kind.String(), func(b *testing.B) {
			st := newStore(4096, time.Hour, kind)
			defer st.Close()
			resp, opt := benchResponse()
			key := []byte("benchmark-cache-key-with-realistic-length-0123456789-0123456789-0123456789")
			now := time.Now()
			it, err := newItemFromMsg(key, resp, opt, now, now.Add(time.Hour))
			if err != nil {
				b.Fatal(err)
			}
			st.put(it, now.Add(time.Hour).UnixNano(), now.UnixNano())

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if got, ok := st.get(key, now.UnixNano()); !ok || got == nil {
					b.Fatal("miss")
				}
			}
		})
	}
}

func BenchmarkStoreGetParallel(b *testing.B) {
	for _, kind := range testEvictionKinds {
		b.Run(kind.String(), func(b *testing.B) {
			st := newStore(4096, time.Hour, kind)
			defer st.Close()
			resp, opt := benchResponse()
			key := []byte("benchmark-parallel-cache-key-with-realistic-length-0123456789")
			now := time.Now()
			nowNano := now.UnixNano()
			it, err := newItemFromMsg(key, resp, opt, now, now.Add(time.Hour))
			if err != nil {
				b.Fatal(err)
			}
			st.put(it, now.Add(time.Hour).UnixNano(), nowNano)

			var failed atomic.Bool
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if got, ok := st.get(key, nowNano); !ok || got == nil {
						failed.Store(true)
						return
					}
				}
			})
			if failed.Load() {
				b.Fatal("parallel get missed")
			}
		})
	}
}

func BenchmarkStorePut(b *testing.B) {
	for _, kind := range testEvictionKinds {
		b.Run(kind.String(), func(b *testing.B) {
			st := newStore(1024, time.Hour, kind)
			defer st.Close()
			resp, opt := benchResponse()
			now := time.Now()
			nowNano := now.UnixNano()
			exp := now.Add(time.Hour).UnixNano()

			const itemCount = 2048
			items := make([]*item, itemCount)
			for i := 0; i < itemCount; i++ {
				key := []byte(fmt.Sprintf("benchmark-put-key-%04d-0123456789-0123456789", i))
				it, err := newItemFromMsg(key, resp, opt, now, now.Add(time.Hour))
				if err != nil {
					b.Fatal(err)
				}
				items[i] = it
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				st.put(items[i%itemCount], exp, nowNano)
			}
		})
	}
}

func BenchmarkCacheExecHit(b *testing.B) {
	for _, kind := range testEvictionKinds {
		b.Run(kind.String(), func(b *testing.B) {
			c, err := NewCache(&Args{Size: 1024, Algorithm: kind.String()}, Opts{})
			if err != nil {
				b.Fatal(err)
			}
			defer c.Close()
			seedCtx := benchQueryContext()
			resp, opt := benchResponse()
			key, buf, ok := getMsgKey(seedCtx)
			if !ok {
				b.Fatal("getMsgKey failed")
			}
			if !saveRespToCache(key, resp, opt, c.backend, 0) {
				pool.ReleaseBuf(buf)
				b.Fatal("save failed")
			}
			pool.ReleaseBuf(buf)

			walker := sequence.NewChainWalker([]*sequence.ChainNode{{
				E: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
					if !qCtx.HasResponse() {
						b.Error("missing cached response")
					}
					return nil
				}),
			}}, nil)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				qCtx := benchQueryContext()
				if err := c.Exec(context.Background(), qCtx, walker); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
