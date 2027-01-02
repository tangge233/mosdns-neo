package dynamic_domain_set

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseSourceURL(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:8080/rules.txt",
		"https://example.com/filter.txt?token=abc",
		"https://user:pass@example.com/list",
	}
	for _, raw := range valid {
		if _, err := parseSourceURL(raw); err != nil {
			t.Fatalf("parseSourceURL(%q) error: %v", raw, err)
		}
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"blank", "   "},
		{"relative", "/rules.txt"},
		{"no scheme", "example.com/rules.txt"},
		{"ftp scheme", "ftp://example.com/rules.txt"},
		{"empty host", "http:///rules.txt"},
		{"invalid with secret", "http://example.com/bad path?token=secret"},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseSourceURL(tt.raw)
			if err == nil {
				t.Fatalf("parseSourceURL(%q) succeeded, want error", tt.raw)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("parseSourceURL error leaks secret: %v", err)
			}
		})
	}
}

func TestCheckRedirect(t *testing.T) {
	newReq := func(raw string) *http.Request {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	viaHTTPS := []*http.Request{newReq("https://example.com/a")}
	viaHTTP := []*http.Request{newReq("http://example.com/a")}

	tests := []struct {
		name    string
		req     *http.Request
		via     []*http.Request
		wantErr string
	}{
		{"https to https", newReq("https://example.com/b"), viaHTTPS, ""},
		{"http to https", newReq("https://example.com/b"), viaHTTP, ""},
		{"http to http", newReq("http://example.com/b"), viaHTTP, ""},
		{"https downgrade rejected", newReq("http://example.com/b"), viaHTTPS, "https to http"},
		{"unsupported scheme", newReq("ftp://example.com/b"), viaHTTP, "unsupported scheme"},
		{"nil url", &http.Request{}, viaHTTP, "redirect without URL"},
		{"too many redirects", newReq("https://example.com/b"), make([]*http.Request, maxRedirects), "redirects"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkRedirect(tt.req, tt.via)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkRedirect() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("checkRedirect() error = %v, want contains %q", err, tt.wantErr)
			}
		})
	}
}

func newFetchJob(t *testing.T, raw string, hasText bool) sourceJob {
	t.Helper()
	u, err := parseSourceURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	return sourceJob{index: 0, url: u, hasText: hasText}
}

func TestFetchSourceLimitsAndStatus(t *testing.T) {
	t.Run("unexpected status without URL leak", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		job := newFetchJob(t, srv.URL+"/private-path?token=private-token", false)
		_, err := fetchSource(context.Background(), newHTTPClient(), job, time.Second, 1024)
		if err == nil || !strings.Contains(err.Error(), "unexpected HTTP status 500") {
			t.Fatalf("fetchSource() error = %v", err)
		}
		for _, secret := range []string{"private-path", "private-token"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks %q: %v", secret, err)
			}
		}
	})

	t.Run("streaming body limit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write([]byte(strings.Repeat("a", 100)))
		}))
		defer srv.Close()
		job := newFetchJob(t, srv.URL, false)
		_, err := fetchSource(context.Background(), newHTTPClient(), job, time.Second, 32)
		if err == nil || !strings.Contains(err.Error(), "exceeds 32 bytes") {
			t.Fatalf("fetchSource() error = %v, want body limit error", err)
		}
	})

	t.Run("declared content length limit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		job := newFetchJob(t, srv.URL, false)
		_, err := fetchSource(context.Background(), newHTTPClient(), job, time.Second, 32)
		if err == nil || !strings.Contains(err.Error(), "exceeds 32 bytes") {
			t.Fatalf("fetchSource() error = %v, want declared length error", err)
		}
	})

	t.Run("timeout covers body read", func(t *testing.T) {
		handlerDone := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		}))
		defer srv.Close()
		job := newFetchJob(t, srv.URL, false)
		_, err := fetchSource(context.Background(), newHTTPClient(), job, 30*time.Millisecond, 1024)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("fetchSource() error = %v, want DeadlineExceeded", err)
		}
		select {
		case <-handlerDone:
		case <-time.After(time.Second):
			t.Fatal("server handler did not observe request cancellation")
		}
	})
}

func TestFetchSourceConditionalRequests(t *testing.T) {
	const (
		etag         = "\"v1\""
		lastModified = "Wed, 01 Jan 2025 00:00:00 GMT"
	)
	var mu sync.Mutex
	conditionalSeen := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		conditionalSeen = r.Header.Get("If-None-Match") == etag &&
			r.Header.Get("If-Modified-Since") == lastModified
		mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", lastModified)
		_, _ = w.Write([]byte("||example.com^\n"))
	}))
	defer srv.Close()

	job := newFetchJob(t, srv.URL, true)
	job.etag = etag
	job.lastModified = lastModified
	out, err := fetchSource(context.Background(), newHTTPClient(), job, time.Second, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if !out.notModified {
		t.Fatal("expected notModified outcome")
	}
	if out.etag != etag || out.lastModified != lastModified {
		t.Fatalf("conditional metadata = (%q, %q), want preserved", out.etag, out.lastModified)
	}
	mu.Lock()
	seen := conditionalSeen
	mu.Unlock()
	if !seen {
		t.Fatal("conditional headers were not sent")
	}

	freshJob := newFetchJob(t, srv.URL, false)
	fresh, err := fetchSource(context.Background(), newHTTPClient(), freshJob, time.Second, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.notModified || fresh.text != "||example.com^\n" || fresh.etag != etag || fresh.lastModified != lastModified {
		t.Fatalf("fresh outcome = %+v", fresh)
	}
}

func TestFetchSource304WithoutContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()
	job := newFetchJob(t, srv.URL, false)
	_, err := fetchSource(context.Background(), newHTTPClient(), job, time.Second, 1024)
	if err == nil || !strings.Contains(err.Error(), "304 without cached content") {
		t.Fatalf("fetchSource() error = %v", err)
	}
}

func TestFetchSourceNetworkErrorScrubsURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	job := newFetchJob(t, srv.URL+"/private-path?token=private-token", false)
	srv.Close()

	_, err := fetchSource(context.Background(), newHTTPClient(), job, time.Second, 1024)
	if err == nil {
		t.Fatal("fetchSource() succeeded against closed server")
	}
	for _, secret := range []string{"private-path", "private-token", "http://"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaks %q: %v", secret, err)
		}
	}
}

func TestScrubHTTPError(t *testing.T) {
	inner := errors.New("dial failed")
	err := fmt.Errorf("outer: %w", &url.Error{Op: "Get", URL: "https://example.com/?token=secret", Err: inner})
	if got := scrubHTTPError(err); got != inner {
		t.Fatalf("scrubHTTPError() = %v, want %v", got, inner)
	}
	if scrubHTTPError(nil) != nil {
		t.Fatal("scrubHTTPError(nil) != nil")
	}
}

func TestLooksLikeHTML(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"html", "<!DOCTYPE html><html></html>", true},
		{"bom html", "\ufeff  \n<html>", true},
		{"rule list", "! comment\n||example.com^\n", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := looksLikeHTML(tt.text); got != tt.want {
				t.Fatalf("looksLikeHTML(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}
