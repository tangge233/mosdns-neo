package ecs_handler

import (
	"context"
	"net"
	"net/netip"
	"testing"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
)

func testECS(addr string) *dns.EDNS0_SUBNET {
	return &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
		Address: net.ParseIP(addr).To4(),
	}
}

func newTestCtx(qclass uint16, clientECS, qECS *dns.EDNS0_SUBNET, extra ...dns.EDNS0) *query_context.Context {
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	q.Question[0].Qclass = qclass
	q.SetEdns0(1232, false)
	if clientECS != nil {
		q.IsEdns0().Option = append(q.IsEdns0().Option, clientECS)
	}
	qCtx := query_context.NewContext(q)
	for _, o := range append([]dns.EDNS0{qECS}, extra...) {
		if o != nil {
			qCtx.QOpt().Option = append(qCtx.QOpt().Option, o)
		}
	}
	return qCtx
}

func qOptECS(qCtx *query_context.Context) []*dns.EDNS0_SUBNET {
	var got []*dns.EDNS0_SUBNET
	for _, o := range qCtx.QOpt().Option {
		if ecs, ok := o.(*dns.EDNS0_SUBNET); ok {
			got = append(got, ecs)
		}
	}
	return got
}

func TestECSHandlerOverride(t *testing.T) {
	original := testECS("10.9.9.0")

	t.Run("override false preserves existing", func(t *testing.T) {
		h, err := NewHandler(Args{Preset: "203.0.113.10"})
		if err != nil {
			t.Fatal(err)
		}
		qCtx := newTestCtx(dns.ClassINET, nil, original)
		if forwarded := h.addECS(qCtx); forwarded {
			t.Fatal("addECS() forwarded = true, want false")
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || !got[0].Address.Equal(original.Address) {
			t.Fatalf("QOpt ECS = %v, want original unchanged", got)
		}
	})

	t.Run("override true replaces with preset", func(t *testing.T) {
		h, err := NewHandler(Args{Preset: "203.0.113.10", Override: true})
		if err != nil {
			t.Fatal(err)
		}
		keep := &dns.EDNS0_LOCAL{Code: 65001, Data: []byte{1}}
		qCtx := newTestCtx(dns.ClassINET, nil, original)
		qCtx.QOpt().Option = append([]dns.EDNS0{keep}, qCtx.QOpt().Option...)
		qCtx.QOpt().Option = append(qCtx.QOpt().Option, testECS("10.8.8.0"))
		if forwarded := h.addECS(qCtx); forwarded {
			t.Fatal("addECS() forwarded = true, want false")
		}
		got := qOptECS(qCtx)
		if len(got) != 1 {
			t.Fatalf("QOpt ECS count = %d, want 1", len(got))
		}
		if !got[0].Address.Equal(net.ParseIP("203.0.113.10").To4()) {
			t.Fatalf("QOpt ECS address = %v, want 203.0.113.10", got[0].Address)
		}
		if got[0].SourceNetmask != 24 || got[0].SourceScope != 0 {
			t.Fatalf("ECS netmask/scope = %d/%d, want 24/0", got[0].SourceNetmask, got[0].SourceScope)
		}
		if len(qCtx.QOpt().Option) != 2 || qCtx.QOpt().Option[0] != keep {
			t.Fatalf("QOpt options = %v, want non-ECS option preserved first", qCtx.QOpt().Option)
		}
	})

	t.Run("override true replaces with client addr via send", func(t *testing.T) {
		h, err := NewHandler(Args{Send: true, Override: true})
		if err != nil {
			t.Fatal(err)
		}
		qCtx := newTestCtx(dns.ClassINET, nil, original)
		qCtx.ServerMeta.ClientAddr = netip.MustParseAddr("198.51.100.7")
		if forwarded := h.addECS(qCtx); forwarded {
			t.Fatal("addECS() forwarded = true, want false")
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || !got[0].Address.Equal(net.ParseIP("198.51.100.7").To4()) {
			t.Fatalf("QOpt ECS = %v, want client address 198.51.100.7", got)
		}
	})

	t.Run("override true forwards client ecs", func(t *testing.T) {
		h, err := NewHandler(Args{Forward: true, Override: true})
		if err != nil {
			t.Fatal(err)
		}
		client := testECS("10.1.1.0")
		qCtx := newTestCtx(dns.ClassINET, client, original)
		if forwarded := h.addECS(qCtx); !forwarded {
			t.Fatal("addECS() forwarded = false, want true")
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || got[0] != client {
			t.Fatalf("QOpt ECS = %v, want client ECS", got)
		}
	})

	t.Run("override true keeps existing when no candidate", func(t *testing.T) {
		h, err := NewHandler(Args{Forward: true, Override: true})
		if err != nil {
			t.Fatal(err)
		}
		qCtx := newTestCtx(dns.ClassINET, nil, original)
		if forwarded := h.addECS(qCtx); forwarded {
			t.Fatal("addECS() forwarded = true, want false")
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || !got[0].Address.Equal(original.Address) {
			t.Fatalf("QOpt ECS = %v, want original unchanged", got)
		}
	})

	t.Run("non IN class is not modified", func(t *testing.T) {
		h, err := NewHandler(Args{Preset: "203.0.113.10", Override: true})
		if err != nil {
			t.Fatal(err)
		}
		qCtx := newTestCtx(dns.ClassCHAOS, nil, original)
		if forwarded := h.addECS(qCtx); forwarded {
			t.Fatal("addECS() forwarded = true, want false")
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || !got[0].Address.Equal(original.Address) {
			t.Fatalf("QOpt ECS = %v, want original unchanged", got)
		}
	})

	t.Run("exec preset override does not copy upstream ecs to resp", func(t *testing.T) {
		h, err := NewHandler(Args{Preset: "203.0.113.10", Override: true})
		if err != nil {
			t.Fatal(err)
		}
		qCtx := newTestCtx(dns.ClassINET, testECS("10.1.1.0"), original)
		resp := new(dns.Msg)
		resp.SetReply(qCtx.Q())
		upstreamOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT}}
		ack := testECS("203.0.113.10")
		ack.SourceScope = 24
		upstreamOpt.Option = append(upstreamOpt.Option, ack)
		resp.Extra = append(resp.Extra, upstreamOpt)
		qCtx.SetResponse(resp)

		walker := sequence.NewChainWalker(nil, nil)
		if err := h.Exec(context.Background(), qCtx, walker); err != nil {
			t.Fatal(err)
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || !got[0].Address.Equal(net.ParseIP("203.0.113.10").To4()) {
			t.Fatalf("QOpt ECS = %v, want preset 203.0.113.10", got)
		}
		for _, o := range qCtx.RespOpt().Option {
			if o.Option() == dns.EDNS0SUBNET {
				t.Fatalf("RespOpt contains ECS %v, want none", o)
			}
		}
	})

	t.Run("exec forward still copies upstream ecs to resp", func(t *testing.T) {
		h, err := NewHandler(Args{Forward: true, Override: true})
		if err != nil {
			t.Fatal(err)
		}
		client := testECS("10.1.1.0")
		qCtx := newTestCtx(dns.ClassINET, client, original)
		resp := new(dns.Msg)
		resp.SetReply(qCtx.Q())
		upstreamOpt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT}}
		ack := testECS("10.1.1.0")
		ack.SourceScope = 24
		upstreamOpt.Option = append(upstreamOpt.Option, ack)
		resp.Extra = append(resp.Extra, upstreamOpt)
		qCtx.SetResponse(resp)

		walker := sequence.NewChainWalker(nil, nil)
		if err := h.Exec(context.Background(), qCtx, walker); err != nil {
			t.Fatal(err)
		}
		got := qOptECS(qCtx)
		if len(got) != 1 || got[0] != client {
			t.Fatalf("QOpt ECS = %v, want client ECS", got)
		}
		var respECS []*dns.EDNS0_SUBNET
		for _, o := range qCtx.RespOpt().Option {
			if ecs, ok := o.(*dns.EDNS0_SUBNET); ok {
				respECS = append(respECS, ecs)
			}
		}
		if len(respECS) != 1 || !respECS[0].Address.Equal(client.Address) {
			t.Fatalf("RespOpt ECS = %v, want forwarded upstream ECS", respECS)
		}
	})
}
