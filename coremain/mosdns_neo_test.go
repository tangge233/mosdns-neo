package coremain

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWrapAPIAccess(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	private := wrapAPIAccess(next, false)
	public := wrapAPIAccess(next, true)

	tests := []struct {
		name       string
		handler    http.Handler
		remoteAddr string
		wantStatus int
	}{
		{"loopback v4", private, "127.0.0.1:1234", http.StatusOK},
		{"loopback v6", private, "[::1]:1234", http.StatusOK},
		{"rfc1918 10", private, "10.1.2.3:1234", http.StatusOK},
		{"rfc1918 172.16", private, "172.17.0.1:1234", http.StatusOK},
		{"rfc1918 192.168", private, "192.168.1.10:1234", http.StatusOK},
		{"rfc4193 ula", private, "[fd00::1]:1234", http.StatusOK},
		{"link local", private, "169.254.1.2:1234", http.StatusOK},
		{"ipv4 mapped private", private, "[::ffff:10.0.0.1]:1234", http.StatusOK},
		{"public v4", private, "8.8.8.8:1234", http.StatusForbidden},
		{"public v6", private, "[2001:4860:4860::8888]:1234", http.StatusForbidden},
		{"invalid remote", private, "unix", http.StatusForbidden},
		{"allow public", public, "8.8.8.8:1234", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			req.RemoteAddr = tt.remoteAddr
			rec := httptest.NewRecorder()
			tt.handler.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}
