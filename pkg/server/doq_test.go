package server

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/quic-go/quic-go"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"go.uber.org/zap"
)

func TestSetDoQResponseIDZero(t *testing.T) {
	payload := make([]byte, 2+12)
	payload[0], payload[1] = 0x00, 0x0c
	payload[2], payload[3] = 0xab, 0xcd
	setDoQResponseIDZero(&payload)
	if payload[2] != 0 || payload[3] != 0 {
		t.Fatalf("message ID = %x%x, want 0000", payload[2], payload[3])
	}
	if payload[0] != 0x00 || payload[1] != 0x0c {
		t.Fatalf("length prefix modified: %x%x", payload[0], payload[1])
	}

	short := []byte{1, 2, 3}
	setDoQResponseIDZero(&short)
}

type doqTestHandlerFunc func(context.Context, *dns.Msg, QueryMeta, PayloadPacker) *[]byte

func (f doqTestHandlerFunc) Handle(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
	return f(ctx, q, meta, packer)
}

func newTestDoQServer(t *testing.T, handler Handler, opts DoQServerOpts) (string, func()) {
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
	l, err := qt.Listen(tlsConfig, &quic.Config{MaxIdleTimeout: 5 * time.Second})
	if err != nil {
		_ = qt.Close()
		_ = pc.Close()
		t.Fatal(err)
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	errCh := make(chan error, 1)
	go func() { errCh <- ServeDoQ(l, handler, opts) }()
	stop := func() {
		_ = l.Close()
		_ = qt.Close()
		_ = pc.Close()
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
			t.Error("ServeDoQ did not exit")
		}
	}
	return pc.LocalAddr().String(), stop
}

func dialTestDoQ(t *testing.T, addr string) *quic.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := quic.DialAddr(ctx, addr, &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{dnsutils.DoQALPN},
	}, &quic.Config{MaxIdleTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
	return conn
}

func writeTestDoQQuery(t *testing.T, conn *quic.Conn, q *dns.Msg) *quic.Stream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stream, err := conn.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := pool.PackTCPBuffer(q)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.ReleaseBuf(payload)
	if _, err := stream.Write(*payload); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	return stream
}

func testDoQQuery(id uint16) *dns.Msg {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = id
	return q
}

func TestServeDoQForcesZeroResponseID(t *testing.T) {
	handler := doqTestHandlerFunc(func(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
		r := new(dns.Msg)
		r.SetReply(q)
		r.Id = 0xBEEF
		payload, err := packer.Msg(r)
		if err != nil {
			return nil
		}
		return payload
	})
	addr, stop := newTestDoQServer(t, handler, DoQServerOpts{})
	defer stop()

	conn := dialTestDoQ(t, addr)
	stream := writeTestDoQQuery(t, conn, testDoQQuery(0))
	respBytes, err := dnsutils.ReadRawMsgFromTCP(stream)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.ReleaseBuf(respBytes)
	if got := binary.BigEndian.Uint16(*respBytes); got != 0 {
		t.Fatalf("response message ID = %#x, want 0", got)
	}
	resp := new(dns.Msg)
	if err := resp.Unpack(*respBytes); err != nil {
		t.Fatal(err)
	}
	if !resp.Response {
		t.Fatal("response QR bit is not set")
	}
}

func TestServeDoQRejectsNonZeroQueryID(t *testing.T) {
	var called atomic.Bool
	handler := doqTestHandlerFunc(func(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
		called.Store(true)
		return nil
	})
	addr, stop := newTestDoQServer(t, handler, DoQServerOpts{})
	defer stop()

	conn := dialTestDoQ(t, addr)
	writeTestDoQQuery(t, conn, testDoQQuery(0x1234))
	select {
	case <-conn.Context().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("connection was not closed")
	}
	cause := context.Cause(conn.Context())
	var appErr *quic.ApplicationError
	if !errors.As(cause, &appErr) {
		t.Fatalf("close cause = %v (%T), want ApplicationError", cause, cause)
	}
	if !appErr.Remote || appErr.ErrorCode != quic.ApplicationErrorCode(dnsutils.DoQProtocolError) {
		t.Fatalf("app error = %+v, want remote DOQ_PROTOCOL_ERROR", appErr)
	}
	if called.Load() {
		t.Fatal("handler called for non-zero message ID")
	}
}

func TestServeDoQExcessiveLoadCloseCode(t *testing.T) {
	handler := doqTestHandlerFunc(func(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
		r := new(dns.Msg)
		r.SetReply(q)
		payload, err := packer.Msg(r)
		if err != nil {
			return nil
		}
		return payload
	})
	addr, stop := newTestDoQServer(t, handler, DoQServerOpts{MaxConcurrentConnections: 1})
	defer stop()

	first := dialTestDoQ(t, addr)
	stream := writeTestDoQQuery(t, first, testDoQQuery(0))
	respBytes, err := dnsutils.ReadRawMsgFromTCP(stream)
	if err != nil {
		t.Fatal(err)
	}
	pool.ReleaseBuf(respBytes)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	second, err := quic.DialAddr(ctx, addr, &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{dnsutils.DoQALPN},
	}, &quic.Config{MaxIdleTimeout: 5 * time.Second})
	var cause error
	if err != nil {
		cause = err
	} else {
		defer func() { _ = second.CloseWithError(0, "") }()
		select {
		case <-second.Context().Done():
			cause = context.Cause(second.Context())
		case <-time.After(2 * time.Second):
			t.Fatal("excess connection was not closed")
		}
	}
	var appErr *quic.ApplicationError
	if !errors.As(cause, &appErr) {
		t.Fatalf("close cause = %v (%T), want ApplicationError", cause, cause)
	}
	if appErr.ErrorCode != quic.ApplicationErrorCode(dnsutils.DoQExcessiveLoad) {
		t.Fatalf("app error = %+v, want DOQ_EXCESSIVE_LOAD", appErr)
	}
}
