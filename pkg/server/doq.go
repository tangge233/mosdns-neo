/*
 * Copyright (C) 2020-2022, IrineSistiana
 *
 * This file is part of mosdns-neo.
 *
 * mosdns-neo is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * mosdns-neo is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package server

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"go.uber.org/zap"
)

const (
	defaultQuicIdleTimeout      = time.Second * 30
	streamReadTimeout           = time.Second * 2
	quicFirstReadTimeout        = time.Second * 2
	defaultMaxDoQStreams        = 512
	defaultMaxDoQStreamsPerConn = 64
	defaultMaxDoQConnections    = 1024
	streamWriteTimeout          = time.Second * 5
	doqExcessiveLoadErrorCode   = quic.StreamErrorCode(dnsutils.DoQExcessiveLoad)
)

type DoQServerOpts struct {
	Logger                      *zap.Logger
	IdleTimeout                 time.Duration
	MaxConcurrentStreams        int
	MaxConcurrentStreamsPerConn int
	MaxConcurrentConnections    int
}

// ServeDoQ starts a server at l. It returns if l had an Accept() error.
// It always returns a non-nil error.
// setDoQResponseIDZero clears the DNS message ID in a TCP-framed DoQ payload
// (2-byte length prefix followed by the DNS header).
func setDoQResponseIDZero(payload *[]byte) {
	if payload == nil || len(*payload) < 2+dnsutils.DnsHeaderLen {
		return
	}
	(*payload)[2] = 0
	(*payload)[3] = 0
}

func ServeDoQ(l *quic.Listener, h Handler, opts DoQServerOpts) error {
	logger := opts.Logger
	if logger == nil {
		logger = nopLogger
	}
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultQuicIdleTimeout
	}
	maxStreams := opts.MaxConcurrentStreams
	if maxStreams <= 0 {
		maxStreams = defaultMaxDoQStreams
	}
	maxStreamsPerConn := opts.MaxConcurrentStreamsPerConn
	if maxStreamsPerConn <= 0 {
		maxStreamsPerConn = defaultMaxDoQStreamsPerConn
	}
	// Bound the number of in-flight stream handlers. Each stalled stream can
	// otherwise hold a goroutine and read buffer until its deadline expires.
	streamSem := make(chan struct{}, maxStreams)
	maxConns := opts.MaxConcurrentConnections
	if maxConns <= 0 {
		maxConns = defaultMaxDoQConnections
	}
	connSem := make(chan struct{}, maxConns)

	listenerCtx, cancel := context.WithCancelCause(context.Background())
	defer cancel(errListenerCtxCanceled)
	for {
		c, err := l.Accept(listenerCtx)
		if err != nil {
			return fmt.Errorf("unexpected listener err: %w", err)
		}

		// handle connection
		select {
		case connSem <- struct{}{}:
		default:
			_ = c.CloseWithError(quic.ApplicationErrorCode(dnsutils.DoQExcessiveLoad), "excessive load")
			continue
		}
		connCtx, cancelConn := context.WithCancelCause(listenerCtx)
		go func() {
			defer func() { <-connSem }()
			defer c.CloseWithError(quic.ApplicationErrorCode(dnsutils.DoQNoError), "")
			defer cancelConn(errConnectionCtxCanceled)

			var clientAddr netip.Addr
			ta, ok := c.RemoteAddr().(*net.UDPAddr)
			if ok {
				clientAddr = ta.AddrPort().Addr()
			}
			connStreamSem := make(chan struct{}, maxStreamsPerConn)

			firstRead := true
			for {
				var streamAcceptTimeout time.Duration
				if firstRead {
					firstRead = false
					streamAcceptTimeout = quicFirstReadTimeout
				} else {
					streamAcceptTimeout = idleTimeout
				}
				streamAcceptCtx, cancelStreamAccept := context.WithTimeout(connCtx, streamAcceptTimeout)
				stream, err := c.AcceptStream(streamAcceptCtx)
				cancelStreamAccept()
				if err != nil {
					return
				}

				// Reserve a handler slot before spawning. Reject excess streams
				// immediately with DOQ_EXCESSIVE_LOAD instead of letting them
				// accumulate unbounded goroutines and buffers.
				select {
				case connStreamSem <- struct{}{}:
				default:
					stream.CancelRead(doqExcessiveLoadErrorCode)
					stream.CancelWrite(doqExcessiveLoadErrorCode)
					stream.Close()
					continue
				}
				select {
				case streamSem <- struct{}{}:
				default:
					<-connStreamSem
					stream.CancelRead(doqExcessiveLoadErrorCode)
					stream.CancelWrite(doqExcessiveLoadErrorCode)
					stream.Close()
					continue
				}

				// Handle stream.
				// For doq, one stream, one query.
				go func(stream *quic.Stream) {
					defer func() {
						<-connStreamSem
						<-streamSem
						stream.Close()
						stream.CancelRead(quic.StreamErrorCode(dnsutils.DoQNoError))
					}()
					// Avoid fragmentation attack.
					stream.SetReadDeadline(time.Now().Add(streamReadTimeout))
					req, _, err := dnsutils.ReadMsgFromTCP(stream)
					if err != nil {
						return
					}
					// RFC 9250 4.2.1: DoQ queries and responses carry message ID 0.
					if req.Id != 0 {
						_ = c.CloseWithError(quic.ApplicationErrorCode(dnsutils.DoQProtocolError), "non-zero message ID")
						return
					}
					queryMeta := QueryMeta{
						ClientAddr: clientAddr,
						ServerName: normalizeServerName(c.ConnectionState().TLS.ServerName),
					}

					resp := h.Handle(connCtx, req, queryMeta, tcpPayloadPacker)
					if resp == nil {
						return
					}
					defer pool.ReleaseBuf(resp)
					// Enforce RFC 9250's zero message ID defensively even if a
					// downstream plugin copied a response with a non-zero ID.
					setDoQResponseIDZero(resp)
					_ = stream.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
					if _, err := stream.Write(*resp); err != nil {
						logger.Warn("failed to write response", zap.Stringer("client", c.RemoteAddr()), zap.Error(err))
						stream.CancelWrite(quic.StreamErrorCode(dnsutils.DoQInternalError))
					}
				}(stream)
			}
		}()
	}
}
