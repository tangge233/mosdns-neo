package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/miekg/dns"
)

type httpTestHandlerFunc func(context.Context, *dns.Msg, QueryMeta, PayloadPacker) *[]byte

func (f httpTestHandlerFunc) Handle(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
	return f(ctx, q, meta, packer)
}

func TestHttpHandlerNormalizesSNI(t *testing.T) {
	var gotMeta QueryMeta
	dnsHandler := httpTestHandlerFunc(func(_ context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
		gotMeta = meta
		r := new(dns.Msg)
		r.SetReply(q)
		payload, err := packer.Msg(r)
		if err != nil {
			return nil
		}
		return payload
	})
	h := NewHttpHandler(dnsHandler, HttpHandlerOpts{})

	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x4242
	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	url := "https://doh.example/dns-query?dns=" + base64.RawURLEncoding.EncodeToString(wire)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Accept", "application/dns-message")
	req.TLS = &tls.ConnectionState{ServerName: "Example.COM"}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if gotMeta.ServerName != "example.com" {
		t.Fatalf("ServerName = %q, want example.com", gotMeta.ServerName)
	}
	resp := new(dns.Msg)
	if err := resp.Unpack(rec.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if resp.Id != q.Id || !resp.Response {
		t.Fatalf("unexpected response: id=%#x response=%v", resp.Id, resp.Response)
	}
}

func TestHttpHandlerRejectsOversizedPost(t *testing.T) {
	body := bytes.Repeat([]byte{0}, dns.MaxMsgSize+1)
	if _, err := ReadMsgFromReq(newPostRequest(body)); !errors.Is(err, errRequestBodyTooLarge) {
		t.Fatalf("err = %v, want oversized body error", err)
	}

	h := NewHttpHandler(httpTestHandlerFunc(func(context.Context, *dns.Msg, QueryMeta, PayloadPacker) *[]byte {
		t.Fatal("handler should not be called")
		return nil
	}), HttpHandlerOpts{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newPostRequest(body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func newPostRequest(body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "https://doh.example/dns-query", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/dns-message")
	return req
}

func TestReadClientAddrFromXFF(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"192.0.2.1", "192.0.2.1", false},
		{"192.0.2.1, 198.51.100.1", "192.0.2.1", false},
		{" 192.0.2.1 , 198.51.100.1", "192.0.2.1", false},
		{"not-an-ip", "", true},
	} {
		got, err := readClientAddrFromXFF(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("readClientAddrFromXFF(%q) succeeded with %v", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("readClientAddrFromXFF(%q): %v", tc.in, err)
		}
		if got.String() != tc.want {
			t.Fatalf("readClientAddrFromXFF(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}
