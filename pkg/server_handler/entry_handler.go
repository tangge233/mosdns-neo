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

package server_handler

import (
	"context"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/mlog"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/server"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
)

const (
	defaultQueryTimeout = time.Second * 10
)

var (
	nopLogger = mlog.Nop()
)

type EntryHandlerOpts struct {
	// Logger is used for logging. Default is a noop logger.
	Logger *zap.Logger

	// Required.
	Entry sequence.Executable

	// QueryTimeout limits the timeout value of each query.
	// Default is defaultQueryTimeout.
	QueryTimeout time.Duration
}

func (opts *EntryHandlerOpts) init() {
	if opts.Logger == nil {
		opts.Logger = nopLogger
	}
	utils.SetDefaultNum(&opts.QueryTimeout, defaultQueryTimeout)
}

type EntryHandler struct {
	opts EntryHandlerOpts
}

var _ server.Handler = (*EntryHandler)(nil)

func NewEntryHandler(opts EntryHandlerOpts) *EntryHandler {
	opts.init()
	return &EntryHandler{opts: opts}
}

// ServeDNS implements server.Handler.
// If entry returns an error, a SERVFAIL response will be returned.
// If entry returns without a response, a REFUSED response will be returned.
func (h *EntryHandler) Handle(ctx context.Context, q *dns.Msg, serverMeta server.QueryMeta, packer server.PayloadPacker) *[]byte {
	// basic query check.
	if q.Response || len(q.Question) != 1 || len(q.Answer)+len(q.Ns) > 0 || len(q.Extra) > 1 {
		return nil
	}
	if opt := q.IsEdns0(); opt != nil && opt.Version() != 0 {
		resp := badVersResponse(q, opt)
		if serverMeta.FromUDP {
			resp.Truncate(getValidUDPSize(opt))
		}
		payload, err := packer.Msg(resp)
		if err != nil {
			h.opts.Logger.Error("internal err: failed to pack badvers resp", zap.Error(err))
			return nil
		}
		return payload
	}

	ddl := time.Now().Add(h.opts.QueryTimeout)
	ctx, cancel := context.WithDeadline(ctx, ddl)
	defer cancel()

	qCtx := query_context.NewContext(q)
	qCtx.ServerMeta = serverMeta

	// exec entry
	err := h.opts.Entry.Exec(ctx, qCtx)
	var resp *dns.Msg
	if err != nil {
		h.opts.Logger.Warn("entry err", qCtx.InfoField(), zap.Error(err))
		resp = new(dns.Msg)
		resp.SetReply(q)
		resp.Rcode = dns.RcodeServerFailure
	} else if payload := h.packPackedResponse(qCtx, serverMeta, packer); payload != nil {
		// Fast path: the response stayed packed (e.g. cache hit followed by
		// has_resp/accept), so it can be written without unpacking dns.Msg.
		return payload
	} else {
		resp = qCtx.R()
	}

	if resp == nil {
		resp = new(dns.Msg)
		resp.SetReply(q)
		resp.Rcode = dns.RcodeRefused
	}
	// We assume that our server is a forwarder.
	resp.RecursionAvailable = true
	if q := qCtx.Q(); q.Opcode == dns.OpcodeQuery {
		resp.RecursionDesired = q.RecursionDesired
		resp.CheckingDisabled = q.CheckingDisabled
	}

	// add respOpt back to resp
	if respOpt := qCtx.RespOpt(); respOpt != nil {
		resp.Extra = append(resp.Extra, respOpt)
	}

	if serverMeta.FromUDP {
		udpSize := getValidUDPSize(qCtx.ClientOpt())
		resp.Truncate(udpSize)
	}

	payload, err := packer.Msg(resp)
	if err != nil {
		h.opts.Logger.Error("internal err: failed to pack resp msg", qCtx.InfoField(), zap.Error(err))
		return nil
	}
	return payload
}

// packPackedResponse writes a pending packed response directly into the
// transport payload. It returns nil when the response must be materialized by
// the regular path (no packed response, UDP truncation needed, or packing
// cannot preserve the response semantics).
func (h *EntryHandler) packPackedResponse(qCtx *query_context.Context, serverMeta server.QueryMeta, packer server.PayloadPacker) *[]byte {
	wireLen := qCtx.WireResponseLen()
	if wireLen == 0 {
		return nil
	}
	respOpt := qCtx.RespOpt()
	optLen := 0
	if respOpt != nil {
		optLen = dns.Len(respOpt)
	}
	need := wireLen + optLen
	if need > dns.MaxMsgSize {
		return nil
	}
	scratch := pool.GetBuf(need)
	defer pool.ReleaseBuf(scratch)

	out, ok := qCtx.AppendWireResponse((*scratch)[:0], respOpt)
	if !ok || len(out) < 12 {
		return nil
	}
	// Forwarder responses always set RA. AppendWireResponse packs the stored
	// response verbatim, so patch the header flags bytes here.
	patchPackedResponseFlags(out, qCtx.Q())
	if serverMeta.FromUDP {
		udpSize := getValidUDPSize(qCtx.ClientOpt())
		if len(out) > udpSize {
			return nil // Let the regular path truncate the unpacked message.
		}
	}
	payload, err := packer.Wire(out)
	if err != nil {
		h.opts.Logger.Error("internal err: failed to pack wire resp msg", qCtx.InfoField(), zap.Error(err))
		return nil
	}
	return payload
}

// opt can be nil.
const (
	maxEDNSUDPSize     = 4096
	defaultEDNSUDPSize = 1200

	dnsFlagRD = 0x01
	dnsFlagRA = 0x80
	dnsFlagCD = 0x10
)

func patchPackedResponseFlags(out []byte, q *dns.Msg) {
	out[3] |= dnsFlagRA
	if q.Opcode != dns.OpcodeQuery {
		return
	}
	if q.RecursionDesired {
		out[2] |= dnsFlagRD
	} else {
		out[2] &^= dnsFlagRD
	}
	if q.CheckingDisabled {
		out[3] |= dnsFlagCD
	} else {
		out[3] &^= dnsFlagCD
	}
}

func badVersResponse(q *dns.Msg, clientOpt *dns.OPT) *dns.Msg {
	resp := new(dns.Msg)
	resp.SetReply(q)
	resp.Rcode = dns.RcodeBadVers
	resp.RecursionAvailable = true
	opt := &dns.OPT{Hdr: dns.RR_Header{Name: ".", Rrtype: dns.TypeOPT, Class: defaultEDNSUDPSize}}
	if clientOpt.Do() {
		opt.SetDo()
	}
	resp.Extra = append(resp.Extra, opt)
	return resp
}

func getValidUDPSize(opt *dns.OPT) int {
	var s uint16
	if opt != nil {
		s = opt.UDPSize()
	}
	if s < dns.MinMsgSize {
		s = dns.MinMsgSize
	}
	if s > maxEDNSUDPSize {
		s = maxEDNSUDPSize
	}
	return int(s)
}
