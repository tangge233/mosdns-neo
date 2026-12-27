package server

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
)

type tcpTestHandlerFunc func(context.Context, *dns.Msg, QueryMeta, PayloadPacker) *[]byte

func (f tcpTestHandlerFunc) Handle(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) *[]byte {
	return f(ctx, q, meta, packer)
}

type tcpTrackingListener struct {
	net.Listener
	eof       chan struct{}
	closed    chan struct{}
	onceEOF   sync.Once
	onceClose sync.Once
}

func (l *tcpTrackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &tcpTrackingConn{Conn: c, l: l}, nil
}

func (l *tcpTrackingListener) markEOF() {
	l.onceEOF.Do(func() { close(l.eof) })
}

func (l *tcpTrackingListener) markClosed() {
	l.onceClose.Do(func() { close(l.closed) })
}

type tcpTrackingConn struct {
	net.Conn
	l *tcpTrackingListener
}

func (c *tcpTrackingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		c.l.markEOF()
	}
	return n, err
}

func (c *tcpTrackingConn) Close() error {
	c.l.markClosed()
	return c.Conn.Close()
}

func TestServeTCPRespondsAfterClientHalfClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tracked := &tcpTrackingListener{
		Listener: ln,
		eof:      make(chan struct{}),
		closed:   make(chan struct{}),
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeTCP(tracked, tcpTestHandlerFunc(func(ctx context.Context, q *dns.Msg, _ QueryMeta, packer PayloadPacker) *[]byte {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil
			}
			if ctx.Err() != nil {
				return nil
			}
			r := new(dns.Msg)
			r.SetReply(q)
			r.RecursionAvailable = true
			payload, err := packer.Msg(r)
			if err != nil {
				return nil
			}
			return payload
		}), TCPServerOpts{IdleTimeout: time.Second})
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		select {
		case <-errCh:
		case <-time.After(2 * time.Second):
			t.Error("ServeTCP did not exit")
		}
	})

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	t.Cleanup(releaseHandler)

	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x4242
	if _, err := dnsutils.WriteMsgToTCP(conn, q); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}

	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("connection type %T, want *net.TCPConn", conn)
	}
	if err := tcpConn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-tracked.eof:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not observe client half-close")
	}
	select {
	case <-tracked.closed:
		t.Fatal("server closed connection before pending response was written")
	case <-time.After(50 * time.Millisecond):
	}

	releaseHandler()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	raw, err := dnsutils.ReadRawMsgFromTCP(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.ReleaseBuf(raw)
	resp := new(dns.Msg)
	if err := resp.Unpack(*raw); err != nil {
		t.Fatal(err)
	}
	if resp.Id != q.Id || !resp.Response || !resp.RecursionAvailable {
		t.Fatalf("unexpected response: id=%#x response=%v ra=%v", resp.Id, resp.Response, resp.RecursionAvailable)
	}
}
