package client_ecs

import (
	"context"
	"net"
	"testing"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/ecs_handler"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
)

func testBQ() sequence.BQ {
	return sequence.NewBQ(coremain.NewTestMosdnsNeoWithPlugins(nil), zap.NewNop())
}

func newClientTestCtx(clientECS, qECS *dns.EDNS0_SUBNET) *query_context.Context {
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	q.SetEdns0(1232, false)
	if clientECS != nil {
		q.IsEdns0().Option = append(q.IsEdns0().Option, clientECS)
	}
	qCtx := query_context.NewContext(q)
	if qECS != nil {
		qCtx.QOpt().Option = append(qCtx.QOpt().Option, qECS)
	}
	return qCtx
}

func TestMatchClientECS(t *testing.T) {
	ipv4 := &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
		Address: net.ParseIP("192.0.2.0").To16(),
	}
	ipv4Other := &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
		Address: net.ParseIP("198.51.100.0").To16(),
	}
	ipv6 := &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 2, SourceNetmask: 48,
		Address: net.ParseIP("2001:db8::").To16(),
	}

	v4Matcher, err := QuickSetup(testBQ(), "192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	v4OtherMatcher, err := QuickSetup(testBQ(), "198.51.100.0/24")
	if err != nil {
		t.Fatal(err)
	}
	v6Matcher, err := QuickSetup(testBQ(), "2001:db8::/32")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		clientECS *dns.EDNS0_SUBNET
		qECS      *dns.EDNS0_SUBNET
		matcher   sequence.Matcher
		want      bool
	}{
		{"ipv4 mapped matches", ipv4, nil, v4Matcher, true},
		{"ipv4 mapped does not match other", ipv4, nil, v4OtherMatcher, false},
		{"ipv6 matches", ipv6, nil, v6Matcher, true},
		{"no client opt", nil, nil, v4Matcher, false},
		{"zero source netmask", &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 0,
			Address: net.ParseIP("192.0.2.0").To16(),
		}, nil, v4Matcher, false},
		{"invalid family", &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 3, SourceNetmask: 24,
			Address: net.ParseIP("192.0.2.0").To16(),
		}, nil, v4Matcher, false},
		{"invalid address length", &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
			Address: net.IP{192, 0, 2},
		}, nil, v4Matcher, false},
		{"family v4 with v6 address", &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
			Address: net.ParseIP("2001:db8::").To16(),
		}, nil, v4Matcher, false},
		{"only QOpt ecs ignored", nil, ipv4, v4Matcher, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.matcher.Match(context.Background(), newClientTestCtx(tt.clientECS, tt.qECS))
			if err != nil {
				t.Fatalf("Match() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Match() = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("multiple ecs options any match", func(t *testing.T) {
		q := new(dns.Msg)
		q.SetQuestion("example.org.", dns.TypeA)
		q.SetEdns0(1232, false)
		q.IsEdns0().Option = append(q.IsEdns0().Option, ipv4Other, ipv4)
		qCtx := query_context.NewContext(q)
		got, err := v4Matcher.Match(context.Background(), qCtx)
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Fatal("Match() = false, want true")
		}
	})
}

func TestClientECSMasksAddressToSourceNetmask(t *testing.T) {
	ctx := newClientTestCtx(&dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 16,
		Address: net.ParseIP("192.0.2.123").To16(),
	}, nil)

	specific, err := QuickSetup(testBQ(), "192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := specific.Match(context.Background(), ctx); err != nil || got {
		t.Fatalf("/24 matcher = %v, %v; want false, nil", got, err)
	}
	prefix, err := QuickSetup(testBQ(), "192.0.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := prefix.Match(context.Background(), ctx); err != nil || !got {
		t.Fatalf("/16 matcher = %v, %v; want true, nil", got, err)
	}
}

func TestClientECSRoutingReplacesECS(t *testing.T) {
	telecom, err := ecs_handler.NewHandler(ecs_handler.Args{Preset: "203.0.113.10", Override: true})
	if err != nil {
		t.Fatal(err)
	}
	mobile, err := ecs_handler.NewHandler(ecs_handler.Args{Preset: "203.0.113.20", Override: true})
	if err != nil {
		t.Fatal(err)
	}
	plugins := map[string]any{
		"ecs_telecom": telecom,
		"ecs_mobile":  mobile,
	}
	m := coremain.NewTestMosdnsNeoWithPlugins(plugins)
	seq, err := sequence.NewSequence(sequence.NewBQ(m, zap.NewNop()), []sequence.RuleArgs{
		{Matches: []string{"client_ecs 10.1.1.0/24"}, Exec: []string{"$ecs_telecom"}},
		{Matches: []string{"client_ecs 10.1.1.0/24"}, Exec: []string{"return"}},
		{Matches: []string{"client_ecs 10.2.0.0/24"}, Exec: []string{"$ecs_mobile"}},
		{Matches: []string{"client_ecs 10.2.0.0/24"}, Exec: []string{"return"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer seq.Close()

	tests := []struct {
		name     string
		clientIP string
		wantIP   string
	}{
		{"telecom branch", "10.1.1.0", "203.0.113.10"},
		{"mobile branch", "10.2.0.0", "203.0.113.20"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			qCtx := newClientTestCtx(&dns.EDNS0_SUBNET{
				Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
				Address: net.ParseIP(tt.clientIP).To16(),
			}, nil)
			if err := seq.Exec(context.Background(), qCtx); err != nil {
				t.Fatal(err)
			}
			var got []*dns.EDNS0_SUBNET
			for _, o := range qCtx.QOpt().Option {
				if ecs, ok := o.(*dns.EDNS0_SUBNET); ok {
					got = append(got, ecs)
				}
			}
			if len(got) != 1 {
				t.Fatalf("QOpt ECS count = %d, want 1", len(got))
			}
			ecs := got[0]
			if !ecs.Address.Equal(net.ParseIP(tt.wantIP).To4()) {
				t.Fatalf("QOpt ECS address = %v, want %s", ecs.Address, tt.wantIP)
			}
			if ecs.SourceNetmask != 24 {
				t.Fatalf("SourceNetmask = %d, want 24", ecs.SourceNetmask)
			}
			if ecs.SourceScope != 0 {
				t.Fatalf("SourceScope = %d, want 0", ecs.SourceScope)
			}
		})
	}
}
