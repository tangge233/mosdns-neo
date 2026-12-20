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

package query_context

import (
	"net"
	"testing"

	"github.com/miekg/dns"
)

type testPackedResponse struct {
	msg          *dns.Msg
	unpackID     uint16
	unpackFixed  uint32
	unpackCalled int
}

func (p *testPackedResponse) Unpack(id uint16, fixedTTL uint32) *dns.Msg {
	p.unpackCalled++
	p.unpackID = id
	p.unpackFixed = fixedTTL
	m := p.msg.Copy()
	m.Id = id
	return m
}

func (p *testPackedResponse) WireLen() int { return 64 }

func (p *testPackedResponse) AppendWire(dst []byte, id uint16, fixedTTL uint32, respOpt *dns.OPT) ([]byte, bool) {
	return dst, false
}

func TestPackedResponseLifecycle(t *testing.T) {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x1111
	ctx := NewContext(q)

	msg := new(dns.Msg)
	msg.SetReply(q)
	msg.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.ParseIP("192.0.2.1").To4(),
	}}
	packed := &testPackedResponse{msg: msg}
	upstreamOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: 1232}}

	v0 := ctx.ResponseVersion()
	ctx.SetPackedResponse(packed, 5, upstreamOpt)
	if !ctx.HasResponse() || ctx.WireResponse() != packed {
		t.Fatal("packed response not visible")
	}
	if ctx.WireResponseLen() != 64 {
		t.Fatalf("WireResponseLen = %d, want 64", ctx.WireResponseLen())
	}
	if ctx.UpstreamOpt() != upstreamOpt {
		t.Fatal("UpstreamOpt was not preserved")
	}
	if ctx.ResponseVersion() <= v0 {
		t.Fatal("ResponseVersion did not increase")
	}

	// CopyTo shares the immutable packed response and version.
	copied := ctx.Copy()
	if copied.WireResponse() != packed || !copied.HasResponse() || copied.ResponseVersion() != ctx.ResponseVersion() {
		t.Fatal("CopyTo did not preserve packed response state")
	}
	if copied.UpstreamOpt() != upstreamOpt {
		t.Fatal("CopyTo did not preserve UpstreamOpt")
	}

	v1 := ctx.ResponseVersion()
	got := ctx.R()
	if got == nil || len(got.Answer) != 1 || got.Id != 0x1111 {
		t.Fatalf("R() = %v", got)
	}
	if packed.unpackCalled != 1 || packed.unpackID != 0x1111 || packed.unpackFixed != 5 {
		t.Fatalf("Unpack args = (%d, %d), calls = %d", packed.unpackID, packed.unpackFixed, packed.unpackCalled)
	}
	if ctx.WireResponse() != nil {
		t.Fatal("wire response still visible after materialization")
	}
	if ctx.ResponseVersion() != v1 {
		t.Fatal("materialization changed ResponseVersion")
	}
	if ctx.R() != got || packed.unpackCalled != 1 {
		t.Fatal("R() did not cache the materialized message")
	}

	// SetResponse replaces the packed response and bumps the version.
	ctx.SetPackedResponse(packed, 0, upstreamOpt)
	v2 := ctx.ResponseVersion()
	replacement := new(dns.Msg)
	replacement.SetReply(q)
	ctx.SetResponse(replacement)
	if ctx.WireResponse() != nil || !ctx.HasResponse() {
		t.Fatal("SetResponse did not replace packed response")
	}
	if ctx.ResponseVersion() <= v2 {
		t.Fatal("SetResponse did not increase ResponseVersion")
	}
	if ctx.UpstreamOpt() != nil {
		t.Fatal("SetResponse should clear UpstreamOpt for a response without OPT")
	}
}
