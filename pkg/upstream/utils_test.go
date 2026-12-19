package upstream

import (
	"testing"

	"net/netip"
)

func TestTryTrimIpv6Brackets(t *testing.T) {
	for in, want := range map[string]string{
		"[::1]":          "::1",
		"[2620:fe::fe]":  "2620:fe::fe",
		"[fe80::1%eth0]": "fe80::1%eth0",
		"2620:fe::fe":    "2620:fe::fe",
		"[::1]:53":       "[::1]:53",
		"example.com":    "example.com",
		"":               "",
		"[":              "[",
	} {
		if got := tryTrimIpv6Brackets(in); got != want {
			t.Fatalf("tryTrimIpv6Brackets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTrySplitHostPortOptionalIPv6(t *testing.T) {
	for _, tc := range []struct {
		in       string
		wantHost string
		wantPort uint16
	}{
		{"example.com", "example.com", 0},
		{"example.com:5353", "example.com", 5353},
		{"1.1.1.1", "1.1.1.1", 0},
		{"1.1.1.1:53", "1.1.1.1", 53},
		{"[::1]", "::1", 0},
		{"[::1]:5353", "::1", 5353},
		{"2620:fe::fe", "2620:fe::fe", 0},
		{"fe80::1%eth0", "fe80::1%eth0", 0},
	} {
		host, port, err := trySplitHostPort(tc.in)
		if err != nil {
			t.Fatalf("trySplitHostPort(%q): %v", tc.in, err)
		}
		if host != tc.wantHost || port != tc.wantPort {
			t.Fatalf("trySplitHostPort(%q) = %q,%d, want %q,%d", tc.in, host, port, tc.wantHost, tc.wantPort)
		}
	}
	if _, _, err := trySplitHostPort("example.com:notaport"); err == nil {
		t.Fatal("expected invalid port error")
	}
}

func TestParseDialAddrIPv6(t *testing.T) {
	for _, tc := range []struct {
		urlHost, dialAddr string
		defaultPort       uint16
		wantHost          string
		wantPort          uint16
	}{
		{"[::1]", "", 853, "::1", 853},
		{"[::1]:5353", "", 853, "::1", 5353},
		{"[2620:fe::fe]", "", 53, "2620:fe::fe", 53},
		{"example.com", "2620:fe::fe", 853, "2620:fe::fe", 853},
		{"example.com", "[2620:fe::fe]:5353", 853, "2620:fe::fe", 5353},
	} {
		host, port, err := parseDialAddr(tc.urlHost, tc.dialAddr, tc.defaultPort)
		if err != nil {
			t.Fatalf("parseDialAddr(%q,%q): %v", tc.urlHost, tc.dialAddr, err)
		}
		if host != tc.wantHost || port != tc.wantPort {
			t.Fatalf("parseDialAddr(%q,%q) = %q,%d, want %q,%d", tc.urlHost, tc.dialAddr, host, port, tc.wantHost, tc.wantPort)
		}
	}
}

func TestParseBootstrapApIPv6(t *testing.T) {
	got, err := parseBootstrapAp("[::1]:5353")
	if err != nil {
		t.Fatal(err)
	}
	if got != netip.MustParseAddrPort("[::1]:5353") {
		t.Fatalf("got %v", got)
	}
	got, err = parseBootstrapAp("2620:fe::fe")
	if err != nil {
		t.Fatal(err)
	}
	if got != netip.MustParseAddrPort("[2620:fe::fe]:53") {
		t.Fatalf("got %v", got)
	}
}
