package fallback

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/IrineSistiana/mosdns/v5/pkg/query_context"
	"github.com/IrineSistiana/mosdns/v5/plugin/executable/sequence"
	"github.com/miekg/dns"
	"go.uber.org/zap"
)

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
