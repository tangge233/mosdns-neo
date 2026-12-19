package server

import "testing"

func TestNormalizeServerName(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "",
		"Example.COM":           "example.com",
		"EQ.DNS.EXAMPLE":        "eq.dns.example",
		"already-lower.example": "already-lower.example",
	} {
		if got := normalizeServerName(in); got != want {
			t.Fatalf("normalizeServerName(%q) = %q, want %q", in, got, want)
		}
	}
}
