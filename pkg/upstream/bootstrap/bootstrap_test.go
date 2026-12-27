package bootstrap

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"go.uber.org/zap"
)

func TestValidateResp(t *testing.T) {
	bs := &Bootstrap{fqdn: "bootstrap.example.", port: 853}
	q := new(dns.Msg)
	q.SetQuestion("bootstrap.example.", dns.TypeA)
	q.Id = 0x1234

	makeResp := func() *dns.Msg {
		r := new(dns.Msg)
		r.SetReply(q)
		r.Answer = []dns.RR{&dns.A{
			Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 2147483647},
			A:   net.ParseIP("192.0.2.1").To4(),
		}}
		return r
	}

	t.Run("valid and TTL capped", func(t *testing.T) {
		addr, ttl, err := bs.validateResp(q, dns.TypeA, makeResp())
		if err != nil {
			t.Fatal(err)
		}
		if addr.String() != "192.0.2.1" || ttl != maxBootstrapTTL {
			t.Fatalf("got addr=%s ttl=%d", addr, ttl)
		}
	})

	for name, mutate := range map[string]func(*dns.Msg){
		"wrong id":     func(r *dns.Msg) { r.Id++ },
		"qr not set":   func(r *dns.Msg) { r.Response = false },
		"wrong opcode": func(r *dns.Msg) { r.Opcode = dns.OpcodeNotify },
		"no question":  func(r *dns.Msg) { r.Question = nil },
		"wrong qname":  func(r *dns.Msg) { r.Question[0].Name = "other.example." },
		"wrong qtype":  func(r *dns.Msg) { r.Question[0].Qtype = dns.TypeAAAA },
		"wrong qclass": func(r *dns.Msg) { r.Question[0].Qclass = dns.ClassCHAOS },
	} {
		t.Run(name, func(t *testing.T) {
			r := makeResp()
			mutate(r)
			if _, _, err := bs.validateResp(q, dns.TypeA, r); !errorsIs(err, errInvalidResp) {
				t.Fatalf("got err %v, want invalid response", err)
			}
		})
	}

	t.Run("unrelated answer name rejected", func(t *testing.T) {
		r := makeResp()
		r.Answer[0].Header().Name = "attacker.example."
		if _, _, err := bs.validateResp(q, dns.TypeA, r); !errorsIs(err, errNoAddrInResp) {
			t.Fatalf("got err %v, want no addr error", err)
		}
	})

	t.Run("cname chain accepted", func(t *testing.T) {
		r := makeResp()
		r.Answer = []dns.RR{
			&dns.CNAME{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60}, Target: "target.example."},
			&dns.A{Hdr: dns.RR_Header{Name: "target.example.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("192.0.2.2").To4()},
		}
		addr, _, err := bs.validateResp(q, dns.TypeA, r)
		if err != nil || addr.String() != "192.0.2.2" {
			t.Fatalf("got addr=%s err=%v", addr, err)
		}
	})
}

func TestResolveIgnoresForgedResponses(t *testing.T) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	serverAddr := pc.LocalAddr().(*net.UDPAddr).AddrPort()

	bs, err := New("bootstrap.example", 853, serverAddr, 4, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		buf := make([]byte, 2048)
		n, raddr, err := pc.ReadFromUDP(buf)
		if err != nil {
			return
		}
		q := new(dns.Msg)
		if q.Unpack(buf[:n]) != nil {
			return
		}
		send := func(m *dns.Msg) {
			if b, err := m.Pack(); err == nil {
				_, _ = pc.WriteToUDP(b, raddr)
			}
		}
		makeForged := func() *dns.Msg {
			r := new(dns.Msg)
			r.SetReply(q)
			r.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 86400},
				A:   net.ParseIP("203.0.113.9").To4(),
			}}
			return r
		}
		// Forged transaction ID.
		r := makeForged()
		r.Id++
		send(r)
		// QR bit cleared.
		r = makeForged()
		r.Response = false
		send(r)
		// Mismatched question.
		r = makeForged()
		r.Question[0].Name = "other.example."
		send(r)
		// Finally a valid response.
		valid := makeForged()
		valid.Answer[0] = &dns.A{
			Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 2147483647},
			A:   net.ParseIP("192.0.2.53").To4(),
		}
		send(valid)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addr, ttl, err := bs.resolve(ctx, dns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if addr.String() != "192.0.2.53" {
		t.Fatalf("accepted forged bootstrap address %s", addr)
	}
	if ttl != maxBootstrapTTL {
		t.Fatalf("ttl = %d, want %d", ttl, maxBootstrapTTL)
	}
}

func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestGetAddrPortStrRefreshesExpiredAddress(t *testing.T) {
	var calls atomic.Int32
	resolver := func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
		calls.Add(1)
		return netip.MustParseAddr("192.0.2.2"), 300, nil
	}
	bs, err := NewWithResolver("bootstrap.example", 853, 4, resolver, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	bs.m.Lock()
	bs.addrStr = "192.0.2.1:853"
	bs.addrExpire = time.Now().Add(-time.Second)
	bs.nextUpdate = time.Now().Add(-time.Second)
	bs.m.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := bs.GetAddrPortStr(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != "192.0.2.2:853" {
		t.Fatalf("addr = %q, want refreshed address", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("resolver calls = %d, want 1", n)
	}
}

func TestGetAddrPortStrReturnsExpiredWhenRefreshFails(t *testing.T) {
	resolveErr := errors.New("resolve failed")
	var calls atomic.Int32
	resolver := func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
		calls.Add(1)
		return netip.Addr{}, 0, resolveErr
	}
	bs, err := NewWithResolver("bootstrap.example", 853, 4, resolver, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	bs.m.Lock()
	bs.addrStr = "192.0.2.1:853"
	bs.addrExpire = time.Now().Add(-time.Second)
	bs.nextUpdate = time.Now().Add(-time.Second)
	bs.m.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := bs.GetAddrPortStr(ctx); !errors.Is(err, errAddrExpired) {
		t.Fatalf("err = %v, want bootstrap address expired", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("resolver calls = %d, want 1", n)
	}
}

func TestGetAddrPortStrInitialFailureReturnsError(t *testing.T) {
	resolveErr := errors.New("resolve failed")
	var calls atomic.Int32
	resolver := func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
		if calls.Add(1) == 1 {
			return netip.Addr{}, 0, resolveErr
		}
		return netip.MustParseAddr("192.0.2.3"), 300, nil
	}
	bs, err := NewWithResolver("bootstrap.example", 853, 4, resolver, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := bs.GetAddrPortStr(ctx); !errors.Is(err, resolveErr) {
		t.Fatalf("err = %v, want resolver error", err)
	}

	bs.m.Lock()
	bs.nextUpdate = time.Now().Add(-time.Second)
	bs.m.Unlock()
	got, err := bs.GetAddrPortStr(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != "192.0.2.3:853" {
		t.Fatalf("addr = %q, want refreshed address", got)
	}
}
