package env

import (
	"context"
	"testing"

	"github.com/IrineSistiana/mosdns/v5/pkg/query_context"
	"github.com/miekg/dns"
)

func TestQuickSetupEnvKeyValue(t *testing.T) {
	t.Setenv("MOSDNS_ENV_TEST_KEY", "expected")
	ctx := query_context.NewContext(new(dns.Msg))
	for expr, want := range map[string]bool{
		"MOSDNS_ENV_TEST_KEY":          true,
		"MOSDNS_ENV_TEST_KEY expected": true,
		"MOSDNS_ENV_TEST_KEY wrong":    false,
	} {
		m, err := QuickSetup(nil, expr)
		if err != nil {
			t.Fatalf("QuickSetup(%q): %v", expr, err)
		}
		got, err := m.Match(context.Background(), ctx)
		if err != nil {
			t.Fatalf("Match(%q): %v", expr, err)
		}
		if got != want {
			t.Fatalf("Match(%q) = %v, want %v", expr, got, want)
		}
	}
	if _, err := QuickSetup(nil, "MOSDNS_ENV_TEST_KEY expected extra"); err == nil {
		t.Fatal("expected error for too many args")
	}
}
