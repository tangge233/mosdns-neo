package fallback

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
)

func TestFallbackAlwaysStandbyPrefersSuccessfulPrimary(t *testing.T) {
	primaryStarted := make(chan struct{})
	releasePrimary := make(chan struct{})
	secondaryDone := make(chan struct{})

	respond := func(ip string) sequence.Executable {
		return sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
			r := new(dns.Msg)
			r.SetReply(qCtx.Q())
			r.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: qCtx.QQuestion().Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP(ip).To4(),
			}}
			qCtx.SetResponse(r)
			return nil
		})
	}

	primary := sequence.ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
		close(primaryStarted)
		select {
		case <-releasePrimary:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		return respond("192.0.2.1").Exec(ctx, qCtx)
	})
	secondary := sequence.ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
		err := respond("198.51.100.1").Exec(ctx, qCtx)
		close(secondaryDone)
		return err
	})

	f := &fallback{
		logger:               zap.NewNop(),
		primary:              primary,
		secondary:            secondary,
		fastFallbackDuration: time.Hour,
		alwaysStandby:        true,
	}
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	qCtx := query_context.NewContext(q)

	done := make(chan error, 1)
	go func() {
		done <- f.Exec(context.Background(), qCtx)
	}()

	<-primaryStarted
	<-secondaryDone
	close(releasePrimary)

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fallback did not finish")
	}
	r := qCtx.R()
	if r == nil || len(r.Answer) != 1 {
		t.Fatalf("response = %v, want one answer", r)
	}
	if got := r.Answer[0].(*dns.A).A.String(); got != "192.0.2.1" {
		t.Fatalf("answer = %s, want primary 192.0.2.1", got)
	}
}

func TestFallbackPreservesWinningBranchContext(t *testing.T) {
	subnet := &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
		Address: net.IPv4(192, 0, 2, 0),
	}
	withContext := sequence.ExecutableFunc(func(_ context.Context, qCtx *query_context.Context) error {
		qCtx.QOpt().Option = append(qCtx.QOpt().Option, &dns.EDNS0_SUBNET{
			Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
			Address: net.IPv4(192, 0, 2, 0),
		})
		if opt := qCtx.RespOpt(); opt != nil {
			ack := *subnet
			ack.SourceScope = 24
			opt.Option = append(opt.Option, &ack)
		}
		r := new(dns.Msg)
		r.SetReply(qCtx.Q())
		qCtx.SetResponse(r)
		return nil
	})
	noResponse := sequence.ExecutableFunc(func(context.Context, *query_context.Context) error {
		return nil
	})

	for _, tc := range []struct {
		name      string
		primary   sequence.Executable
		secondary sequence.Executable
	}{
		{"primary wins", withContext, noResponse},
		{"secondary wins", noResponse, withContext},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fallback{
				logger:               zap.NewNop(),
				primary:              tc.primary,
				secondary:            tc.secondary,
				fastFallbackDuration: 10 * time.Millisecond,
			}
			q := new(dns.Msg)
			q.SetQuestion("example.org.", dns.TypeA)
			q.SetEdns0(1232, false)
			qCtx := query_context.NewContext(q)

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := f.Exec(ctx, qCtx); err != nil {
				t.Fatal(err)
			}
			if qCtx.R() == nil {
				t.Fatal("missing response")
			}
			if opts := qCtx.QOpt().Option; len(opts) != 1 {
				t.Fatalf("winning query EDNS options = %v, want ECS preserved", opts)
			}
			if opt := qCtx.RespOpt(); opt == nil || len(opt.Option) != 1 {
				t.Fatalf("winning response OPT = %v, want ECS ack preserved", opt)
			}
		})
	}
}
