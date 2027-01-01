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
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
)

const cacheKeyVersion = 1

var clientOptScratchPool = sync.Pool{
	New: func() any { return new(dns.OPT) },
}

// getMsgKey builds the cache key for the effective upstream query at this
// cache position. It returns ok=false if the query should not be cached.
//
// The key bytes are written into a pooled buffer that the caller must release
// with pool.ReleaseBuf when done. The returned key aliases that buffer, so it
// must not be retained after release. Returning []byte instead of a string
// avoids a heap allocation on every lookup.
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
func getMsgKey(qCtx *query_context.Context) (key []byte, bufp *[]byte, ok bool) {
	q := qCtx.Q()
	if q == nil || q.Response || q.Opcode != dns.OpcodeQuery || len(q.Question) != 1 {
		return nil, nil, false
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
		return nil, nil, false
	}

	// +1 for PackBuffer's conservative length check (it requires len > msgLen).
	need := 1 + 4 + queryLen + 4 + optMsgLen + 1
	bufp = pool.GetBuf(need)
	buf := *bufp

	queryWire, err := keyQuery.PackBuffer(buf[5:])
	if qOpt != nil {
		qOpt.Hdr.Ttl = qOptTTL
	}
	if err != nil || len(queryWire) == 0 {
		pool.ReleaseBuf(bufp)
		return nil, nil, false
	}
	buf[0] = cacheKeyVersion
	binary.BigEndian.PutUint32(buf[1:], uint32(len(queryWire)))
	offset := 5 + len(queryWire)

	if clientOpt == nil {
		binary.BigEndian.PutUint32(buf[offset:], 0)
		return buf[:offset+4], bufp, true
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

	// Pack a scratch copy of the OPT header so the caller's shared ClientOpt
	// stays read-only and concurrent lazy updates cannot race on its header.
	optScratch := clientOptScratchPool.Get().(*dns.OPT)
	*optScratch = *clientOpt
	optScratch.Hdr.Ttl &= 0x00FFFFFF
	end, err := dns.PackRR(optScratch, buf, optMsgStart+12, nil, false)
	*optScratch = dns.OPT{}
	clientOptScratchPool.Put(optScratch)
	if err != nil {
		pool.ReleaseBuf(bufp)
		return nil, nil, false
	}
	binary.BigEndian.PutUint32(buf[offset:], uint32(end-optMsgStart))
	return buf[:end], bufp, true
}

// item is an immutable cached response. Key bytes, the response wire body
// (without the OPT record), TTL offsets and the upstream OPT RR are stored in
// one data block. The upstream OPT is decoded lazily so common cache hits
// never allocate a dns.OPT.
type item struct {
	// data layout:
	//   key | wire body | ttl offsets (2 bytes each) | upstream OPT RR
	data     []byte
	storedAt int64 // unix nano, 0 means unknown
	msgExp   int64 // unix nano
	optPtr   atomic.Pointer[dns.OPT]

	keyLen     uint32
	wireLen    uint32
	optLen     uint32
	ttlCount   uint16
	upperRcode byte // EDNS extended RCODE bits >> 4, stored outside the OPT

	// referenced is the CLOCK reference bit or the SIEVE visited bit.
	referenced atomic.Bool

	// evictPrev/evictNext and evictState are intrusive eviction metadata
	// protected by the owning store shard lock.
	evictPrev  *item
	evictNext  *item
	evictState uint8
}

var _ query_context.PackedResponse = (*item)(nil)

func (it *item) key() []byte {
	return it.data[:it.keyLen]
}

func (it *item) equalKey(key []byte) bool {
	return bytes.Equal(it.key(), key)
}

func (it *item) wire() []byte {
	start := int(it.keyLen)
	return it.data[start : start+int(it.wireLen)]
}

func (it *item) optBytes() []byte {
	if it.optLen == 0 {
		return nil
	}
	start := int(it.keyLen) + int(it.wireLen) + 2*int(it.ttlCount)
	return it.data[start:]
}

func (it *item) ttlOffset(i int) uint16 {
	base := int(it.keyLen) + int(it.wireLen)
	off := base + 2*i
	return binary.BigEndian.Uint16(it.data[off : off+2])
}

func (it *item) WireLen() int {
	return int(it.wireLen)
}

// UpstreamOpt returns the upstream OPT stored with this item, decoding it on
// first use. The returned OPT and its options are read-only and may be shared.
func (it *item) UpstreamOpt() *dns.OPT {
	if it.optLen == 0 {
		return nil
	}
	if opt := it.optPtr.Load(); opt != nil {
		return opt
	}
	raw := it.optBytes()
	rr, end, err := dns.UnpackRR(raw, 0)
	if err != nil || end != len(raw) {
		return nil
	}
	opt, ok := rr.(*dns.OPT)
	if !ok {
		return nil
	}
	it.optPtr.CompareAndSwap(nil, opt)
	return opt
}

// elapsedTTL returns the number of whole seconds since the response was
// stored, clamped to uint32. Non-positive deltas (clock skew or an unknown
// stored time) leave TTLs unchanged.
func (it *item) elapsedTTL(now int64) uint32 {
	if it.storedAt == 0 || now <= it.storedAt {
		return 0
	}
	secs := (now - it.storedAt) / int64(time.Second)
	if secs <= 0 {
		return 0
	}
	if secs >= int64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(secs)
}

// Unpack materializes the cached response. The returned message does not
// contain the OPT record; callers that need EDNS state must use UpstreamOpt
// (cache hits restore it on the query context).
//
// Unpacking is the slow path: it reparses the wire message. Plugins that only
// test response presence must use Context.HasResponse instead of Context.R.
func (it *item) Unpack(id uint16, fixedTTL uint32) *dns.Msg {
	m := new(dns.Msg)
	if err := m.Unpack(it.wire()); err != nil {
		return nil
	}
	if fixedTTL > 0 {
		dnsutils.SetTTL(m, fixedTTL)
	} else {
		dnsutils.SubtractTTL(m, it.elapsedTTL(time.Now().UnixNano()))
	}
	m.Id = id
	m.Rcode |= int(it.upperRcode) << 4
	return m
}

// AppendWire appends the raw response plus respOpt to dst, patching header ID,
// TTLs, and ARCOUNT. It is the zero-allocation path used by the server handler
// when no plugin needs the dns.Msg representation.
func (it *item) AppendWire(dst []byte, id uint16, fixedTTL uint32, respOpt *dns.OPT) ([]byte, bool) {
	wire := it.wire()
	bodyLen := len(wire)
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
	copy(out, wire)
	binary.BigEndian.PutUint16(out[0:2], id)

	if fixedTTL > 0 {
		for i := 0; i < int(it.ttlCount); i++ {
			off := int(it.ttlOffset(i))
			binary.BigEndian.PutUint32(out[off:off+4], fixedTTL)
		}
	} else {
		elapsed := it.elapsedTTL(time.Now().UnixNano())
		for i := 0; i < int(it.ttlCount); i++ {
			off := int(it.ttlOffset(i))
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

// writeTTLOffsets writes the offsets of the TTL field of every non-OPT RR in a
// packed DNS message into dst as big-endian uint16 values. Keeping these
// offsets lets cache hits decrement TTLs in place without unpacking.
func writeTTLOffsets(wire, dst []byte) (int, error) {
	if len(wire) < 12 {
		return 0, dns.ErrShortRead
	}
	qd := int(binary.BigEndian.Uint16(wire[4:6]))
	an := int(binary.BigEndian.Uint16(wire[6:8]))
	ns := int(binary.BigEndian.Uint16(wire[8:10]))
	ar := int(binary.BigEndian.Uint16(wire[10:12]))

	off := 12
	for range qd {
		next, err := skipWireName(wire, off)
		if err != nil {
			return 0, err
		}
		if next+4 > len(wire) {
			return 0, dns.ErrShortRead
		}
		off = next + 4
	}

	written := 0
	for range an + ns + ar {
		next, err := skipWireName(wire, off)
		if err != nil {
			return written, err
		}
		if next+10 > len(wire) {
			return written, dns.ErrShortRead
		}
		rrtype := binary.BigEndian.Uint16(wire[next : next+2])
		rdlen := int(binary.BigEndian.Uint16(wire[next+8 : next+10]))
		end := next + 10 + rdlen
		if end > len(wire) {
			return written, dns.ErrShortRead
		}
		if rrtype != dns.TypeOPT {
			if written*2+2 > len(dst) {
				return written, errors.New("too many non-OPT records")
			}
			offVal := next + 4
			if offVal > math.MaxUint16 {
				return written, errors.New("TTL offset out of range")
			}
			binary.BigEndian.PutUint16(dst[written*2:], uint16(offVal))
			written++
		}
		off = end
	}
	if written*2 != len(dst) {
		return written, fmt.Errorf("TTL offset count mismatch: got %d, want %d", written, len(dst)/2)
	}
	return written, nil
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

// newItemFromMsg creates an immutable cache item. msgKey is copied into the
// item's data block, so the caller may reuse it immediately.
func newItemFromMsg(msgKey []byte, m *dns.Msg, upstreamOpt *dns.OPT, storedTime, expirationTime time.Time) (*item, error) {
	if m == nil {
		return nil, errors.New("nil dns msg")
	}
	if m.Rcode < 0 || m.Rcode > 0xFFF {
		return nil, errors.New("invalid dns rcode")
	}

	m2 := *m
	if m.IsEdns0() != nil {
		extra := make([]dns.RR, 0, len(m.Extra))
		for _, rr := range m.Extra {
			if rr != nil && rr.Header().Rrtype != dns.TypeOPT {
				extra = append(extra, rr)
			}
		}
		m2.Extra = extra
	}
	m2.Rcode &= 0xF

	ttlCount := len(m2.Answer) + len(m2.Ns) + len(m2.Extra)
	if ttlCount > math.MaxUint16 {
		return nil, errors.New("too many resource records")
	}

	wireBuf := pool.GetBuf(m2.Len() + 1)
	wire, err := m2.PackBuffer(*wireBuf)
	if err != nil {
		pool.ReleaseBuf(wireBuf)
		return nil, err
	}

	optLen := 0
	if upstreamOpt != nil {
		optLen = dns.Len(upstreamOpt)
		if optLen <= 0 || optLen > dns.MaxMsgSize {
			pool.ReleaseBuf(wireBuf)
			return nil, errors.New("invalid upstream OPT length")
		}
	}

	total := len(msgKey) + len(wire) + 2*ttlCount + optLen
	data := make([]byte, total)
	copy(data, msgKey)
	wireOff := len(msgKey)
	copy(data[wireOff:], wire)

	offsetBuf := data[wireOff+len(wire) : wireOff+len(wire)+2*ttlCount]
	if _, err := writeTTLOffsets(wire, offsetBuf); err != nil {
		pool.ReleaseBuf(wireBuf)
		return nil, fmt.Errorf("failed to parse response TTLs: %w", err)
	}

	if upstreamOpt != nil {
		optOff := wireOff + len(wire) + 2*ttlCount
		hdr := upstreamOpt.Hdr
		end, err := dns.PackRR(upstreamOpt, data, optOff, nil, false)
		upstreamOpt.Hdr = hdr
		if err == nil && (end != len(data) || len(data)-optOff < 11 ||
			data[optOff] != 0 ||
			binary.BigEndian.Uint16(data[optOff+1:optOff+3]) != dns.TypeOPT) {
			err = errors.New("invalid upstream OPT record")
		}
		if err != nil {
			pool.ReleaseBuf(wireBuf)
			return nil, fmt.Errorf("failed to pack upstream OPT: %w", err)
		}
	}
	pool.ReleaseBuf(wireBuf)

	it := &item{
		data:       data,
		msgExp:     expirationTime.UnixNano(),
		keyLen:     uint32(len(msgKey)),
		wireLen:    uint32(len(wire)),
		optLen:     uint32(optLen),
		ttlCount:   uint16(ttlCount),
		upperRcode: byte(m.Rcode >> 4),
	}
	if !storedTime.IsZero() {
		it.storedAt = storedTime.UnixNano()
	}
	return it, nil
}

func min[T cmp.Ordered](a, b T) T {
	if a < b {
		return a
	}
	return b
}

// lookupCachedItem looks up msgKey and applies message expiration and lazy
// cache rules. lazyTtl <= 0 disables lazy hits.
func lookupCachedItem(msgKey []byte, backend *store, lazyTtl int, now int64) (it *item, fixedTTL uint32, lazyHit bool) {
	v, ok := backend.get(msgKey, now)
	if !ok || v == nil {
		return nil, 0, false
	}
	if now < v.msgExp {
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
func getRespFromCache(msgKey string, backend *store, lazyCacheEnabled bool, lazyTtl int) (*dns.Msg, bool) {
	enableLazyTtl := 0
	if lazyCacheEnabled {
		enableLazyTtl = lazyTtl
	}
	it, fixedTTL, lazyHit := lookupCachedItem([]byte(msgKey), backend, enableLazyTtl, time.Now().UnixNano())
	if it == nil {
		return nil, false
	}
	wire := it.wire()
	if len(wire) < 2 {
		return nil, false
	}
	id := binary.BigEndian.Uint16(wire[0:2])
	m := it.Unpack(id, fixedTTL)
	if m == nil {
		return nil, false
	}
	if opt := it.UpstreamOpt(); opt != nil {
		m.Extra = append(m.Extra, dns.Copy(opt))
	}
	return m, lazyHit
}

// saveRespToCache saves r to the cache store. It returns false if r should not
// be cached and was skipped.
func saveRespToCache(msgKey []byte, r *dns.Msg, upstreamOpt *dns.OPT, backend *store, lazyCacheTtl int) bool {
	if r == nil || r.Truncated {
		return false
	}

	var msgTtl time.Duration
	switch r.Rcode {
	case dns.RcodeNameError:
		msgTtl = time.Second * 30
	case dns.RcodeServerFailure:
		msgTtl = time.Second * 5
	case dns.RcodeSuccess:
		minTTL := dnsutils.GetMinimalTTL(r)
		if len(r.Answer) == 0 { // Empty answer. Set ttl between 0~300.
			const maxEmptyAnswerTTL = 300
			msgTtl = time.Duration(min(minTTL, maxEmptyAnswerTTL)) * time.Second
		} else {
			if int64(minTTL) > maxCacheTTLSeconds {
				minTTL = uint32(maxCacheTTLSeconds)
			}
			msgTtl = time.Duration(minTTL) * time.Second
		}
	}
	if msgTtl <= 0 {
		return false
	}
	if msgTtl > maxDumpExpiration {
		msgTtl = maxDumpExpiration
	}

	cacheTtl := msgTtl
	if lazyCacheTtl > 0 {
		additional := time.Duration(lazyCacheTtl) * time.Second
		if additional > 0 {
			cacheTtl += additional
		}
		if cacheTtl > maxDumpExpiration {
			cacheTtl = maxDumpExpiration
		}
	}
	if cacheTtl <= 0 {
		return false
	}

	if upstreamOpt == nil {
		upstreamOpt = findLastOPT(r)
	}
	now := time.Now()
	it, err := newItemFromMsg(msgKey, r, upstreamOpt, now, now.Add(msgTtl))
	if err != nil {
		return false
	}
	backend.put(it, now.Add(cacheTtl).UnixNano(), now.UnixNano())
	return true
}
