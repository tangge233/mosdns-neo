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
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"golang.org/x/time/rate"
)

func mustNewCache(t *testing.T, args *Args) *Cache {
	t.Helper()
	c, err := NewCache(args, Opts{})
	if err != nil {
		t.Fatalf("NewCache: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func mustMsgKey(t *testing.T, qCtx *query_context.Context) string {
	t.Helper()
	keyBytes, buf, ok := getMsgKey(qCtx)
	if !ok {
		t.Fatal("getMsgKey failed")
	}
	defer pool.ReleaseBuf(buf)
	return string(keyBytes)
}

func lookupRaw(keyBytes []byte, backend *store) (*item, bool) {
	return backend.get(keyBytes, time.Now().UnixNano())
}

func storeItem(key string, it *item, exp time.Time, backend *store) {
	backend.put(it, exp.UnixNano(), time.Now().UnixNano())
}

func Test_cachePlugin_Dump(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 16 * dumpBlockSize}) // Big enough to create dump fragments.

	resp := new(dns.Msg)
	resp.SetQuestion("test.", dns.TypeA)
	resp.Response = true

	now := time.Now()
	hourLater := now.Add(time.Hour)

	// Fill the cache
	for i := 0; i < 32*dumpBlockSize; i++ {
		k := strconv.Itoa(i)
		v, err := newItemFromMsg([]byte(k), resp, nil, now, hourLater)
		if err != nil {
			t.Fatal(err)
		}
		storeItem(k, v, hourLater, c.backend)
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
	c := mustNewCache(t, &Args{Size: 1024})
	resp := new(dns.Msg)
	resp.SetQuestion("example.com.", dns.TypeA)
	resp.Response = true
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 3600},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	now := time.Now()
	it, err := newItemFromMsg([]byte("k"), resp, nil, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	storeItem("k", it, now.Add(time.Hour), c.backend)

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
		"plain":           mustMsgKey(t, newCacheTestContext(false, "", "")),
		"do":              mustMsgKey(t, newCacheTestContext(true, "", "")),
		"client ECS":      mustMsgKey(t, newCacheTestContext(false, "192.0.2.1", "")),
		"effective ECS 1": mustMsgKey(t, newCacheTestContext(false, "", "198.51.100.1")),
		"effective ECS 2": mustMsgKey(t, newCacheTestContext(false, "", "198.51.101.1")),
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
	c := mustNewCache(t, &Args{Size: 16})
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

	if !saveRespToCache([]byte("test-key"), resp, upstreamOpt, c.backend, 0) {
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

// legacyGetMsgKey is the previous key implementation, kept in tests to assert
// that optimized key generation stays byte-compatible with existing dumps.
func legacyGetMsgKey(qCtx *query_context.Context) string {
	q := qCtx.Q()
	if q == nil || q.Response || q.Opcode != dns.OpcodeQuery || len(q.Question) != 1 {
		return ""
	}
	keyQuery := q.Copy()
	keyQuery.Id = 0
	keyQuery.Compress = false
	queryWire, err := keyQuery.Pack()
	if err != nil {
		return ""
	}

	var clientOptWire []byte
	if clientOpt := qCtx.ClientOpt(); clientOpt != nil {
		m := &dns.Msg{Extra: []dns.RR{dns.Copy(clientOpt)}}
		clientOptWire, err = m.Pack()
		if err != nil {
			return ""
		}
	}

	buf := make([]byte, 1+4+len(queryWire)+4+len(clientOptWire))
	buf[0] = cacheKeyVersion
	binary.BigEndian.PutUint32(buf[1:], uint32(len(queryWire)))
	offset := 5
	offset += copy(buf[offset:], queryWire)
	binary.BigEndian.PutUint32(buf[offset:], uint32(len(clientOptWire)))
	offset += 4
	copy(buf[offset:], clientOptWire)
	return string(buf)
}

func TestGetMsgKeyMatchesLegacyEncoding(t *testing.T) {
	ctxs := map[string]*query_context.Context{
		"plain":           newCacheTestContext(false, "", ""),
		"do":              newCacheTestContext(true, "", ""),
		"client ECS":      newCacheTestContext(false, "192.0.2.1", ""),
		"effective ECS 1": newCacheTestContext(false, "", "198.51.100.1"),
		"effective ECS 2": newCacheTestContext(false, "", "198.51.101.1"),
	}

	noEDNS := new(dns.Msg)
	noEDNS.SetQuestion("example.com.", dns.TypeA)
	ctxs["no client EDNS"] = query_context.NewContext(noEDNS)

	upper := newCacheTestContext(true, "192.0.2.9", "")
	upper.Q().Question[0].Name = "WWW.Example.COM."
	upper.ClientOpt().Option = append(upper.ClientOpt().Option, &dns.EDNS0_PADDING{Padding: []byte{1, 2, 3, 4}})
	// Non-zero upper OPT TTL bits are cleared by legacy packing; getMsgKey must
	// reproduce that wire byte and still restore the caller's OPT afterwards.
	upper.QOpt().Hdr.Ttl = 0x01008000
	upper.ClientOpt().Hdr.Ttl = 0x01008000
	ctxs["mixed case + padding"] = upper

	for name, ctx := range ctxs {
		q := ctx.Q()
		oldID, oldCompress := q.Id, q.Compress
		qOpt := q.IsEdns0()
		var oldQOptTTL uint32
		if qOpt != nil {
			oldQOptTTL = qOpt.Hdr.Ttl
		}
		var oldClientOptTTL uint32
		var oldClientOptRdlength uint16
		if clientOpt := ctx.ClientOpt(); clientOpt != nil {
			oldClientOptTTL = clientOpt.Hdr.Ttl
			oldClientOptRdlength = clientOpt.Hdr.Rdlength
		}

		want := legacyGetMsgKey(ctx)
		keyBytes, buf, ok := getMsgKey(ctx)
		if !ok {
			t.Fatalf("%s: getMsgKey failed", name)
		}
		got := string(keyBytes)
		pool.ReleaseBuf(buf)
		if got != want {
			t.Fatalf("%s: key differs from legacy encoding", name)
		}
		if q.Id != oldID || q.Compress != oldCompress {
			t.Fatalf("%s: getMsgKey modified query header", name)
		}
		if qOpt != nil && qOpt.Hdr.Ttl != oldQOptTTL {
			t.Fatalf("%s: getMsgKey modified query OPT TTL", name)
		}
		if clientOpt := ctx.ClientOpt(); clientOpt != nil {
			if clientOpt.Hdr.Ttl != oldClientOptTTL {
				t.Fatalf("%s: getMsgKey modified client OPT TTL", name)
			}
			if clientOpt.Hdr.Rdlength != oldClientOptRdlength {
				t.Fatalf("%s: getMsgKey modified client OPT RDLENGTH", name)
			}
		}
	}
}

func newWireTestResponse(t *testing.T) (*dns.Msg, *dns.OPT) {
	t.Helper()
	resp := new(dns.Msg)
	resp.SetQuestion("www.example.com.", dns.TypeA)
	resp.Response = true
	resp.RecursionDesired = true
	resp.Answer = []dns.RR{
		&dns.CNAME{
			Hdr:    dns.RR_Header{Name: "www.example.com.", Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 300},
			Target: "example.com.",
		},
		&dns.A{
			Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
			A:   net.ParseIP("192.0.2.1").To4(),
		},
		&dns.A{
			Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
			A:   net.ParseIP("192.0.2.2").To4(),
		},
	}
	resp.Ns = []dns.RR{&dns.NS{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 600},
		Ns:  "ns.example.com.",
	}}
	resp.Extra = []dns.RR{&dns.TXT{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 90},
		Txt: []string{"hello"},
	}}
	upstreamOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1232}}
	upstreamOpt.Option = append(upstreamOpt.Option, &dns.EDNS0_SUBNET{
		Code:          dns.EDNS0SUBNET,
		Family:        1,
		SourceNetmask: 24,
		SourceScope:   24,
		Address:       net.ParseIP("192.0.2.0").To4(),
	})
	return resp, upstreamOpt
}

func TestItemWireFastPath(t *testing.T) {
	resp, upstreamOpt := newWireTestResponse(t)
	stored := time.Now().Add(-5*time.Second - 100*time.Millisecond)
	it, err := newItemFromMsg([]byte("wire-key"), resp, upstreamOpt, stored, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	respOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1200}}
	respOpt.Option = append(respOpt.Option, &dns.EDNS0_PADDING{Padding: []byte{1, 2}})
	buf := make([]byte, 0, 1024)
	out, ok := it.AppendWire(buf, 0x1234, 0, respOpt)
	if !ok {
		t.Fatal("AppendWire failed")
	}
	got := new(dns.Msg)
	if err := got.Unpack(out); err != nil {
		t.Fatal(err)
	}
	if got.Id != 0x1234 || !got.Response || !got.RecursionDesired {
		t.Fatalf("unexpected header: id=%d response=%v rd=%v", got.Id, got.Response, got.RecursionDesired)
	}
	if len(got.Answer) != 3 || len(got.Ns) != 1 || len(got.Extra) != 2 {
		t.Fatalf("unexpected section counts: answer=%d ns=%d extra=%d", len(got.Answer), len(got.Ns), len(got.Extra))
	}
	wantTTLs := []uint32{295, 295, 115}
	for i, want := range wantTTLs {
		if ttl := got.Answer[i].Header().Ttl; ttl != want {
			t.Fatalf("answer[%d] TTL = %d, want %d", i, ttl, want)
		}
	}
	if ttl := got.Ns[0].Header().Ttl; ttl != 595 {
		t.Fatalf("ns TTL = %d, want 595", ttl)
	}
	if ttl := got.Extra[0].Header().Ttl; ttl != 85 {
		t.Fatalf("extra TTL = %d, want 85", ttl)
	}
	gotOpt := got.IsEdns0()
	if gotOpt == nil || gotOpt.UDPSize() != 1200 || len(gotOpt.Option) != 1 {
		t.Fatalf("response OPT = %v, want client-facing OPT with padding", gotOpt)
	}
	if len(upstreamOpt.Option) != 1 {
		t.Fatalf("stored upstream OPT was modified: %v", upstreamOpt)
	}

	// Unpack materializes the body without the response OPT and applies TTLs.
	mat := it.Unpack(0xabcd, 0)
	if mat == nil {
		t.Fatal("Unpack failed")
	}
	if mat.Id != 0xabcd || len(mat.Answer) != 3 {
		t.Fatalf("unexpected unpacked message: id=%d answers=%d", mat.Id, len(mat.Answer))
	}
	if got := mat.Answer[0].Header().Ttl; got != 295 {
		t.Fatalf("unpacked TTL = %d, want 295", got)
	}
	if mat.IsEdns0() != nil {
		t.Fatalf("materialized message should not contain OPT: %v", mat.IsEdns0())
	}

	// Fixed TTL (lazy cache hit) overrides every non-OPT record TTL.
	out, ok = it.AppendWire(buf[:0], 7, 5, nil)
	if !ok {
		t.Fatal("AppendWire fixed TTL failed")
	}
	fixed := new(dns.Msg)
	if err := fixed.Unpack(out); err != nil {
		t.Fatal(err)
	}
	if ttl := fixed.Answer[0].Header().Ttl; ttl != 5 {
		t.Fatalf("fixed TTL = %d, want 5", ttl)
	}
	if ttl := fixed.Ns[0].Header().Ttl; ttl != 5 {
		t.Fatalf("fixed NS TTL = %d, want 5", ttl)
	}
	if fixed.IsEdns0() != nil {
		t.Fatalf("fixed output should not contain OPT when respOpt is nil")
	}

	// Insufficient capacity must fail cleanly instead of panicking.
	if _, ok := it.AppendWire(make([]byte, 0, 4), 1, 0, respOpt); ok {
		t.Fatal("AppendWire succeeded with a tiny buffer")
	}
}

func TestItemExtendedRcode(t *testing.T) {
	resp, upstreamOpt := newWireTestResponse(t)
	resp.Rcode = dns.RcodeBadVers
	stored := time.Now()
	it, err := newItemFromMsg([]byte("rcode-key"), resp, upstreamOpt, stored, stored.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if it.upperRcode != 1 {
		t.Fatalf("upperRcode = %d, want 1", it.upperRcode)
	}
	respOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1200}}
	out, ok := it.AppendWire(make([]byte, 0, 1024), 1, 0, respOpt)
	if !ok {
		t.Fatal("AppendWire failed")
	}
	got := new(dns.Msg)
	if err := got.Unpack(out); err != nil {
		t.Fatal(err)
	}
	if got.Rcode != dns.RcodeBadVers {
		t.Fatalf("rcode = %d, want %d", got.Rcode, dns.RcodeBadVers)
	}
	if mat := it.Unpack(1, 0); mat == nil || mat.Rcode != dns.RcodeBadVers {
		t.Fatalf("materialized rcode = %v, want %d", mat, dns.RcodeBadVers)
	}
	// Extended RCODE cannot be represented without an OPT record; the fast
	// path must defer to the regular packing path.
	if _, ok := it.AppendWire(make([]byte, 0, 1024), 1, 0, nil); ok {
		t.Fatal("AppendWire with extended rcode and no OPT should fail")
	}
}

func TestCacheExecHitKeepsPackedResponse(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024})
	defer c.Close()

	seedCtx := newCacheTestContext(false, "", "")
	resp := new(dns.Msg)
	resp.SetReply(seedCtx.Q())
	resp.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	msgKey := mustMsgKey(t, seedCtx)
	if !saveRespToCache([]byte(msgKey), resp, nil, c.backend, 0) {
		t.Fatal("response was not cached")
	}
	before, ok := lookupRaw([]byte(msgKey), c.backend)
	if !ok {
		t.Fatal("seeded item missing")
	}

	qCtx := newCacheTestContext(false, "", "")
	qCtx.Q().Id = 0x7777
	nextCalled := false
	walker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			nextCalled = true
			if !qCtx.HasResponse() {
				t.Error("cached response not visible via HasResponse")
			}
			if qCtx.WireResponse() == nil {
				t.Error("cached response was materialized before next ran")
			}
			return nil
		}),
	}}, nil)
	if err := c.Exec(context.Background(), qCtx, walker); err != nil {
		t.Fatal(err)
	}
	if !nextCalled {
		t.Fatal("next executable was not called")
	}
	if qCtx.WireResponse() == nil {
		t.Fatal("cache hit response was materialized unexpectedly")
	}
	after, ok := lookupRaw([]byte(msgKey), c.backend)
	if !ok || after != before {
		t.Fatal("unchanged cache hit rewrote the cache entry")
	}
	got := qCtx.R()
	if got == nil || got.Id != 0x7777 || len(got.Answer) != 1 {
		t.Fatalf("materialized response = %v", got)
	}
}

func TestCacheExecReplacementIsSaved(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024})
	defer c.Close()

	seedCtx := newCacheTestContext(false, "", "")
	first := new(dns.Msg)
	first.SetReply(seedCtx.Q())
	first.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	msgKey := mustMsgKey(t, seedCtx)
	if !saveRespToCache([]byte(msgKey), first, nil, c.backend, 0) {
		t.Fatal("response was not cached")
	}
	before, _ := lookupRaw([]byte(msgKey), c.backend)

	qCtx := newCacheTestContext(false, "", "")
	replacement := new(dns.Msg)
	replacement.SetReply(qCtx.Q())
	replacement.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
		A:   net.ParseIP("192.0.2.99").To4(),
	}}
	walker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetResponse(replacement)
			return nil
		}),
	}}, nil)
	if err := c.Exec(context.Background(), qCtx, walker); err != nil {
		t.Fatal(err)
	}

	after, ok := lookupRaw([]byte(msgKey), c.backend)
	if !ok || after == before {
		t.Fatal("replacement response was not stored")
	}
	got, lazy := getRespFromCache(msgKey, c.backend, false, 0)
	if lazy || got == nil || len(got.Answer) != 1 {
		t.Fatalf("replacement lookup = %v (lazy=%v)", got, lazy)
	}
	if a := got.Answer[0].(*dns.A).A.String(); a != "192.0.2.99" {
		t.Fatalf("replacement answer = %s, want 192.0.2.99", a)
	}
}

func TestDumpPreservesExtendedRcodeAndOPT(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024})
	defer c.Close()

	resp, upstreamOpt := newWireTestResponse(t)
	resp.Rcode = dns.RcodeBadVers
	now := time.Now()
	it, err := newItemFromMsg([]byte("k"), resp, upstreamOpt, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	storeItem("k", it, now.Add(time.Hour), c.backend)

	buf := new(bytes.Buffer)
	if _, err := c.writeDump(buf); err != nil {
		t.Fatal(err)
	}
	c.backend.Flush()
	if _, err := c.readDump(buf); err != nil {
		t.Fatal(err)
	}

	loaded, ok := lookupRaw([]byte("k"), c.backend)
	if !ok || loaded == nil {
		t.Fatal("dump entry missing after load")
	}
	if got := loaded.Unpack(1, 0); got == nil || got.Rcode != dns.RcodeBadVers {
		t.Fatalf("materialized rcode = %v, want %d", got, dns.RcodeBadVers)
	}
	if opt := loaded.UpstreamOpt(); opt == nil || len(opt.Option) != 1 {
		t.Fatalf("upstream OPT = %v, want restored ECS option", opt)
	}
	respOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1200}}
	out, ok := loaded.AppendWire(make([]byte, 0, 1024), 1, 0, respOpt)
	if !ok {
		t.Fatal("AppendWire after dump load failed")
	}
	m := new(dns.Msg)
	if err := m.Unpack(out); err != nil {
		t.Fatal(err)
	}
	if m.Rcode != dns.RcodeBadVers {
		t.Fatalf("wire rcode = %d, want %d", m.Rcode, dns.RcodeBadVers)
	}
}

func TestItemConcurrentWireAndUnpack(t *testing.T) {
	resp, upstreamOpt := newWireTestResponse(t)
	stored := time.Now().Add(-2 * time.Second)
	it, err := newItemFromMsg([]byte("concurrent-key"), resp, upstreamOpt, stored, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	const iterations = 200
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				respOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1200}}
				buf := make([]byte, 0, 1024)
				out, ok := it.AppendWire(buf, 0x1234, 0, respOpt)
				if !ok {
					errs <- errors.New("AppendWire failed")
					return
				}
				m := new(dns.Msg)
				if err := m.Unpack(out); err != nil {
					errs <- err
					return
				}
				if m.Id != 0x1234 || len(m.Answer) != 3 || m.IsEdns0() == nil {
					errs <- errors.New("unexpected wire response")
					return
				}
				mat := it.Unpack(0x5678, 0)
				if mat == nil || mat.Id != 0x5678 || len(mat.Answer) != 3 || mat.IsEdns0() != nil {
					errs <- errors.New("unexpected materialized response")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if len(upstreamOpt.Option) != 1 {
		t.Fatalf("upstream OPT modified during concurrent hits: %v", upstreamOpt)
	}
}
func TestCacheExecHitLazyUpstreamOPT(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024})
	defer c.Close()

	seedCtx := newCacheTestContext(false, "", "")
	resp, upstreamOpt := newWireTestResponse(t)
	msgKey := mustMsgKey(t, seedCtx)
	if !saveRespToCache([]byte(msgKey), resp, upstreamOpt, c.backend, 0) {
		t.Fatal("response was not cached")
	}
	it, ok := lookupRaw([]byte(msgKey), c.backend)
	if !ok {
		t.Fatal("seeded item missing")
	}
	if it.optPtr.Load() != nil {
		t.Fatal("upstream OPT was decoded before any plugin requested it")
	}

	qCtx := newCacheTestContext(false, "", "")
	var first, after *dns.OPT
	walker := sequence.NewChainWalker([]*sequence.ChainNode{{
		E: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			first = qCtx.UpstreamOpt()
			if !qCtx.HasResponse() {
				t.Error("cached response not attached")
			}
			if qCtx.R() == nil {
				t.Error("materializing cached response failed")
			}
			after = qCtx.UpstreamOpt()
			return nil
		}),
	}}, nil)
	if err := c.Exec(context.Background(), qCtx, walker); err != nil {
		t.Fatal(err)
	}
	if first == nil || len(first.Option) != 1 {
		t.Fatalf("UpstreamOpt = %v, want cached OPT with one option", first)
	}
	if after == nil || len(after.Option) != 1 {
		t.Fatalf("UpstreamOpt after R() = %v, want cached OPT", after)
	}
	if it.optPtr.Load() == nil {
		t.Fatal("upstream OPT was not decoded on demand")
	}
}

func TestLazyUpdateInflightLimit(t *testing.T) {
	c := mustNewCache(t, &Args{
		Size:                 1024,
		LazyCacheTTL:         60,
		LazyUpdateQPS:        ptrFloat(1000),
		LazyUpdateConcurrent: maxConcurrentLazyUpdates,
	})
	c.lazyLimiter = rate.NewLimiter(rate.Inf, maxConcurrentLazyUpdates)
	for i := 0; i < maxConcurrentLazyUpdates; i++ {
		k := strconv.Itoa(i)
		if !c.beginLazyUpdate(k) {
			t.Fatalf("beginLazyUpdate(%q) unexpectedly rejected", k)
		}
	}
	if c.beginLazyUpdate("0") {
		t.Fatal("duplicate lazy update was accepted")
	}
	if c.beginLazyUpdate("overflow") {
		t.Fatal("lazy update beyond concurrency limit was accepted")
	}
	c.endLazyUpdate("17")
	if !c.beginLazyUpdate("overflow") {
		t.Fatal("lazy update slot was not released")
	}
	c.endLazyUpdate("overflow")
	for i := 0; i < maxConcurrentLazyUpdates; i++ {
		if i != 17 {
			c.endLazyUpdate(strconv.Itoa(i))
		}
	}
}

func TestWriteDumpUsesStandardGzipHeader(t *testing.T) {
	c := mustNewCache(t, &Args{Size: 1024})
	defer c.Close()
	resp, upstreamOpt := newWireTestResponse(t)
	now := time.Now()
	it, err := newItemFromMsg([]byte("k"), resp, upstreamOpt, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	storeItem("k", it, now.Add(time.Hour), c.backend)

	var buf bytes.Buffer
	if _, err := c.writeDump(&buf); err != nil {
		t.Fatal(err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("dump is not standard gzip: %v", err)
	}
	defer gr.Close()
	if gr.Name != dumpHeader {
		t.Fatalf("gzip header name = %q, want %q", gr.Name, dumpHeader)
	}
}
