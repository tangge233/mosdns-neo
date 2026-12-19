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
	"bytes"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
)

func Test_cachePlugin_Dump(t *testing.T) {
	c := NewCache(&Args{Size: 16 * dumpBlockSize}, Opts{}) // Big enough to create dump fragments.

	resp := new(dns.Msg)
	resp.SetQuestion("test.", dns.TypeA)
	resp.Response = true

	now := time.Now()
	hourLater := now.Add(time.Hour)
	v := &item{
		resp:           resp,
		storedTime:     now,
		expirationTime: hourLater,
	}

	// Fill the cache
	for i := 0; i < 32*dumpBlockSize; i++ {
		c.backend.Store(key(strconv.Itoa(i)), v, hourLater)
	}

	buf := new(bytes.Buffer)
	enw, err := c.writeDump(buf)
	if err != nil {
		t.Fatal(err)
	}
	enr, err := c.readDump(buf)
	if err != nil {
		t.Fatal(err)
	}

	if enw != enr {
		t.Fatalf("read err, wrote %d entries, read %d", enw, enr)
	}
}

func newCacheTestContext(do bool, clientECS, effectiveECS string) *query_context.Context {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.SetEdns0(1232, do)
	if clientECS != "" {
		q.IsEdns0().Option = append(q.IsEdns0().Option, &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
			Address: net.ParseIP(clientECS).To4(),
		})
	}
	ctx := query_context.NewContext(q)
	if effectiveECS != "" {
		ctx.QOpt().Option = append(ctx.QOpt().Option, &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
			Address: net.ParseIP(effectiveECS).To4(),
		})
	}
	return ctx
}

func Test_cachePlugin_DumpPreservesStoredTime(t *testing.T) {
	c := NewCache(&Args{Size: 1024}, Opts{})
	resp := new(dns.Msg)
	resp.SetQuestion("example.com.", dns.TypeA)
	resp.Response = true
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 3600},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	now := time.Now()
	c.backend.Store("k", &item{resp: resp, storedTime: now, expirationTime: now.Add(time.Hour)}, now.Add(time.Hour))

	buf := new(bytes.Buffer)
	if _, err := c.writeDump(buf); err != nil {
		t.Fatal(err)
	}
	c.backend.Flush()
	if _, err := c.readDump(buf); err != nil {
		t.Fatal(err)
	}
	got, lazy := getRespFromCache("k", c.backend, false, 0)
	if lazy || got == nil || len(got.Answer) != 1 {
		t.Fatalf("restored cached response = %v (lazy=%v)", got, lazy)
	}
	if ttl := got.Answer[0].Header().Ttl; ttl < 3000 {
		t.Fatalf("restored TTL = %d, want near 3600 (stored time must be preserved)", ttl)
	}
}

func TestGetMsgKey_EDNSIsolation(t *testing.T) {
	keys := map[string]string{
		"plain":           getMsgKey(newCacheTestContext(false, "", "")),
		"do":              getMsgKey(newCacheTestContext(true, "", "")),
		"client ECS":      getMsgKey(newCacheTestContext(false, "192.0.2.1", "")),
		"effective ECS 1": getMsgKey(newCacheTestContext(false, "", "198.51.100.1")),
		"effective ECS 2": getMsgKey(newCacheTestContext(false, "", "198.51.101.1")),
	}
	seen := make(map[string]string)
	for name, k := range keys {
		if k == "" {
			t.Fatalf("%s produced an empty cache key", name)
		}
		if prev, ok := seen[k]; ok {
			t.Fatalf("%s and %s share cache key", prev, name)
		}
		seen[k] = name
	}
}

func TestCachedResponseRestoresUpstreamOPT(t *testing.T) {
	c := NewCache(&Args{Size: 16}, Opts{})
	defer c.Close()

	resp := new(dns.Msg)
	resp.SetQuestion("example.com.", dns.TypeA)
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	upstreamOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT}}
	ack := &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24, SourceScope: 24,
		Address: net.ParseIP("192.0.2.0").To4(),
	}
	upstreamOpt.Option = []dns.EDNS0{ack}

	if !saveRespToCache("test-key", resp, upstreamOpt, c.backend, 0) {
		t.Fatal("response was not cached")
	}
	got, lazy := getRespFromCache("test-key", c.backend, false, 0)
	if lazy || got == nil {
		t.Fatal("cached response was not returned")
	}
	gotOpt := got.IsEdns0()
	if gotOpt == nil || len(gotOpt.Option) != 1 {
		t.Fatalf("cached response OPT = %v, want upstream OPT preserved", gotOpt)
	}
	if gotOpt.Option[0].String() != ack.String() {
		t.Fatalf("cached OPT option = %s, want %s", gotOpt.Option[0], ack)
	}

	ctx := query_context.NewContext(new(dns.Msg))
	ctx.SetResponse(got)
	if ctx.UpstreamOpt() == nil || len(ctx.UpstreamOpt().Option) != 1 {
		t.Fatalf("UpstreamOpt = %v, want restored OPT", ctx.UpstreamOpt())
	}
}
