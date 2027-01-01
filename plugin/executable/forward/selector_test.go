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
	f := &Forward{
		args: &Args{},
		selection: selectionConfig{
			algorithm:         algorithm,
			parallel:          parallel,
			learningRate:      defaultLearningRate,
			concurrentWhenLow: defaultConcurrentWhenLow,
			lowWeightRatio:    defaultLowWeightRatio,
		},
		logger:       zap.NewNop(),
		us:           ws,
		tag2Upstream: make(map[string]*upstreamWrapper),
	}
	f.initMetrics()
	return f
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
	t.Run("stats ewma", func(t *testing.T) {
		const alpha = 0.2
		s := new(upstreamStats)

		s.recordSuccess(100*time.Millisecond, alpha)
		snap := s.snapshot()
		if snap.rtt != 100*time.Millisecond || snap.successRate != 1 || snap.outcomes != 1 {
			t.Fatalf("after first success = %+v", snap)
		}

		s.recordSuccess(50*time.Millisecond, alpha)
		snap = s.snapshot()
		if snap.rtt != 90*time.Millisecond || snap.successRate != 1 || snap.outcomes != 2 {
			t.Fatalf("after second success = %+v", snap)
		}

		s.recordFailure(alpha)
		snap = s.snapshot()
		if snap.rtt != 90*time.Millisecond || math.Abs(snap.successRate-0.8) > 1e-9 || snap.outcomes != 3 {
			t.Fatalf("after first failure = %+v", snap)
		}

		s.recordFailure(alpha)
		snap = s.snapshot()
		if snap.rtt != 90*time.Millisecond || math.Abs(snap.successRate-0.64) > 1e-9 || snap.outcomes != 4 {
			t.Fatalf("after second failure = %+v", snap)
		}

		s.recordSuccess(90*time.Millisecond, alpha)
		snap = s.snapshot()
		if snap.rtt != 90*time.Millisecond || math.Abs(snap.successRate-0.712) > 1e-9 || snap.outcomes != 5 {
			t.Fatalf("after recovery success = %+v", snap)
		}

		// First recorded outcome failure uses the initial prior 1.0.
		f := new(upstreamStats)
		f.recordFailure(alpha)
		snap = f.snapshot()
		if snap.rtt != 0 || math.Abs(snap.successRate-0.8) > 1e-9 || snap.outcomes != 1 {
			t.Fatalf("first failure = %+v", snap)
		}
	})

	t.Run("candidate weights", func(t *testing.T) {
		fast := newSelectorWrapper("fast", nil, 0, 0)
		slow := newSelectorWrapper("slow", nil, 0, 0)
		unknown := newSelectorWrapper("unknown", nil, 0, 0)
		failed := newSelectorWrapper("failed", nil, 0, 0)
		flaky := newSelectorWrapper("flaky", nil, 0, 0)

		fast.stats.recordSuccess(10*time.Millisecond, defaultLearningRate)
		slow.stats.recordSuccess(1000*time.Millisecond, defaultLearningRate)
		failed.stats.recordFailure(1) // successRate 0 -> clamped to minSuccessWeight
		flaky.stats.recordSuccess(10*time.Millisecond, defaultLearningRate)
		flaky.stats.recordFailure(defaultLearningRate) // successRate 0.8

		cands := []*upstreamWrapper{fast, slow, unknown, failed, flaky}
		check := func(name string, kind weightedKind, want []float64) {
			t.Helper()
			got := candidateWeights(cands, kind)
			if len(got) != len(want) {
				t.Fatalf("%s: len = %d, want %d", name, len(got), len(want))
			}
			for i := range want {
				if math.Abs(got[i]-want[i]) > 1e-9 {
					t.Fatalf("%s: got[%d] = %v, want %v (all=%v)", name, i, got[i], want[i], got)
				}
			}
		}
		check("rtt", weightByRTT, []float64{1, 0.01, 1, 1, 1})
		check("success rate", weightBySuccessRate, []float64{1, 1, 1, 0.01, 0.8})
		check("smart", weightBySmart, []float64{1, 0.01, 1, 0.01, 0.8})
	})

	t.Run("pick weighted index boundaries and distribution", func(t *testing.T) {
		weights := []float64{100, 1}
		constRnd := func(v float64) func() float64 {
			return func() float64 { return v }
		}
		if got := pickWeightedIndex(weights, constRnd(0)); got != 0 {
			t.Fatalf("rnd=0 picked %d", got)
		}
		if got := pickWeightedIndex(weights, constRnd(-0.5)); got != 0 {
			t.Fatalf("rnd=-0.5 picked %d", got)
		}
		if got := pickWeightedIndex(weights, constRnd(99.0/101)); got != 0 {
			t.Fatalf("rnd=99/101 picked %d", got)
		}
		if got := pickWeightedIndex(weights, constRnd(100.0/101+1e-9)); got != 1 {
			t.Fatalf("rnd just above 100/101 picked %d", got)
		}
		if got := pickWeightedIndex(weights, constRnd(1)); got != 1 {
			t.Fatalf("rnd=1 picked %d", got)
		}
		if got := pickWeightedIndex([]float64{0, 0}, constRnd(0.5)); got != 0 {
			t.Fatalf("zero total picked %d", got)
		}

		var fastCount, slowCount int
		for k := range 1000 {
			r := (float64(k) + 0.5) / 1000
			switch pickWeightedIndex(weights, constRnd(r)) {
			case 0:
				fastCount++
			case 1:
				slowCount++
			}
		}
		if fastCount <= 900 || slowCount >= 100 || fastCount+slowCount != 1000 {
			t.Fatalf("fast=%d slow=%d, want fast dominant", fastCount, slowCount)
		}
	})

	t.Run("all unknown equal weights", func(t *testing.T) {
		u1 := newSelectorWrapper("u1", nil, 0, 0)
		u2 := newSelectorWrapper("u2", nil, 0, 0)
		weights := candidateWeights([]*upstreamWrapper{u1, u2}, weightBySmart)
		if weights[0] != 1 || weights[1] != 1 {
			t.Fatalf("weights = %v, want [1 1]", weights)
		}
		if got := pickWeightedIndex(weights, func() float64 { return 0.4 }); got != 0 {
			t.Fatalf("picked %d, want 0", got)
		}
		if got := pickWeightedIndex(weights, func() float64 { return 0.6 }); got != 1 {
			t.Fatalf("picked %d, want 1", got)
		}
	})

	t.Run("hedge extras highest weights", func(t *testing.T) {
		st := &exchangeState{f: &Forward{selection: selectionConfig{
			concurrentWhenLow: 2,
			lowWeightRatio:    0.5,
		}}}
		weights := []float64{0.1, 0.4, 0.9, 0.4, 0.9}
		got := st.hedgeExtras(weights, 0)
		if len(got) != 2 || got[0] != 2 || got[1] != 4 {
			t.Fatalf("extras = %v, want [2 4]", got)
		}
		st.f.selection.concurrentWhenLow = 1
		if got := st.hedgeExtras(weights, 0); len(got) != 1 || got[0] != 2 {
			t.Fatalf("extras = %v, want [2]", got)
		}
		st.f.selection.concurrentWhenLow = 2
		if got := st.hedgeExtras([]float64{0.6, 0.9, 0.9}, 0); got != nil {
			t.Fatalf("extras = %v, want nil above ratio", got)
		}
		st.f.selection.concurrentWhenLow = 0
		if got := st.hedgeExtras(weights, 0); got != nil {
			t.Fatalf("extras = %v, want nil when disabled", got)
		}
	})

	hedgeSetups := []struct {
		name      string
		algorithm string
		initStats func(slow, fast *upstreamWrapper)
	}{
		{
			name:      "rtt_weighted",
			algorithm: AlgorithmRTTWeighted,
			initStats: func(slow, fast *upstreamWrapper) {
				slow.stats.recordSuccess(1000*time.Millisecond, defaultLearningRate)
				fast.stats.recordSuccess(10*time.Millisecond, defaultLearningRate)
			},
		},
		{
			name:      "success_rate_weighted",
			algorithm: AlgorithmSuccessRateWeighted,
			initStats: func(slow, fast *upstreamWrapper) {
				slow.stats.recordFailure(1) // weight clamped to 0.01; fast unknown weight 1
			},
		},
		{
			name:      "smart_weighted",
			algorithm: AlgorithmSmartWeighted,
			initStats: func(slow, fast *upstreamWrapper) {
				slow.stats.recordSuccess(1000*time.Millisecond, defaultLearningRate)
				fast.stats.recordSuccess(10*time.Millisecond, defaultLearningRate)
			},
		},
	}
	for _, tt := range hedgeSetups {
		t.Run("hedge low weight "+tt.name, func(t *testing.T) {
			started := make(chan string, 2)
			canceled := make(chan string, 2)
			releaseFast := make(chan struct{})
			slowU := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
				started <- "slow"
				<-ctx.Done()
				canceled <- "slow"
				return nil, context.Cause(ctx)
			}}
			fastU := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
				started <- "fast"
				select {
				case <-releaseFast:
				case <-ctx.Done():
					canceled <- "fast"
					return nil, context.Cause(ctx)
				}
				return echoReply(nil)(ctx, payload)
			}}
			slow := newSelectorWrapper("slow", slowU, 0, 0)
			fast := newSelectorWrapper("fast", fastU, 0, 0)
			tt.initStats(slow, fast)
			f := newSelectorForward(tt.algorithm, 0, slow, fast)
			f.rnd = func() float64 { return 0 }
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

			seen := make(map[string]bool, 2)
			for range 2 {
				select {
				case s := <-started:
					seen[s] = true
				case <-time.After(time.Second):
					t.Fatalf("expected both upstreams to start, got %v", seen)
				}
			}
			if !seen["slow"] || !seen["fast"] {
				t.Fatalf("started = %v, want slow and fast", seen)
			}
			close(releaseFast)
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
			case s := <-canceled:
				if s != "slow" {
					t.Fatalf("canceled = %s, want slow", s)
				}
			case <-time.After(time.Second):
				t.Fatal("slow attempt was not canceled")
			}
		})
	}

	t.Run("no hedge when concurrent_when_low is 0", func(t *testing.T) {
		testWeightedNoHedge(t, AlgorithmRTTWeighted, func(f *Forward) {
			f.selection.concurrentWhenLow = 0
		}, func(primary, other *upstreamWrapper) {
			primary.stats.recordSuccess(1000*time.Millisecond, defaultLearningRate)
			other.stats.recordSuccess(10*time.Millisecond, defaultLearningRate)
		})
	})

	t.Run("no hedge when primary weight above ratio", func(t *testing.T) {
		testWeightedNoHedge(t, AlgorithmSmartWeighted, nil, func(primary, other *upstreamWrapper) {
			primary.stats.recordSuccess(100*time.Millisecond, defaultLearningRate)
			other.stats.recordSuccess(100*time.Millisecond, defaultLearningRate)
		})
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
		f := newSelectorForward(AlgorithmRTTWeighted, 0, wrappers...)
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

func testWeightedNoHedge(t *testing.T, algorithm string, configure func(*Forward), initStats func(primary, other *upstreamWrapper)) {
	t.Helper()
	started := make(chan string, 2)
	releasePrimary := make(chan struct{})
	primaryU := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
		started <- "primary"
		select {
		case <-releasePrimary:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
		return echoReply(nil)(ctx, payload)
	}}
	otherU := &testUpstream{exchange: func(ctx context.Context, payload []byte) (*[]byte, error) {
		started <- "other"
		return echoReply(nil)(ctx, payload)
	}}
	primary := newSelectorWrapper("primary", primaryU, 0, 0)
	other := newSelectorWrapper("other", otherU, 0, 0)
	initStats(primary, other)
	f := newSelectorForward(algorithm, 0, primary, other)
	f.rnd = func() float64 { return 0 }
	if configure != nil {
		configure(f)
	}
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

	select {
	case s := <-started:
		if s != "primary" {
			t.Fatalf("started = %s, want primary", s)
		}
	case <-time.After(time.Second):
		t.Fatal("primary did not start")
	}
	select {
	case s := <-started:
		t.Fatalf("unexpected extra launch: %s", s)
	case <-time.After(50 * time.Millisecond):
	}
	close(releasePrimary)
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
