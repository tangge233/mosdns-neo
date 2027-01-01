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

package fastforward

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"go.uber.org/zap"
)

const errAllUpstreamsRateLimitedMsg = "all upstreams are rate limited"

var errAllUpstreamsRateLimited = errors.New(errAllUpstreamsRateLimitedMsg)

type attemptResult struct {
	r   *dns.Msg
	err error
}

type exchangeState struct {
	f            *Forward
	callerCtx    context.Context
	ctx          context.Context
	question     dns.Question
	opcode       int
	wantID       uint16
	uqid         uint32
	payload      *[]byte
	resCh        chan attemptResult
	wg           sync.WaitGroup
	lastResp     *dns.Msg
	waitDeadline time.Time
}

func shuffleUpstreams(us []*upstreamWrapper) {
	for i := len(us) - 1; i > 0; i-- {
		j := rand.IntN(i + 1)
		us[i], us[j] = us[j], us[i]
	}
}

func waitDelay(u *upstreamWrapper, now time.Time) time.Duration {
	lim := u.limiter
	if lim == nil {
		return 0
	}
	tokens := lim.TokensAt(now)
	if tokens >= 1 {
		return 0
	}
	limit := float64(lim.Limit())
	if limit <= 0 {
		return -1
	}
	ns := (1 - tokens) / limit * float64(time.Second)
	if ns >= float64(math.MaxInt64) {
		return time.Duration(math.MaxInt64)
	}
	delay := time.Duration(math.Ceil(ns))
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	return delay
}

func tryAcquire(u *upstreamWrapper, now time.Time) bool {
	if u.limiter == nil {
		return true
	}
	return u.limiter.AllowN(now, 1)
}

// nextWaitDelay reports whether any untried candidate is currently available
// and the smallest positive wait delay among the rate-limited untried ones.
func nextWaitDelay(candidates []*upstreamWrapper, untried []bool) (delay time.Duration, available, anyUntried bool) {
	now := time.Now()
	for i, u := range candidates {
		if !untried[i] {
			continue
		}
		anyUntried = true
		d := waitDelay(u, now)
		if d == 0 {
			return 0, true, true
		}
		if d > 0 && (delay == 0 || d < delay) {
			delay = d
		}
	}
	return delay, false, anyUntried
}

func (st *exchangeState) waitForLimit(candidates []*upstreamWrapper, untried []bool) error {
	if err := st.callerCtx.Err(); err != nil {
		return context.Cause(st.callerCtx)
	}
	delay, available, anyUntried := nextWaitDelay(candidates, untried)
	if available || !anyUntried {
		return nil
	}
	if delay <= 0 {
		return errAllUpstreamsRateLimited
	}
	now := time.Now()
	deadline := st.waitDeadline
	if cd, ok := st.callerCtx.Deadline(); ok && cd.Before(deadline) {
		deadline = cd
	}
	if now.Add(delay).After(deadline) {
		return errAllUpstreamsRateLimited
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-st.callerCtx.Done():
		return context.Cause(st.callerCtx)
	}
}

func (st *exchangeState) acceptResult(ar attemptResult) (*dns.Msg, bool) {
	if ar.err == nil && ar.r != nil {
		if ar.r.Rcode == dns.RcodeSuccess || ar.r.Rcode == dns.RcodeNameError {
			return ar.r, true
		}
		st.lastResp = ar.r
		return nil, false
	}
	if ar.r != nil {
		st.lastResp = ar.r
	}
	return nil, false
}

func (st *exchangeState) finalResult() (*dns.Msg, error) {
	if st.lastResp != nil {
		return st.lastResp, nil
	}
	return nil, errors.New("all upstream servers failed")
}

// attemptErrorReason classifies a failed attempt for metrics. It returns an
// empty string when the attempt did not fail.
func attemptErrorReason(err error, invalidResp bool, callerCtx context.Context, canceledByCaller bool) string {
	if err == nil {
		return ""
	}
	if invalidResp {
		return "invalid_response"
	}
	if canceledByCaller {
		if errors.Is(callerCtx.Err(), context.DeadlineExceeded) {
			return "caller_timeout"
		}
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "transport"
}

func (st *exchangeState) launch(u *upstreamWrapper) {
	qc := copyPayload(st.payload)
	st.wg.Add(1)
	go func() {
		defer st.wg.Done()
		defer pool.ReleaseBuf(qc)

		start := time.Now()
		upstreamCtx, cancel := context.WithTimeout(st.ctx, st.f.timeout())
		defer cancel()

		var r *dns.Msg
		var err error
		invalidResp := false
		respPayload, retErr := u.ExchangeContext(upstreamCtx, *qc)
		if respPayload != nil {
			defer pool.ReleaseBuf(respPayload)
		}
		if retErr != nil {
			err = retErr
		} else if respPayload == nil {
			err = errors.New("upstream returned nil response")
			invalidResp = true
		} else {
			r = new(dns.Msg)
			err = r.Unpack(*respPayload)
			if err == nil {
				err = validateResponse(r, st.opcode, st.question, st.wantID)
			}
			if err != nil {
				r = nil
				invalidResp = true
			}
		}
		elapsed := time.Since(start)

		canceledByCaller := err != nil &&
			(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) &&
			(st.ctx.Err() != nil || st.callerCtx.Err() != nil)
		u.recordAttempt(query_context.QuerySourceFromContext(st.callerCtx), elapsed, attemptErrorReason(err, invalidResp, st.callerCtx, canceledByCaller))
		if !canceledByCaller {
			switch {
			case err != nil:
				u.stats.recordFailure(st.f.selection.learningRate)
				st.f.logger.Warn(
					"upstream error",
					zap.Uint32("uqid", st.uqid),
					zap.String("qname", st.question.Name),
					zap.Uint16("qclass", st.question.Qclass),
					zap.Uint16("qtype", st.question.Qtype),
					zap.String("upstream", u.name()),
					zap.Error(err),
				)
			case r != nil && (r.Rcode == dns.RcodeSuccess || r.Rcode == dns.RcodeNameError):
				u.stats.recordSuccess(elapsed, st.f.selection.learningRate)
			default:
				u.stats.recordFailure(st.f.selection.learningRate)
			}
		}

		select {
		case st.resCh <- attemptResult{r: r, err: err}:
		case <-st.ctx.Done():
		}
	}()
}

func (st *exchangeState) runSerial(candidates []*upstreamWrapper) (*dns.Msg, error) {
	untried := make([]bool, len(candidates))
	for i := range untried {
		untried[i] = true
	}
	remaining := len(candidates)

	for {
		if st.callerCtx.Err() != nil {
			return nil, context.Cause(st.callerCtx)
		}
		if remaining == 0 {
			return st.finalResult()
		}

		now := time.Now()
		picked := -1
		for i, u := range candidates {
			if !untried[i] {
				continue
			}
			if waitDelay(u, now) != 0 {
				continue
			}
			if !tryAcquire(u, now) {
				now = time.Now()
				continue
			}
			picked = i
			break
		}
		if picked < 0 {
			if err := st.waitForLimit(candidates, untried); err != nil {
				return nil, err
			}
			continue
		}

		u := candidates[picked]
		untried[picked] = false
		remaining--
		st.launch(u)

		if st.callerCtx.Err() != nil {
			return nil, context.Cause(st.callerCtx)
		}
		select {
		case <-st.callerCtx.Done():
			return nil, context.Cause(st.callerCtx)
		case ar := <-st.resCh:
			if r, ok := st.acceptResult(ar); ok {
				return r, nil
			}
		}
	}
}

type weightedKind int

const (
	weightByRTT weightedKind = iota
	weightBySuccessRate
	weightBySmart
)

// minSuccessWeight keeps a previously failed upstream selectable so it can recover.
const minSuccessWeight = 0.01

// candidateWeights computes selection weights in (0,1] for each candidate.
// Unknown RTT and unknown success rate are treated optimistically as 1.
func candidateWeights(candidates []*upstreamWrapper, kind weightedKind) []float64 {
	snapshots := make([]statsSnapshot, len(candidates))
	var minRTT time.Duration
	for i, u := range candidates {
		s := u.stats.snapshot()
		snapshots[i] = s
		if s.rtt > 0 && (minRTT == 0 || s.rtt < minRTT) {
			minRTT = s.rtt
		}
	}
	weights := make([]float64, len(candidates))
	for i, s := range snapshots {
		latency := 1.0
		if s.rtt > 0 && minRTT > 0 {
			latency = float64(minRTT) / float64(s.rtt)
		}
		success := 1.0
		if s.outcomes > 0 {
			success = s.successRate
			if success < minSuccessWeight {
				success = minSuccessWeight
			}
		}
		switch kind {
		case weightByRTT:
			weights[i] = latency
		case weightBySuccessRate:
			weights[i] = success
		case weightBySmart:
			weights[i] = latency * success
		}
	}
	return weights
}

func pickWeightedIndex(weights []float64, rnd func() float64) int {
	if rnd == nil {
		rnd = rand.Float64
	}
	var total float64
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return 0
	}
	x := rnd() * total
	if x < 0 {
		x = 0
	}
	for i, w := range weights {
		x -= w
		if x < 0 {
			return i
		}
	}
	return len(weights) - 1
}

// hedgeExtras returns up to the configured number of highest-weight candidates
// (excluding primary) when primary's weight is low relative to the best
// available candidate. Ties keep candidate order.
func (st *exchangeState) hedgeExtras(weights []float64, primary int) []int {
	count := st.f.selection.concurrentWhenLow
	if count <= 0 || len(weights) <= 1 {
		return nil
	}
	var maxWeight float64
	for _, w := range weights {
		if w > maxWeight {
			maxWeight = w
		}
	}
	if weights[primary] > st.f.selection.lowWeightRatio*maxWeight {
		return nil
	}
	order := make([]int, 0, len(weights)-1)
	for i := range weights {
		if i != primary {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		return weights[order[a]] > weights[order[b]]
	})
	if len(order) > count {
		order = order[:count]
	}
	return order
}

func (st *exchangeState) runWeighted(candidates []*upstreamWrapper, kind weightedKind) (*dns.Msg, error) {
	untried := make([]bool, len(candidates))
	for i := range untried {
		untried[i] = true
	}
	remaining := len(candidates)
	inFlight := 0
	availableIdx := make([]int, 0, len(candidates))
	availableUs := make([]*upstreamWrapper, 0, len(candidates))

	for {
		if st.callerCtx.Err() != nil {
			return nil, context.Cause(st.callerCtx)
		}
		if inFlight == 0 && remaining == 0 {
			return st.finalResult()
		}

		if inFlight == 0 {
			now := time.Now()
			availableIdx = availableIdx[:0]
			availableUs = availableUs[:0]
			for i, u := range candidates {
				if untried[i] && waitDelay(u, now) == 0 {
					availableIdx = append(availableIdx, i)
					availableUs = append(availableUs, u)
				}
			}
			if len(availableIdx) == 0 {
				if err := st.waitForLimit(candidates, untried); err != nil {
					return nil, err
				}
				continue
			}

			weights := candidateWeights(availableUs, kind)
			primary := pickWeightedIndex(weights, st.f.rnd)
			if !tryAcquire(availableUs[primary], now) {
				continue
			}
			launchAt := func(pos int) {
				idx := availableIdx[pos]
				untried[idx] = false
				remaining--
				inFlight++
				st.launch(availableUs[pos])
			}
			launchAt(primary)
			for _, pos := range st.hedgeExtras(weights, primary) {
				if tryAcquire(availableUs[pos], now) {
					availableUs[pos].hedgeTotal.Inc()
					launchAt(pos)
				}
			}
		}

		if st.callerCtx.Err() != nil {
			return nil, context.Cause(st.callerCtx)
		}
		select {
		case <-st.callerCtx.Done():
			return nil, context.Cause(st.callerCtx)
		case ar := <-st.resCh:
			inFlight--
			if r, ok := st.acceptResult(ar); ok {
				return r, nil
			}
		}
	}
}

func (st *exchangeState) runParallel(candidates []*upstreamWrapper) (*dns.Msg, error) {
	untried := make([]bool, len(candidates))
	for i := range untried {
		untried[i] = true
	}
	remaining := len(candidates)
	limit := st.f.selection.parallel
	if limit <= 0 {
		limit = defaultParallelConcurrent
	}
	if limit > len(candidates) {
		limit = len(candidates)
	}
	inFlight := 0

	for {
		if st.callerCtx.Err() != nil {
			return nil, context.Cause(st.callerCtx)
		}

		for inFlight < limit && remaining > 0 {
			started := false
			now := time.Now()
			for i, u := range candidates {
				if !untried[i] {
					continue
				}
				if waitDelay(u, now) != 0 {
					continue
				}
				if !tryAcquire(u, now) {
					now = time.Now()
					continue
				}
				untried[i] = false
				remaining--
				inFlight++
				st.launch(u)
				started = true
				break
			}
			if !started {
				break
			}
		}

		if inFlight == 0 {
			if remaining == 0 {
				return st.finalResult()
			}
			if err := st.waitForLimit(candidates, untried); err != nil {
				return nil, err
			}
			continue
		}

		var timer *time.Timer
		var timerC <-chan time.Time
		if remaining > 0 {
			if delay, available, anyUntried := nextWaitDelay(candidates, untried); anyUntried && !available && delay > 0 {
				timer = time.NewTimer(delay)
				timerC = timer.C
			}
		}

		select {
		case <-st.callerCtx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil, context.Cause(st.callerCtx)
		case <-timerC:
			if timer != nil {
				timer.Stop()
			}
		case ar := <-st.resCh:
			if timer != nil {
				timer.Stop()
			}
			inFlight--
			if r, ok := st.acceptResult(ar); ok {
				return r, nil
			}
		}
	}
}
