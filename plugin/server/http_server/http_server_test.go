package http_server

import "testing"

func TestNewServerTLSConfig(t *testing.T) {
	if cfg, err := newServerTLSConfig("", ""); err != nil || cfg != nil {
		t.Fatalf("empty config = %v, %v; want nil, nil", cfg, err)
	}
	for _, tc := range []struct {
		name string
		cert string
		key  string
	}{
		{"missing key", "cert.pem", ""},
		{"missing cert", "", "key.pem"},
		{"unreadable files", "missing-cert.pem", "missing-key.pem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := newServerTLSConfig(tc.cert, tc.key); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
