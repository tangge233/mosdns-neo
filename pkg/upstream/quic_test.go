package upstream

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/utils"
)

func newHTTP3TestServer(t *testing.T, handler http.Handler) (string, func()) {
	t.Helper()
	cert, err := utils.GenerateCertificate("test")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http3.Server{
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		Handler:   handler,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(pc) }()
	cleanup := func() {
		_ = srv.Close()
		_ = pc.Close()
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
			t.Error("http3 test server did not exit")
		}
	}
	return pc.LocalAddr().String(), cleanup
}

func newHTTP3DNSHandler() (http.Handler, *atomic.Value, *atomic.Bool) {
	var proto atomic.Value
	var badRequest atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		proto.Store(req.Proto)
		if req.Method != http.MethodGet || req.Header.Get("Accept") != "application/dns-message" {
			badRequest.Store(true)
		}
		wire, err := base64.RawURLEncoding.DecodeString(req.URL.Query().Get("dns"))
		if err != nil {
			badRequest.Store(true)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q := new(dns.Msg)
		if err := q.Unpack(wire); err != nil {
			badRequest.Store(true)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if q.Id != 0 {
			badRequest.Store(true)
		}
		r := new(dns.Msg)
		r.SetReply(q)
		payload, err := r.Pack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(payload)
	})
	return handler, &proto, &badRequest
}

func TestDoH3(t *testing.T) {
	handler, proto, badRequest := newHTTP3DNSHandler()
	addr, stop := newHTTP3TestServer(t, handler)
	defer stop()

	u, err := NewUpstream("h3://"+addr+"/dns-query", Opt{
		TLSConfig: &tls.Config{InsecureSkipVerify: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	if err := testUpstream(u); err != nil {
		t.Fatal(err)
	}
	if got, _ := proto.Load().(string); got != "HTTP/3.0" {
		t.Fatalf("DoH negotiated %q, want HTTP/3.0", got)
	}
	if badRequest.Load() {
		t.Fatal("received invalid HTTP/3 DoH request")
	}
}

func TestHTTP3DialFuncTimeout(t *testing.T) {
	timeout := 50 * time.Millisecond
	dial := newHTTP3DialFunc(nil, func(ctx context.Context) (*net.UDPAddr, error) {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}, timeout)

	start := time.Now()
	_, err := dial(context.Background(), "", &tls.Config{}, &quic.Config{})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("dial took %s, want bounded by timeout", elapsed)
	}
}

type doqTestReplyFunc func(*dns.Msg) (*dns.Msg, error)

func newDoQTestServer(t *testing.T, reply doqTestReplyFunc) (string, func()) {
	t.Helper()
	cert, err := utils.GenerateCertificate("test")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{dnsutils.DoQALPN},
	}
	qt := &quic.Transport{Conn: pc}
	ln, err := qt.Listen(tlsConfig, &quic.Config{MaxIdleTimeout: 5 * time.Second})
	if err != nil {
		_ = qt.Close()
		_ = pc.Close()
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept(ctx)
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c *quic.Conn) {
				defer wg.Done()
				defer c.CloseWithError(0, "")
				for {
					stream, err := c.AcceptStream(ctx)
					if err != nil {
						return
					}
					wg.Add(1)
					go func(s *quic.Stream) {
						defer wg.Done()
						defer s.Close()
						q, _, err := dnsutils.ReadMsgFromTCP(s)
						if err != nil {
							return
						}
						r, err := reply(q)
						if err != nil || r == nil {
							return
						}
						_, _ = dnsutils.WriteMsgToTCP(s, r)
					}(stream)
				}
			}(conn)
		}
	}()

	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			_ = ln.Close()
			_ = qt.Close()
			_ = pc.Close()
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("doq test server did not exit")
			}
		})
	}
	return pc.LocalAddr().String(), stop
}

func TestDoQ(t *testing.T) {
	addr, stop := newDoQTestServer(t, func(q *dns.Msg) (*dns.Msg, error) {
		r := new(dns.Msg)
		r.SetReply(q)
		r.RecursionAvailable = true
		return r, nil
	})
	defer stop()

	u, err := NewUpstream("doq://"+addr, Opt{
		TLSConfig: &tls.Config{InsecureSkipVerify: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	if err := testUpstream(u); err != nil {
		t.Fatal(err)
	}
}

func TestDoQRejectsNonZeroResponseID(t *testing.T) {
	addr, stop := newDoQTestServer(t, func(q *dns.Msg) (*dns.Msg, error) {
		r := new(dns.Msg)
		r.SetReply(q)
		r.Id = 0x1234
		return r, nil
	})
	defer stop()

	u, err := NewUpstream("doq://"+addr, Opt{
		TLSConfig: &tls.Config{InsecureSkipVerify: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x2222
	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := u.ExchangeContext(ctx, wire)
	if resp != nil {
		pool.ReleaseBuf(resp)
	}
	if err == nil || !strings.Contains(err.Error(), "non-zero response message ID") {
		t.Fatalf("err = %v, want non-zero response message ID error", err)
	}
}
