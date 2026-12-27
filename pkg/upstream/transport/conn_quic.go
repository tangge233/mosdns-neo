package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
)

const (
	quicQueryTimeout = time.Second * 6
)

var (
	errDoQNonZeroMessageID = errors.New("doq: non-zero response message ID")
)

var _ DnsConn = (*QuicDnsConn)(nil)

type QuicDnsConn struct {
	c *quic.Conn
}

func NewQuicDnsConn(c *quic.Conn) *QuicDnsConn {
	return &QuicDnsConn{c: c}
}

func (c *QuicDnsConn) Close() error {
	return c.c.CloseWithError(quic.ApplicationErrorCode(dnsutils.DoQNoError), "")
}

func (c *QuicDnsConn) ReserveNewQuery() (_ ReservedExchanger, closed bool) {
	select {
	case <-c.c.Context().Done():
		return nil, true
	default:
	}
	s, err := c.c.OpenStream()
	if err != nil {
		select {
		case <-c.c.Context().Done():
			return nil, true
		default:
		}
		return nil, false
	}
	return &quicReservedExchanger{conn: c.c, stream: s}, false
}

type quicReservedExchanger struct {
	conn   *quic.Conn
	stream *quic.Stream
}

var _ ReservedExchanger = (*quicReservedExchanger)(nil)

func (ote *quicReservedExchanger) ExchangeReserved(ctx context.Context, q []byte) (resp *[]byte, err error) {
	stream := ote.stream

	payload, err := copyMsgWithLenHdr(q)
	if err != nil {
		stream.CancelWrite(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
		stream.CancelRead(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
		return nil, err
	}

	// 4.2.1.  DNS Message IDs
	//    When sending queries over a QUIC connection, the DNS Message ID MUST
	//    be set to 0.  The stream mapping for DoQ allows for unambiguous
	//    correlation of queries and responses, so the Message ID field is not
	//    required.
	orgQid := binary.BigEndian.Uint16((*payload)[2:])
	binary.BigEndian.PutUint16((*payload)[2:], 0)

	stream.SetDeadline(time.Now().Add(quicQueryTimeout))
	_, err = stream.Write(*payload)
	pool.ReleaseBuf(payload)
	if err != nil {
		stream.CancelRead(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
		stream.CancelWrite(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
		return nil, err
	}

	// RFC 9250 4.2
	//    The client MUST send the DNS query over the selected stream and MUST
	//    indicate through the STREAM FIN mechanism that no further data will
	//    be sent on that stream.
	//
	// Call Close() here will send the STREAM FIN. It won't close Read.
	stream.Close()

	type res struct {
		resp *[]byte
		err  error
	}
	rc := make(chan res, 1)
	go func() {
		r, err := dnsutils.ReadRawMsgFromTCP(stream)
		rc <- res{resp: r, err: err}
	}()

	select {
	case <-ctx.Done():
		stream.CancelRead(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
		return nil, context.Cause(ctx)
	case r := <-rc:
		if r.err != nil {
			stream.CancelRead(quic.StreamErrorCode(dnsutils.DoQNoError))
			return nil, r.err
		}
		if err := applyDoQResponseID(r.resp, orgQid); err != nil {
			_ = ote.conn.CloseWithError(quic.ApplicationErrorCode(dnsutils.DoQProtocolError), err.Error())
			if r.resp != nil {
				pool.ReleaseBuf(r.resp)
			}
			return nil, err
		}
		stream.CancelRead(quic.StreamErrorCode(dnsutils.DoQNoError))
		return r.resp, nil
	}
}

func (ote *quicReservedExchanger) WithdrawReserved() {
	s := ote.stream
	s.CancelRead(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
	s.CancelWrite(quic.StreamErrorCode(dnsutils.DoQRequestCancelled))
}

func applyDoQResponseID(payload *[]byte, orgQid uint16) error {
	if payload == nil || len(*payload) < dnsutils.DnsHeaderLen {
		return dnsutils.ErrPayloadTooSmall
	}
	if binary.BigEndian.Uint16(*payload) != 0 {
		return errDoQNonZeroMessageID
	}
	binary.BigEndian.PutUint16(*payload, orgQid)
	return nil
}
