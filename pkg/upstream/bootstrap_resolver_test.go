package upstream

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/tangge233/mosdns-neo/pkg/upstream/bootstrap"
	"go.uber.org/zap"
)

func TestUpstreamBootstrapResolverOpt(t *testing.T) {
	resolver := func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
		return netip.MustParseAddr("192.0.2.53"), 300, nil
	}

	t.Run("conflict with bootstrap", func(t *testing.T) {
		_, err := NewUpstream("tls://example.com", Opt{
			Bootstrap:         "127.0.0.1",
			BootstrapResolver: resolver,
			Logger:            zap.NewNop(),
		})
		if err == nil || !strings.Contains(err.Error(), "bootstrap and bootstrap_resolver cannot both be set") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("tls domain accepts resolver", func(t *testing.T) {
		u, err := NewUpstream("tls://example.com", Opt{
			BootstrapResolver: resolver,
			Logger:            zap.NewNop(),
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = u.Close()
	})

	t.Run("udp domain still requires ip", func(t *testing.T) {
		_, err := NewUpstream("udp://example.com", Opt{
			BootstrapResolver: resolver,
			Logger:            zap.NewNop(),
		})
		if err == nil || !strings.Contains(err.Error(), "addr must be an ip address") {
			t.Fatalf("err = %v", err)
		}
	})

	var _ bootstrap.Resolver = resolver
}
