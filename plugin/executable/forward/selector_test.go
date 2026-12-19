package fastforward

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/upstream"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

func newTestQuery() *query_context.Context {
	q := new(dns.Msg)
	q.SetQuestion("example.org.", dns.TypeA)
	q.Id = 0x1234
	return query_context.NewContext(q)
}

func newSelectorForward(algorithm string, parallel int, ws ...*upstreamWrapper) *Forward {
	return &Forward{
		args:         &Args{},
		algorithm:    algorithm,
		parallel:     parallel,
		logger:       zap.NewNop(),
		us:           ws,
		tag2Upstream: make(map[string]*upstreamWrapper),
	}
}

func newSelectorWrapper(tag string, u upstream.Upstream, qps float64, burst int) *upstreamWrapper {
	cfg := UpstreamConfig{Tag: tag, Addr: "udp://127.0.0.1:53", QPS: qps, Burst: burst}
	uw := newWrapper(cfg, "test")
	uw.u = u
	if qps > 0 {
		if burst == 0 {
			burst = 1
		}
		uw.limiter = rate.NewLimiter(rate.Limit(qps), burst)
	}
	return uw
}

func TestForwardSelectSerialOrder(t *testing.T) {
	var mu sync.Mutex
	var calls []int
	record := func(i int, fn func(context.Context, []byte) (*[]byte, error)) *testUpstream {
		return &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
			mu.Lock()
			calls = append(calls, i)
			mu.Unlock()
			return fn(ctx, payload)
		}}
	}
	failFn := func(context.Context, []byte) (*[]byte, error) {
		return nil, errors.New("fail")
	}
	okFn := echoReply(nil)
	f := newSelectorForward(AlgorithmSerial, 0,
		newSelectorWrapper("u0", record(0, failFn), 0, 0),
		newSelectorWrapper("u1", record(1, okFn), 0, 0),
		newSelectorWrapper("u2", record(2, okFn), 0, 0),
	)
	qCtx := newTestQuery()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := f.exchange(ctx, qCtx, f.us)
	if err != nil {
		t.Fatal(err)
	}
	if r == nil || r.Rcode != dns.RcodeSuccess {
		t.Fatalf("r = %v", r)
	}
	if len(calls) != 2 || calls[0] != 0 || calls[1] != 1 {
		t.Fatalf("calls = %v, want [0 1]", calls)
	}
}

func TestForwardSelectParallelConcurrent(t *testing.T) {
	t.Run("concurrent limit and cancel losers", func(t *testing.T) {
		var mu sync.Mutex
		active, maxActive := 0, 0
		started := make(chan struct{}, 3)
		canceled := make(chan struct{}, 3)
		release := make(chan struct{})
		var winner sync.Once
		successFn := echoReply(nil)

		exchange := func(ctx context.Context, payload []byte) (*[]byte, error) {
			mu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			mu.Unlock()
			defer func() {
				mu.Lock()
				active--
				mu.Unlock()
			}()
			started <- struct{}{}
			select {
			case <-ctx.Done():
				canceled <- struct{}{}
				return nil, context.Cause(ctx)
			case <-release:
			}
			won := false
			winner.Do(func() { won = true })
			if won {
				return successFn(ctx, payload)
			}
			<-ctx.Done()
			canceled <- struct{}{}
			return nil, context.Cause(ctx)
		}

		wrappers := make([]*upstreamWrapper, 3)
		for i := range wrappers {
			wrappers[i] = newSelectorWrapper("u", &testUpstream{exchange: exchange}, 0, 0)
		}
		f := newSelectorForward(AlgorithmParallel, 2, wrappers...)
		qCtx := newTestQuery()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		type res struct {
			r   *dns.Msg
			err error
		}
		resCh := make(chan res, 1)
		go func() {
			r, err := f.exchange(ctx, qCtx, f.us)
			resCh <- res{r: r, err: err}
		}()

		for range 2 {
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("expected two attempts to start")
			}
		}
		select {
		case <-started:
			t.Fatal("attempt exceeded parallel concurrency limit")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		select {
		case got := <-resCh:
			if got.err != nil {
				t.Fatal(got.err)
			}
			if got.r == nil || got.r.Rcode != dns.RcodeSuccess {
				t.Fatalf("r = %v", got.r)
			}
		case <-time.After(time.Second):
			t.Fatal("exchange did not return")
		}
		select {
		case <-canceled:
		case <-time.After(time.Second):
			t.Fatal("loser attempt was not canceled")
		}
		mu.Lock()
		max := maxActive
		mu.Unlock()
		if max != 2 {
			t.Fatalf("max active = %d, want 2", max)
		}
	})

	t.Run("refill on retryable response until exhausted", func(t *testing.T) {
		var mu sync.Mutex
		counts := make([]int, 3)
		servfail := echoReply(func(r *dns.Msg) {
			r.Rcode = dns.RcodeServerFailure
		})
		wrappers := make([]*upstreamWrapper, 3)
		for i := range wrappers {
			i := i
			u := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
				mu.Lock()
				counts[i]++
				mu.Unlock()
				return servfail(ctx, payload)
			}}
			wrappers[i] = newSelectorWrapper("u", u, 0, 0)
		}
		f := newSelectorForward(AlgorithmParallel, 2, wrappers...)
		qCtx := newTestQuery()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		r, err := f.exchange(ctx, qCtx, f.us)
		if err != nil {
			t.Fatal(err)
		}
		if r == nil || r.Rcode != dns.RcodeServerFailure {
			t.Fatalf("r = %v", r)
		}
		for i, c := range counts {
			if c != 1 {
				t.Fatalf("upstream %d called %d times, want 1 (counts=%v)", i, c, counts)
			}
		}
	})
}

func TestForwardWeightedSelection(t *testing.T) {
	t.Run("stats ewma and failure penalty", func(t *testing.T) {
		s := new(upstreamStats)
		if s.weight() != 0 {
			t.Fatalf("initial weight = %v", s.weight())
		}
		s.recordSuccess(100 * time.Millisecond)
		if s.latencyEWMA != 100*time.Millisecond || s.successSamples != 1 {
			t.Fatalf("ewma = %v samples = %d", s.latencyEWMA, s.successSamples)
		}
		if math.Abs(s.weight()-10) > 1e-9 {
			t.Fatalf("weight = %v, want 10", s.weight())
		}
		s.recordSuccess(50 * time.Millisecond)
		if s.latencyEWMA != 90*time.Millisecond {
			t.Fatalf("ewma = %v, want 90ms", s.latencyEWMA)
		}
		base := s.weight()
		s.recordFailure()
		if s.failStreak != 1 {
			t.Fatalf("failStreak = %d", s.failStreak)
		}
		if got, want := s.weight(), base/2; math.Abs(got-want) > 1e-9 {
			t.Fatalf("weight after 1 failure = %v, want %v", got, want)
		}
		s.recordFailure()
		if got, want := s.weight(), base/3; math.Abs(got-want) > 1e-9 {
			t.Fatalf("weight after 2 failures = %v, want %v", got, want)
		}
		s.recordSuccess(90 * time.Millisecond)
		if s.failStreak != 0 {
			t.Fatalf("failStreak = %d after success", s.failStreak)
		}
		if got, want := s.weight(), base; math.Abs(got-want) > 1e-9 {
			t.Fatalf("weight after success = %v, want %v", got, want)
		}
	})

	t.Run("pick weighted boundaries and distribution", func(t *testing.T) {
		fast := newSelectorWrapper("fast", nil, 0, 0)
		slow := newSelectorWrapper("slow", nil, 0, 0)
		fast.stats.recordSuccess(10 * time.Millisecond)   // weight 100
		slow.stats.recordSuccess(1000 * time.Millisecond) // weight 1
		cands := []*upstreamWrapper{fast, slow}
		constRnd := func(v float64) func() float64 {
			return func() float64 { return v }
		}
		if got := pickWeighted(cands, constRnd(0)); got != fast {
			t.Fatalf("rnd=0 picked %s", got.name())
		}
		if got := pickWeighted(cands, constRnd(99.0/101)); got != fast {
			t.Fatalf("rnd=99/101 picked %s", got.name())
		}
		if got := pickWeighted(cands, constRnd(100.0/101+1e-9)); got != slow {
			t.Fatalf("rnd just above 100/101 picked %s", got.name())
		}
		if got := pickWeighted(cands, constRnd(1)); got != slow {
			t.Fatalf("rnd=1 picked %s", got.name())
		}

		var fastCount, slowCount int
		for k := range 1000 {
			r := (float64(k) + 0.5) / 1000
			switch pickWeighted(cands, constRnd(r)) {
			case fast:
				fastCount++
			case slow:
				slowCount++
			}
		}
		if fastCount <= 900 || slowCount >= 100 || fastCount+slowCount != 1000 {
			t.Fatalf("fast=%d slow=%d, want fast dominant", fastCount, slowCount)
		}
	})

	t.Run("unknown uses average known weight", func(t *testing.T) {
		k1 := newSelectorWrapper("k1", nil, 0, 0)
		k2 := newSelectorWrapper("k2", nil, 0, 0)
		unk := newSelectorWrapper("unk", nil, 0, 0)
		k1.stats.recordSuccess(100 * time.Millisecond) // weight 10
		k2.stats.recordSuccess(50 * time.Millisecond)  // weight 20
		// unknown weight = average(10, 20) = 15, total = 45
		cands := []*upstreamWrapper{k1, k2, unk}
		constRnd := func(v float64) func() float64 {
			return func() float64 { return v }
		}
		if got := pickWeighted(cands, constRnd(5.0/45)); got != k1 {
			t.Fatalf("picked %s, want k1", got.name())
		}
		if got := pickWeighted(cands, constRnd(29.0/45)); got != k2 {
			t.Fatalf("picked %s, want k2", got.name())
		}
		if got := pickWeighted(cands, constRnd(30.1/45)); got != unk {
			t.Fatalf("picked %s, want unknown", got.name())
		}
	})

	t.Run("all unknown equal probability", func(t *testing.T) {
		u1 := newSelectorWrapper("u1", nil, 0, 0)
		u2 := newSelectorWrapper("u2", nil, 0, 0)
		cands := []*upstreamWrapper{u1, u2}
		if got := pickWeighted(cands, func() float64 { return 0.4 }); got != u1 {
			t.Fatalf("picked %s, want u1", got.name())
		}
		if got := pickWeighted(cands, func() float64 { return 0.6 }); got != u2 {
			t.Fatalf("picked %s, want u2", got.name())
		}
	})

	t.Run("failed source not retried", func(t *testing.T) {
		var mu sync.Mutex
		counts := make([]int, 3)
		failFn := func(context.Context, []byte) (*[]byte, error) {
			return nil, errors.New("fail")
		}
		wrappers := make([]*upstreamWrapper, 3)
		for i := range wrappers {
			i := i
			u := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
				mu.Lock()
				counts[i]++
				mu.Unlock()
				return failFn(ctx, payload)
			}}
			wrappers[i] = newSelectorWrapper("u", u, 0, 0)
		}
		f := newSelectorForward(AlgorithmWeighted, 0, wrappers...)
		qCtx := newTestQuery()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := f.exchange(ctx, qCtx, f.us); err == nil {
			t.Fatal("expected error when all upstreams fail")
		}
		for i, c := range counts {
			if c != 1 {
				t.Fatalf("upstream %d called %d times, want 1", i, c)
			}
		}
	})
}

func TestForwardUpstreamQPS(t *testing.T) {
	t.Run("skips rate limited source", func(t *testing.T) {
		var mu sync.Mutex
		var calls [2]int
		okFn := echoReply(nil)
		makeU := func(i int) upstream.Upstream {
			return &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
				mu.Lock()
				calls[i]++
				mu.Unlock()
				return okFn(ctx, payload)
			}}
		}
		w0 := newSelectorWrapper("u0", makeU(0), 0.001, 1)
		w1 := newSelectorWrapper("u1", makeU(1), 0, 0)
		f := newSelectorForward(AlgorithmSerial, 0, w0, w1)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := f.exchange(ctx, newTestQuery(), f.us); err != nil {
			t.Fatal(err)
		}
		if _, err := f.exchange(ctx, newTestQuery(), f.us); err != nil {
			t.Fatal(err)
		}
		if calls[0] != 1 || calls[1] != 1 {
			t.Fatalf("calls = %v, want [1 1]", calls)
		}
	})

	t.Run("single limited source does not exceed qps", func(t *testing.T) {
		var mu sync.Mutex
		calls := 0
		okFn := echoReply(nil)
		u := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
			mu.Lock()
			calls++
			mu.Unlock()
			return okFn(ctx, payload)
		}}
		w := newSelectorWrapper("u0", u, 0.001, 1)
		f := newSelectorForward(AlgorithmSerial, 0, w)

		ctx1, cancel1 := context.WithTimeout(context.Background(), time.Second)
		defer cancel1()
		if _, err := f.exchange(ctx1, newTestQuery(), f.us); err != nil {
			t.Fatal(err)
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel2()
		if _, err := f.exchange(ctx2, newTestQuery(), f.us); err == nil {
			t.Fatal("expected error for rate limited source")
		}
		mu.Lock()
		got := calls
		mu.Unlock()
		if got != 1 {
			t.Fatalf("upstream calls = %d, want 1", got)
		}
	})

	t.Run("all sources rate limited", func(t *testing.T) {
		okFn := echoReply(nil)
		w0 := newSelectorWrapper("u0", &testUpstream{exchange: okFn}, 0.001, 1)
		w1 := newSelectorWrapper("u1", &testUpstream{exchange: okFn}, 0.001, 1)
		now := time.Now()
		if !w0.limiter.AllowN(now, 1) || !w1.limiter.AllowN(now, 1) {
			t.Fatal("failed to consume initial tokens")
		}
		f := newSelectorForward(AlgorithmSerial, 0, w0, w1)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := f.exchange(ctx, newTestQuery(), f.us)
		if err == nil || err.Error() != "all upstreams are rate limited" {
			t.Fatalf("err = %v, want all upstreams are rate limited", err)
		}
	})
}
