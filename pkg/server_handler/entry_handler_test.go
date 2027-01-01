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

package server_handler

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/server"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
)

type testPackedResponse struct {
	wire         []byte
	unpacked     *dns.Msg
	appendOK     bool
	appendCalled int
}

func (p *testPackedResponse) Unpack(id uint16, _ uint32) *dns.Msg {
	m := p.unpacked.Copy()
	m.Id = id
	return m
}

func (p *testPackedResponse) WireLen() int {
	return len(p.wire)
}

func (p *testPackedResponse) AppendWire(dst []byte, id uint16, _ uint32, respOpt *dns.OPT) ([]byte, bool) {
	p.appendCalled++
	if !p.appendOK {
		return nil, false
	}
	bodyLen := len(p.wire)
	optLen := 0
	if respOpt != nil {
		optLen = dns.Len(respOpt)
	}
	start := len(dst)
	if cap(dst)-start < bodyLen+optLen {
		return nil, false
	}
	dst = dst[:start+bodyLen+optLen]
	out := dst[start:]
	copy(out, p.wire)
	binary.BigEndian.PutUint16(out[0:2], id)
	if respOpt != nil {
		end, err := dns.PackRR(respOpt, out, bodyLen, nil, false)
		if err != nil || end != bodyLen+optLen {
			return nil, false
		}
		arcount := binary.BigEndian.Uint16(out[10:12])
		binary.BigEndian.PutUint16(out[10:12], arcount+1)
	}
	return dst, true
}

func newTestPackedResponse(t *testing.T, answers int) *testPackedResponse {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion("example.com.", dns.TypeA)
	m.Response = true
	for i := range answers {
		m.Answer = append(m.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
			A:   net.IPv4(192, 0, 2, byte(i+1)).To4(),
		})
	}
	wire, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return &testPackedResponse{wire: wire, unpacked: m, appendOK: true}
}

func newTestQuery(ednsSize uint16) *dns.Msg {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x4242
	if ednsSize != 0 {
		q.SetEdns0(ednsSize, false)
	}
	return q
}

var (
	testUDPPacker = server.PayloadPacker{Msg: pool.PackBuffer, Wire: pool.CopyBuffer}
	testTCPPacker = server.PayloadPacker{Msg: pool.PackTCPBuffer, Wire: pool.PackTCPRawBuffer}
)

func TestEntryHandlerQueryTimeout(t *testing.T) {
	t.Run("custom deadline cancels entry", func(t *testing.T) {
		const timeout = 40 * time.Millisecond
		entryErr := make(chan error, 1)
		h := NewEntryHandler(EntryHandlerOpts{
			QueryTimeout: timeout,
			Entry: sequence.ExecutableFunc(func(ctx context.Context, _ *query_context.Context) error {
				<-ctx.Done()
				entryErr <- ctx.Err()
				return ctx.Err()
			}),
		})
		payload := h.Handle(context.Background(), newTestQuery(0), server.QueryMeta{FromUDP: true}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		m := new(dns.Msg)
		if err := m.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if m.Rcode != dns.RcodeServerFailure {
			t.Fatalf("rcode = %d, want SERVFAIL", m.Rcode)
		}
		select {
		case err := <-entryErr:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("entry error = %v, want DeadlineExceeded", err)
			}
		case <-time.After(time.Second):
			t.Fatal("entry was not canceled by query timeout")
		}
	})

	t.Run("default deadline is doubled", func(t *testing.T) {
		deadline := make(chan time.Duration, 1)
		h := NewEntryHandler(EntryHandlerOpts{
			Entry: sequence.ExecutableFunc(func(ctx context.Context, _ *query_context.Context) error {
				dl, ok := ctx.Deadline()
				if !ok {
					deadline <- 0
					return nil
				}
				deadline <- time.Until(dl)
				return nil
			}),
		})
		payload := h.Handle(context.Background(), newTestQuery(0), server.QueryMeta{FromUDP: true}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		select {
		case d := <-deadline:
			if d < 9*time.Second || d > 10*time.Second {
				t.Fatalf("default deadline in %v, want ~10s", d)
			}
		case <-time.After(time.Second):
			t.Fatal("entry did not observe deadline")
		}
	})
}

func TestEntryHandlerEDNSVersionAndCDBit(t *testing.T) {
	t.Run("unsupported_edns_version_returns_badvers", func(t *testing.T) {
		entryCalled := false
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(context.Context, *query_context.Context) error {
			entryCalled = true
			return nil
		})})
		q := newTestQuery(1232)
		q.IsEdns0().SetVersion(1)
		payload := h.Handle(context.Background(), q, server.QueryMeta{FromUDP: true}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		if entryCalled {
			t.Fatal("entry executed for unsupported EDNS version")
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if resp.Rcode != dns.RcodeBadVers {
			t.Fatalf("rcode = %d, want BADVERS", resp.Rcode)
		}
		if opt := resp.IsEdns0(); opt == nil || opt.Version() != 0 {
			t.Fatalf("response OPT = %v, want version 0", opt)
		}
		if !resp.RecursionAvailable || resp.Id != q.Id {
			t.Fatalf("unexpected response header: id=%#x ra=%v", resp.Id, resp.RecursionAvailable)
		}
	})

	t.Run("preserves_client_cd_bit", func(t *testing.T) {
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			q := qCtx.Q()
			r := new(dns.Msg)
			r.SetReply(q)
			r.RecursionDesired = false
			r.CheckingDisabled = false
			qCtx.SetResponse(r)
			return nil
		})})
		q := newTestQuery(0)
		q.RecursionDesired = true
		q.CheckingDisabled = true
		payload := h.Handle(context.Background(), q, server.QueryMeta{}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if !resp.RecursionDesired {
			t.Fatal("response RD bit was not copied from query")
		}
		if !resp.CheckingDisabled {
			t.Fatal("response CD bit was not copied from query")
		}
	})
}

func TestEntryHandlerPackedResponseFastPath(t *testing.T) {
	t.Run("udp", func(t *testing.T) {
		packed := newTestPackedResponse(t, 2)
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			return nil
		})})

		payload := h.Handle(context.Background(), newTestQuery(1232), server.QueryMeta{FromUDP: true}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		if packed.appendCalled != 1 {
			t.Fatalf("AppendWire calls = %d, want 1", packed.appendCalled)
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if resp.Id != 0x4242 || !resp.Response || !resp.RecursionAvailable {
			t.Fatalf("unexpected header: id=%#x response=%v ra=%v", resp.Id, resp.Response, resp.RecursionAvailable)
		}
		if len(resp.Answer) != 2 {
			t.Fatalf("answers = %d, want 2", len(resp.Answer))
		}
		if opt := resp.IsEdns0(); opt == nil || opt.UDPSize() != 1200 {
			t.Fatalf("response OPT = %v, want default size 1200", opt)
		}
	})

	t.Run("tcp_length_prefix", func(t *testing.T) {
		packed := newTestPackedResponse(t, 1)
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			return nil
		})})

		payload := h.Handle(context.Background(), newTestQuery(0), server.QueryMeta{}, testTCPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		b := *payload
		if len(b) < 2 {
			t.Fatalf("payload too short: %d", len(b))
		}
		if got, want := int(binary.BigEndian.Uint16(b[:2])), len(b)-2; got != want {
			t.Fatalf("length prefix = %d, want %d", got, want)
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(b[2:]); err != nil {
			t.Fatal(err)
		}
		if resp.Id != 0x4242 || !resp.RecursionAvailable {
			t.Fatalf("unexpected header: id=%#x ra=%v", resp.Id, resp.RecursionAvailable)
		}
		if resp.IsEdns0() != nil {
			t.Fatalf("unexpected OPT without client EDNS0: %v", resp.IsEdns0())
		}
	})

	t.Run("packed_response_preserves_cd_bit", func(t *testing.T) {
		packed := newTestPackedResponse(t, 1)
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			return nil
		})})
		q := newTestQuery(0)
		q.RecursionDesired = false
		q.CheckingDisabled = true
		payload := h.Handle(context.Background(), q, server.QueryMeta{}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if resp.RecursionDesired {
			t.Fatal("packed response RD bit was not copied from query")
		}
		if !resp.CheckingDisabled {
			t.Fatal("packed response CD bit was not copied from query")
		}
	})

	t.Run("append_fallback_materializes", func(t *testing.T) {
		packed := newTestPackedResponse(t, 2)
		packed.appendOK = false
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			return nil
		})})

		payload := h.Handle(context.Background(), newTestQuery(0), server.QueryMeta{}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		if packed.appendCalled != 1 {
			t.Fatalf("AppendWire calls = %d, want 1", packed.appendCalled)
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if len(resp.Answer) != 2 || resp.Id != 0x4242 {
			t.Fatalf("fallback response id=%#x answers=%d", resp.Id, len(resp.Answer))
		}
	})

	t.Run("udp_truncation_falls_back", func(t *testing.T) {
		packed := newTestPackedResponse(t, 40)
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			return nil
		})})

		payload := h.Handle(context.Background(), newTestQuery(512), server.QueryMeta{FromUDP: true}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		if packed.appendCalled != 1 {
			t.Fatalf("AppendWire calls = %d, want 1", packed.appendCalled)
		}
		if len(*payload) > 512 {
			t.Fatalf("truncated payload = %d bytes, want <= 512", len(*payload))
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if !resp.Truncated {
			t.Fatal("truncated response must set the TC bit")
		}
	})

	t.Run("materialized_response_uses_slow_path", func(t *testing.T) {
		packed := newTestPackedResponse(t, 1)
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			if qCtx.R() == nil {
				t.Error("R() returned nil")
			}
			return nil
		})})

		payload := h.Handle(context.Background(), newTestQuery(0), server.QueryMeta{}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		if packed.appendCalled != 0 {
			t.Fatalf("AppendWire calls = %d, want 0 after materialization", packed.appendCalled)
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if len(resp.Answer) != 1 || resp.Id != 0x4242 {
			t.Fatalf("fallback response id=%#x answers=%d", resp.Id, len(resp.Answer))
		}
	})

	t.Run("entry_error_returns_servfail", func(t *testing.T) {
		packed := newTestPackedResponse(t, 1)
		h := NewEntryHandler(EntryHandlerOpts{Entry: sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			qCtx.SetPackedResponse(packed, 0, nil)
			return errors.New("boom")
		})})

		payload := h.Handle(context.Background(), newTestQuery(0), server.QueryMeta{}, testUDPPacker)
		if payload == nil {
			t.Fatal("Handle returned nil")
		}
		defer pool.ReleaseBuf(payload)
		if packed.appendCalled != 0 {
			t.Fatalf("AppendWire calls = %d, want 0 on error", packed.appendCalled)
		}
		resp := new(dns.Msg)
		if err := resp.Unpack(*payload); err != nil {
			t.Fatal(err)
		}
		if resp.Rcode != dns.RcodeServerFailure {
			t.Fatalf("rcode = %d, want SERVFAIL", resp.Rcode)
		}
	})
}
