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
 * along with this program.  If not, see <http://www.gnu.org/licenses/>.
 */

package cache

import (
	"encoding/binary"
	"errors"
	"hash/maphash"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/cache"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"golang.org/x/exp/constraints"
)

type key string

var seed = maphash.MakeSeed()

const cacheKeyVersion = 1

func (k key) Sum() uint64 {
	return maphash.String(seed, string(k))
}

// getMsgKey returns a key for the effective upstream query at this cache
// position. It returns an empty string if the query should not be cached.
//
// The packed wire query contains the question, flags, and EDNS options added
// by plugins before the cache (including ECS). ClientOpt is included separately
// because query_context keeps the client's original OPT outside Q(), and later
// plugins may still need its DO bit/options. This prevents collisions between
// otherwise identical queries with different EDNS requirements.
//
// The layout is version(1) | queryLen(4) | queryWire | clientOptMsgLen(4) |
// clientOptMsg. The encoding is kept identical to earlier versions so cache
// dumps remain compatible. Packing reuses a pooled buffer and avoids deep
// copying the query and client OPT.
//
// Note: sizing and packing EDNS options still delegates to miekg/dns, whose
// option encoders may allocate internally (for example EDNS0_SUBNET.pack). We
// keep that cost to preserve exact key compatibility instead of duplicating
// every EDNS option's wire layout here.
func getMsgKey(qCtx *query_context.Context) string {
	q := qCtx.Q()
	if q == nil || q.Response || q.Opcode != dns.OpcodeQuery || len(q.Question) != 1 {
		return ""
	}

	// Shallow copy: PackBuffer only reads the message except for
	// SetExtendedRcode, which updates the OPT TTL. Save and restore that TTL
	// so the caller's query is not modified.
	keyQuery := *q
	keyQuery.Id = 0
	keyQuery.Compress = false
	qOpt := keyQuery.IsEdns0()
	var qOptTTL uint32
	if qOpt != nil {
		qOptTTL = qOpt.Hdr.Ttl
	}

	clientOpt := qCtx.ClientOpt()
	optMsgLen := 0
	if clientOpt != nil {
		// Legacy key encoding packs a standalone dns.Msg containing only the
		// client OPT as its additional record.
		optMsgLen = 12 + dns.Len(clientOpt)
	}
	queryLen := keyQuery.Len()
	if queryLen <= 0 || queryLen > dns.MaxMsgSize || optMsgLen > dns.MaxMsgSize {
		return ""
	}

	// +1 for PackBuffer's conservative length check (it requires len > msgLen).
	need := 1 + 4 + queryLen + 4 + optMsgLen + 1
	bufp := pool.GetBuf(need)
	defer pool.ReleaseBuf(bufp)
	buf := *bufp

	queryWire, err := keyQuery.PackBuffer(buf[5:])
	if qOpt != nil {
		qOpt.Hdr.Ttl = qOptTTL
	}
	if err != nil || len(queryWire) == 0 {
		return ""
	}
	buf[0] = cacheKeyVersion
	binary.BigEndian.PutUint32(buf[1:], uint32(len(queryWire)))
	offset := 5 + len(queryWire)

	if clientOpt == nil {
		binary.BigEndian.PutUint32(buf[offset:], 0)
		return string(buf[:offset+4])
	}

	// The legacy encoding packs a standalone dns.Msg containing only the
	// client OPT: a zeroed 12-byte header with ARCOUNT=1, then the OPT RR.
	// Write the header directly and pack the RR without copying the OPT.
	// Packing the OPT clears its extended RCODE bits; preserve the caller's
	// original TTL while producing the same wire bytes as before.
	optMsgStart := offset + 4
	hdr := buf[optMsgStart : optMsgStart+12]
	clear(hdr)
	binary.BigEndian.PutUint16(hdr[10:12], 1)

	optTTL := clientOpt.Hdr.Ttl
	optRdlength := clientOpt.Hdr.Rdlength
	clientOpt.Hdr.Ttl &= 0x00FFFFFF
	end, err := dns.PackRR(clientOpt, buf, optMsgStart+12, nil, false)
	clientOpt.Hdr.Ttl = optTTL
	clientOpt.Hdr.Rdlength = optRdlength
	if err != nil {
		return ""
	}
	binary.BigEndian.PutUint32(buf[offset:], uint32(end-optMsgStart))
	return string(buf[:end])
}

// item is an immutable cached response. The DNS message is kept in wire
// format without the OPT record; the upstream OPT is stored separately so a
// hit can preserve EDNS state without unpacking or copying a dns.Msg.
type item struct {
	wire       []byte
	ttlOffsets []uint32 // byte offsets of non-OPT TTL fields in wire
	upperRcode byte     // EDNS extended RCODE bits >> 4, stored outside the OPT

	// upstreamOpt is immutable after construction and shared read-only by all
	// cache hits. Neither this OPT nor its EDNS0 options may be mutated; see
	// query_context.Context.UpstreamOpt.
	upstreamOpt    *dns.OPT
	storedTime     time.Time
	expirationTime time.Time
}

var _ query_context.PackedResponse = (*item)(nil)

func (it *item) WireLen() int {
	return len(it.wire)
}

// elapsedTTL returns the number of whole seconds since the response was
// stored, clamped to uint32. Non-positive deltas (clock skew or a zero stored
// time) leave TTLs unchanged.
func (it *item) elapsedTTL(now time.Time) uint32 {
	if it.storedTime.IsZero() || !now.After(it.storedTime) {
		return 0
	}
	secs := now.Sub(it.storedTime).Seconds()
	if secs <= 0 {
		return 0
	}
	if secs >= float64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(secs)
}

// Unpack materializes the cached response. The returned message does not
// contain the OPT record; callers that need EDNS state must use UpstreamOpt
// (cache hits restore it on the query context).
//
// Unpacking is the slow path: it reparses the wire message and therefore costs
// more than copying a prebuilt dns.Msg. Plugins that only test response
// presence must use Context.HasResponse instead of Context.R.
func (it *item) Unpack(id uint16, fixedTTL uint32) *dns.Msg {
	m := new(dns.Msg)
	if err := m.Unpack(it.wire); err != nil {
		return nil
	}
	if fixedTTL > 0 {
		dnsutils.SetTTL(m, fixedTTL)
	} else {
		dnsutils.SubtractTTL(m, it.elapsedTTL(time.Now()))
	}
	m.Id = id
	m.Rcode |= int(it.upperRcode) << 4
	return m
}

// AppendWire appends the raw response plus respOpt to dst, patching header ID,
// TTLs, and ARCOUNT. It is the zero-allocation path used by the server handler
// when no plugin needs the dns.Msg representation.
func (it *item) AppendWire(dst []byte, id uint16, fixedTTL uint32, respOpt *dns.OPT) ([]byte, bool) {
	bodyLen := len(it.wire)
	optLen := 0
	if respOpt != nil {
		optLen = dns.Len(respOpt)
	}
	total := bodyLen + optLen
	if total > dns.MaxMsgSize {
		return nil, false
	}
	start := len(dst)
	if cap(dst)-start < total {
		return nil, false
	}
	dst = dst[:start+total]
	out := dst[start:]
	copy(out, it.wire)
	binary.BigEndian.PutUint16(out[0:2], id)

	if fixedTTL > 0 {
		for _, off := range it.ttlOffsets {
			binary.BigEndian.PutUint32(out[off:off+4], fixedTTL)
		}
	} else {
		elapsed := it.elapsedTTL(time.Now())
		for _, off := range it.ttlOffsets {
			ttl := binary.BigEndian.Uint32(out[off : off+4])
			if ttl > elapsed {
				ttl -= elapsed
			} else {
				ttl = 1
			}
			binary.BigEndian.PutUint32(out[off:off+4], ttl)
		}
	}

	if respOpt != nil {
		optRdlength := respOpt.Hdr.Rdlength
		end, err := dns.PackRR(respOpt, out, bodyLen, nil, false)
		respOpt.Hdr.Rdlength = optRdlength
		if err != nil || end != total {
			return nil, false
		}
		// OPT layout: root name (1) + type (2) + class (2) + TTL (4).
		// The upper 8 TTL bits carry the extended RCODE. Match dns.Msg.Pack,
		// which overwrites those bits from the message RCODE (including zero).
		out[bodyLen+5] = it.upperRcode
		arcount := binary.BigEndian.Uint16(out[10:12])
		if arcount == ^uint16(0) {
			return nil, false
		}
		binary.BigEndian.PutUint16(out[10:12], arcount+1)
	} else if it.upperRcode != 0 {
		// Without an OPT record the extended RCODE cannot be encoded.
		return nil, false
	}
	return dst, true
}

// skipWireName skips a wire-format domain name without allocating. Compression
// pointers terminate the name because the caller only needs the offset after
// the name field, not the expanded labels.
func skipWireName(wire []byte, off int) (int, error) {
	for {
		if off >= len(wire) {
			return 0, dns.ErrShortRead
		}
		l := int(wire[off])
		switch l & 0xc0 {
		case 0x00:
			off++
			if l == 0 {
				return off, nil
			}
			off += l
			if off > len(wire) {
				return 0, dns.ErrShortRead
			}
		case 0xc0:
			if off+1 >= len(wire) {
				return 0, dns.ErrShortRead
			}
			return off + 2, nil
		default:
			return 0, dns.ErrRdata
		}
	}
}

// parseTTLOffsets returns the offsets of the TTL field of every non-OPT RR in
// a packed DNS message. Keeping these offsets lets cache hits decrement TTLs
// in place without unpacking the response.
func parseTTLOffsets(wire []byte) ([]uint32, error) {
	if len(wire) < 12 {
		return nil, dns.ErrShortRead
	}
	qd := int(binary.BigEndian.Uint16(wire[4:6]))
	an := int(binary.BigEndian.Uint16(wire[6:8]))
	ns := int(binary.BigEndian.Uint16(wire[8:10]))
	ar := int(binary.BigEndian.Uint16(wire[10:12]))

	off := 12
	for range qd {
		next, err := skipWireName(wire, off)
		if err != nil {
			return nil, err
		}
		if next+4 > len(wire) {
			return nil, dns.ErrShortRead
		}
		off = next + 4
	}

	total := an + ns + ar
	var offsets []uint32
	for range total {
		next, err := skipWireName(wire, off)
		if err != nil {
			return nil, err
		}
		if next+10 > len(wire) {
			return nil, dns.ErrShortRead
		}
		rrtype := binary.BigEndian.Uint16(wire[next : next+2])
		rdlen := int(binary.BigEndian.Uint16(wire[next+8 : next+10]))
		end := next + 10 + rdlen
		if end > len(wire) {
			return nil, dns.ErrShortRead
		}
		if rrtype != dns.TypeOPT {
			if offsets == nil {
				offsets = make([]uint32, 0, total)
			}
			offsets = append(offsets, uint32(next+4))
		}
		off = end
	}
	return offsets, nil
}

// packResponseNoOpt packs m without any OPT records, leaving m untouched.
// Extended RCODE bits (from m.Rcode or the OPT) are stored separately by item,
// so the body message is packed with the low four RCODE bits only.
func packResponseNoOpt(m *dns.Msg) ([]byte, error) {
	if m == nil {
		return nil, errors.New("nil dns msg")
	}
	if m.IsEdns0() == nil && m.Rcode <= 0xF {
		return m.Pack()
	}
	extra := m.Extra
	if m.IsEdns0() != nil {
		extra = make([]dns.RR, 0, len(m.Extra))
		for _, r := range m.Extra {
			if r != nil && r.Header().Rrtype != dns.TypeOPT {
				extra = append(extra, r)
			}
		}
	}
	m2 := *m
	m2.Extra = extra
	m2.Rcode &= 0xF
	return m2.Pack()
}

func findLastOPT(m *dns.Msg) *dns.OPT {
	for i := len(m.Extra) - 1; i >= 0; i-- {
		if opt, ok := m.Extra[i].(*dns.OPT); ok {
			return opt
		}
	}
	return nil
}

func popLastOPT(m *dns.Msg) *dns.OPT {
	for i := len(m.Extra) - 1; i >= 0; i-- {
		if opt, ok := m.Extra[i].(*dns.OPT); ok {
			m.Extra = append(m.Extra[:i], m.Extra[i+1:]...)
			return opt
		}
	}
	return nil
}

func newItemFromMsg(m *dns.Msg, upstreamOpt *dns.OPT, storedTime, expirationTime time.Time) (*item, error) {
	if m == nil {
		return nil, errors.New("nil dns msg")
	}
	if m.Rcode < 0 || m.Rcode > 0xFFF {
		return nil, errors.New("invalid dns rcode")
	}
	wire, err := packResponseNoOpt(m)
	if err != nil {
		return nil, err
	}
	offsets, err := parseTTLOffsets(wire)
	if err != nil {
		return nil, err
	}
	var opt *dns.OPT
	if upstreamOpt != nil {
		opt = dns.Copy(upstreamOpt).(*dns.OPT)
	}
	return &item{
		wire:           wire,
		ttlOffsets:     offsets,
		upperRcode:     byte(m.Rcode >> 4),
		upstreamOpt:    opt,
		storedTime:     storedTime,
		expirationTime: expirationTime,
	}, nil
}

func min[T constraints.Ordered](a, b T) T {
	if a < b {
		return a
	}
	return b
}

// lookupCachedItem looks up msgKey and applies message expiration and lazy
// cache rules. lazyTtl <= 0 disables lazy hits.
func lookupCachedItem(msgKey string, backend *cache.Cache[key, *item], lazyTtl int) (it *item, fixedTTL uint32, lazyHit bool) {
	v, _, ok := backend.Get(key(msgKey))
	if !ok || v == nil {
		return nil, 0, false
	}
	if time.Now().Before(v.expirationTime) {
		return v, 0, false
	}
	if lazyTtl > 0 {
		return v, uint32(lazyTtl), true
	}
	return nil, 0, false
}

// getRespFromCache returns the cached response materialized as a dns.Msg. It
// is a test helper for the pre-wire cache API; the cache plugin itself uses
// lookupCachedItem and keeps the response packed until needed.
// The returned msg includes a copy of the upstream OPT, matching the format
// expected by Context.SetResponse.
func getRespFromCache(msgKey string, backend *cache.Cache[key, *item], lazyCacheEnabled bool, lazyTtl int) (*dns.Msg, bool) {
	enableLazyTtl := 0
	if lazyCacheEnabled {
		enableLazyTtl = lazyTtl
	}
	it, fixedTTL, lazyHit := lookupCachedItem(msgKey, backend, enableLazyTtl)
	if it == nil {
		return nil, false
	}
	id := binary.BigEndian.Uint16(it.wire[0:2])
	m := it.Unpack(id, fixedTTL)
	if m == nil {
		return nil, false
	}
	if it.upstreamOpt != nil {
		m.Extra = append(m.Extra, dns.Copy(it.upstreamOpt))
	}
	return m, lazyHit
}

// saveRespToCache saves r to cache backend. It returns false if r
// should not be cached and was skipped.
func saveRespToCache(msgKey string, r *dns.Msg, upstreamOpt *dns.OPT, backend *cache.Cache[key, *item], lazyCacheTtl int) bool {
	if r == nil || r.Truncated {
		return false
	}

	var msgTtl time.Duration
	var cacheTtl time.Duration
	switch r.Rcode {
	case dns.RcodeNameError:
		msgTtl = time.Second * 30
		cacheTtl = msgTtl
	case dns.RcodeServerFailure:
		msgTtl = time.Second * 5
		cacheTtl = msgTtl
	case dns.RcodeSuccess:
		minTTL := dnsutils.GetMinimalTTL(r)
		if len(r.Answer) == 0 { // Empty answer. Set ttl between 0~300.
			const maxEmtpyAnswerTtl = 300
			msgTtl = time.Duration(min(minTTL, maxEmtpyAnswerTtl)) * time.Second
			cacheTtl = msgTtl
		} else {
			msgTtl = time.Duration(minTTL) * time.Second
			if lazyCacheTtl > 0 {
				cacheTtl = time.Duration(lazyCacheTtl) * time.Second
			} else {
				cacheTtl = msgTtl
			}
		}
	}
	if msgTtl <= 0 || cacheTtl <= 0 {
		return false
	}

	if upstreamOpt == nil {
		upstreamOpt = findLastOPT(r)
	}
	now := time.Now()
	it, err := newItemFromMsg(r, upstreamOpt, now, now.Add(msgTtl))
	if err != nil {
		return false
	}
	backend.Store(key(msgKey), it, now.Add(cacheTtl))
	return true
}
