package server

import (
	"context"
	"net/netip"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/pool"
)

// Handler handles incoming request q and MUST ALWAYS return a response.
// Handler MUST handle dns errors by itself and return a proper error responses.
// e.g. Return a SERVFAIL if something goes wrong.
// If Handle() returns a nil resp, caller will
// udp: do nothing.
// tcp/dot: close the connection immediately.
// doh: send a 500 response.
// doq: close the stream immediately.
type Handler interface {
	Handle(ctx context.Context, q *dns.Msg, meta QueryMeta, packer PayloadPacker) (respPayload *[]byte)
}

// PayloadPacker encodes responses in the wire format required by the server
// transport. Msg packs a dns.Msg; Wire copies an already packed DNS message
// (the server handler's cache-hit fast path). Both functions return buffers
// that the caller must release with pool.ReleaseBuf. Both fields must be
// non-nil; the zero value is not usable.
type PayloadPacker struct {
	Msg  func(m *dns.Msg) (*[]byte, error)
	Wire func(wire []byte) (*[]byte, error)
}

var (
	rawPayloadPacker = PayloadPacker{Msg: pool.PackBuffer, Wire: pool.CopyBuffer}
	tcpPayloadPacker = PayloadPacker{Msg: pool.PackTCPBuffer, Wire: pool.PackTCPRawBuffer}
)

type QueryMeta struct {
	FromUDP bool

	// Optional
	ClientAddr netip.Addr
	ServerName string
	UrlPath    string
}
