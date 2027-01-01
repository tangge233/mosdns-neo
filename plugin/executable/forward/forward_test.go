package fastforward

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/upstream"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

type testUpstream struct {
	exchange func(ctx context.Context, q []byte) (*[]byte, error)
}

func (u *testUpstream) ExchangeContext(ctx context.Context, q []byte) (*[]byte, error) {
	return u.exchange(ctx, q)
}

func (u *testUpstream) Close() error { return nil }

func echoReply(mutate func(*dns.Msg)) func(context.Context, []byte) (*[]byte, error) {
	return func(ctx context.Context, payload []byte) (*[]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := new(dns.Msg)
		if err := q.Unpack(payload); err != nil {
			return nil, err
		}
		r := new(dns.Msg)
		r.SetReply(q)
		if mutate != nil {
			mutate(r)
		}
		return pool.PackBuffer(r)
	}
}

func newTestForward(us ...upstream.Upstream) *Forward {
	f := &Forward{
		args: &Args{},
		selection: selectionConfig{
			algorithm:    AlgorithmRandom,
			learningRate: defaultLearningRate,
		},
		logger:       zap.NewNop(),
		tag2Upstream: make(map[string]*upstreamWrapper),
	}
	for i, u := range us {
		cfg := UpstreamConfig{Tag: fmt.Sprintf("u%d", i), Addr: fmt.Sprintf("udp://127.0.0.1:%d", i)}
		uw := newWrapper(cfg, "test")
		uw.u = u
		f.us = append(f.us, uw)
	}
	return f
}

func TestForwardQueryTimeoutCancelsSlowUpstream(t *testing.T) {
	canceled := make(chan struct{})
	slow := &testUpstream{exchange: func(ctx context.Context, _ []byte) (*[]byte, error) {
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}}
	f := newTestForward(slow)
	f.queryTimeout = 40 * time.Millisecond

	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	qCtx := query_context.NewContext(q)
	done := make(chan error, 1)
	go func() {
		_, err := f.exchange(context.Background(), qCtx, f.us)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error when upstream exceeds queryTimeout")
		}
	case <-time.After(time.Second):
		t.Fatal("exchange did not honor queryTimeout")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("upstream context was not canceled")
	}
}

func TestForwardQueryTimeoutRateLimitDeadline(t *testing.T) {
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	qCtx := query_context.NewContext(q)
	f := newTestForward(&testUpstream{exchange: echoReply(nil)})
	f.queryTimeout = 30 * time.Millisecond
	f.us[0].limiter = rate.NewLimiter(0, 0)

	done := make(chan error, 1)
	go func() {
		_, err := f.exchange(context.Background(), qCtx, f.us)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), errAllUpstreamsRateLimited) {
			t.Fatalf("error = %v, want %q", err, errAllUpstreamsRateLimited)
		}
	case <-time.After(time.Second):
		t.Fatal("exchange waited past queryTimeout while rate limited")
	}
}

func TestValidateResponse(t *testing.T) {
	q := new(dns.Msg)
	q.SetQuestion("MiXeD.example.", dns.TypeA)
	q.Id = 0x4242
	question := q.Question[0]

	for name, mutate := range map[string]struct {
		mutate func(*dns.Msg)
		wantOK bool
	}{
		"valid":            {func(*dns.Msg) {}, true},
		"case insensitive": {func(r *dns.Msg) { r.Question[0].Name = "mixed.EXAMPLE." }, true},
		"QR unset":         {func(r *dns.Msg) { r.Response = false }, false},
		"wrong ID":         {func(r *dns.Msg) { r.Id++ }, false},
		"wrong opcode":     {func(r *dns.Msg) { r.Opcode = dns.OpcodeNotify }, false},
		"no question":      {func(r *dns.Msg) { r.Question = nil }, false},
		"extra question":   {func(r *dns.Msg) { r.Question = append(r.Question, r.Question[0]) }, false},
		"wrong qname":      {func(r *dns.Msg) { r.Question[0].Name = "other.example." }, false},
		"wrong qtype":      {func(r *dns.Msg) { r.Question[0].Qtype = dns.TypeAAAA }, false},
		"wrong qclass":     {func(r *dns.Msg) { r.Question[0].Qclass = dns.ClassCHAOS }, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := new(dns.Msg)
			r.SetReply(q)
			mutate.mutate(r)
			err := validateResponse(r, q.Opcode, question, q.Id)
			if mutate.wantOK && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !mutate.wantOK && err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	if err := validateResponse(nil, q.Opcode, question, q.Id); err == nil {
		t.Fatal("expected error for nil response")
	}
}

func TestForwardExchangeIsolatesFailingUpstream(t *testing.T) {
	healthy := &testUpstream{exchange: echoReply(func(r *dns.Msg) {
		r.Answer = []dns.RR{&dns.A{
			Hdr: dns.RR_Header{Name: "example.org.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
			A:   []byte{192, 0, 2, 1},
		}}
	})}
	failing := &testUpstream{exchange: func(context.Context, []byte) (*[]byte, error) {
		return nil, errors.New("no route to host")
	}}
	invalid := &testUpstream{exchange: echoReply(func(r *dns.Msg) {
		r.Response = false
	})}

	for name, f := range map[string]*Forward{
		"error isolated":   newTestForward(failing, healthy),
		"invalid isolated": newTestForward(invalid, healthy),
	} {
		t.Run(name, func(t *testing.T) {
			q := new(dns.Msg)
			q.SetQuestion("example.org.", dns.TypeA)
			q.Id = 0x1234
			qCtx := query_context.NewContext(q)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			r, err := f.exchange(ctx, qCtx, f.us)
			if err != nil {
				t.Fatal(err)
			}
			if r.Rcode != dns.RcodeSuccess {
				t.Fatalf("rcode = %d", r.Rcode)
			}
		})
	}
}

func TestForwardExchangeAllInvalid(t *testing.T) {
	invalid := &testUpstream{exchange: echoReply(func(r *dns.Msg) {
		r.Response = false
	})}
	f := newTestForward(invalid)
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	qCtx := query_context.NewContext(q)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := f.exchange(ctx, qCtx, f.us); err == nil {
		t.Fatal("expected error when all upstream responses are invalid")
	}
}

func TestForwardExchangePropagatesContextCancel(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	slow := &testUpstream{exchange: func(ctx context.Context, _ []byte) (*[]byte, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return nil, context.Cause(ctx)
	}}
	f := newTestForward(slow)
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	qCtx := query_context.NewContext(q)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.exchange(ctx, qCtx, f.us)
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancellation error")
		}
	case <-time.After(time.Second):
		t.Fatal("exchange did not return after context cancellation")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("upstream context was not canceled")
	}
}
