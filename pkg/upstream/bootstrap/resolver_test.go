package bootstrap

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/miekg/dns"
	"go.uber.org/zap"
)

func TestBootstrapWithResolver(t *testing.T) {
	t.Run("resolves address and port", func(t *testing.T) {
		bs, err := NewWithResolver("bootstrap.example", 853, 4, func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
			if fqdn != "bootstrap.example." {
				t.Fatalf("fqdn = %q", fqdn)
			}
			if qt != dns.TypeA {
				t.Fatalf("qt = %d", qt)
			}
			return netip.MustParseAddr("192.0.2.53"), 300, nil
		}, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		got, err := bs.GetAddrPortStr(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != "192.0.2.53:853" {
			t.Fatalf("addr = %q, want 192.0.2.53:853", got)
		}
	})

	t.Run("ipv6 for ipv4 version rejected", func(t *testing.T) {
		bs, err := NewWithResolver("bootstrap.example", 853, 4, func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
			return netip.MustParseAddr("2001:db8::53"), 300, nil
		}, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, _, err := bs.updateAddr(ctx); !errorsIs(err, errInvalidResp) {
			t.Fatalf("err = %v, want invalid bootstrap response", err)
		}
	})

	t.Run("resolver error propagates", func(t *testing.T) {
		wantErr := errTestResolver
		bs, err := NewWithResolver("bootstrap.example", 853, 4, func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
			return netip.Addr{}, 0, wantErr
		}, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := bs.GetAddrPortStr(ctx); err == nil {
			t.Fatal("expected GetAddrPortStr error")
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
		defer cancel2()
		if _, _, err := bs.updateAddr(ctx2); !errorsIs(err, wantErr) {
			t.Fatalf("updateAddr err = %v, want %v", err, wantErr)
		}
	})

	t.Run("invalid arguments", func(t *testing.T) {
		resolver := func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
			return netip.MustParseAddr("192.0.2.53"), 300, nil
		}
		if _, err := NewWithResolver("bootstrap.example", 853, 4, nil, zap.NewNop()); err == nil {
			t.Fatal("expected error for nil resolver")
		}
		if _, err := NewWithResolver("bootstrap.example", 853, 7, resolver, zap.NewNop()); err == nil {
			t.Fatal("expected error for invalid bootstrap version")
		}
	})
}

var errTestResolver = &testResolverError{}

type testResolverError struct{}

func (*testResolverError) Error() string { return "test resolver failure" }
