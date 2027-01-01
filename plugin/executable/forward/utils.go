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
	"math"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/upstream"
	"golang.org/x/time/rate"
)

// latencyBuckets covers both fast upstreams and the default 10s query budget.
var latencyBuckets = []float64{1, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000, 15000}

type upstreamWrapper struct {
	u               upstream.Upstream
	cfg             UpstreamConfig
	limiter         *rate.Limiter // nil = unlimited
	stats           *upstreamStats
	queryTotal      *prometheus.CounterVec
	errTotal        *prometheus.CounterVec
	thread          prometheus.Gauge
	responseLatency *prometheus.HistogramVec
	hedgeTotal      prometheus.Counter
	rttGauge        prometheus.GaugeFunc
	successGauge    prometheus.GaugeFunc

	connOpened prometheus.Counter
	connClosed prometheus.Counter
}

func (uw *upstreamWrapper) OnEvent(typ upstream.Event) {
	switch typ {
	case upstream.EventConnOpen:
		uw.connOpened.Inc()
	case upstream.EventConnClose:
		uw.connClosed.Inc()
	}
}

// newWrapper inits all metrics.
// Note: upstreamWrapper.u still needs to be set.
func newWrapper(cfg UpstreamConfig, pluginTag string) *upstreamWrapper {
	lb := map[string]string{"upstream": cfg.Tag, "tag": pluginTag}
	uw := &upstreamWrapper{
		cfg:   cfg,
		stats: new(upstreamStats),
		queryTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "query_total",
			Help:        "The total number of attempts processed by this upstream by source",
			ConstLabels: lb,
		}, []string{"source"}),
		errTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "err_total",
			Help:        "The total number of failed attempts by source and reason",
			ConstLabels: lb,
		}, []string{"source", "reason"}),
		thread: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "thread",
			Help:        "The number of threads (queries) that are currently being processed",
			ConstLabels: lb,
		}),
		responseLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:        "response_latency_millisecond",
			Help:        "The attempt latency in millisecond by source and outcome",
			Buckets:     latencyBuckets,
			ConstLabels: lb,
		}, []string{"source", "outcome"}),
		hedgeTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "hedge_total",
			Help:        "The total number of extra hedge attempts launched by weighted selection",
			ConstLabels: lb,
		}),

		connOpened: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "conn_opened_total",
			Help:        "The total number of connections that are opened",
			ConstLabels: lb,
		}),
		connClosed: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "conn_closed_total",
			Help:        "The total number of connections that are closed",
			ConstLabels: lb,
		}),
	}
	uw.rttGauge = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "upstream_rtt_millisecond",
		Help:        "The EWMA success RTT used by weighted selection in millisecond, 0 means no sample yet",
		ConstLabels: lb,
	}, func() float64 {
		return float64(uw.stats.snapshot().rtt) / float64(time.Millisecond)
	})
	uw.successGauge = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "upstream_success_rate",
		Help:        "The EWMA success rate used by weighted selection, 0 means no sample yet",
		ConstLabels: lb,
	}, func() float64 {
		s := uw.stats.snapshot()
		if s.outcomes == 0 {
			return 0
		}
		return s.successRate
	})
	return uw
}

func (uw *upstreamWrapper) registerMetricsTo(r prometheus.Registerer) error {
	for _, collector := range [...]prometheus.Collector{
		uw.queryTotal,
		uw.errTotal,
		uw.thread,
		uw.responseLatency,
		uw.hedgeTotal,
		uw.rttGauge,
		uw.successGauge,
		uw.connOpened,
		uw.connClosed,
	} {
		if err := r.Register(collector); err != nil {
			return err
		}
	}
	return nil
}

// name returns upstream tag if it was set in the config.
// Otherwise, it returns upstream address.
func (uw *upstreamWrapper) name() string {
	if t := uw.cfg.Tag; len(t) > 0 {
		return uw.cfg.Tag
	}
	return uw.cfg.Addr
}

func (uw *upstreamWrapper) ExchangeContext(ctx context.Context, m []byte) (*[]byte, error) {
	uw.thread.Inc()
	r, err := uw.u.ExchangeContext(ctx, m)
	uw.thread.Dec()
	return r, err
}

func (uw *upstreamWrapper) recordAttempt(source query_context.QuerySource, elapsed time.Duration, reason string) {
	src := string(source)
	if src == "" {
		src = string(query_context.QuerySourceForeground)
	}
	outcome := "ok"
	if reason != "" {
		outcome = "error"
	}
	uw.queryTotal.WithLabelValues(src).Inc()
	uw.responseLatency.WithLabelValues(src, outcome).Observe(float64(elapsed.Milliseconds()))
	if reason != "" {
		uw.errTotal.WithLabelValues(src, reason).Inc()
	}
}

func (uw *upstreamWrapper) Close() error {
	return uw.u.Close()
}

func copyPayload(b *[]byte) *[]byte {
	bc := pool.GetBuf(len(*b))
	copy(*bc, *b)
	return bc
}

// upstreamStats 保存单个 upstream 的内存统计，进程重启后重置。
type upstreamStats struct {
	mu          sync.Mutex
	rttEWMA     time.Duration // 0 = 尚无成功样本
	successRate float64       // EWMA 成功概率，(0,1]
	outcomes    uint64        // 已记录的成功+失败次数
}

type statsSnapshot struct {
	rtt         time.Duration
	successRate float64
	outcomes    uint64
}

func (s *upstreamStats) snapshot() statsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return statsSnapshot{rtt: s.rttEWMA, successRate: s.successRate, outcomes: s.outcomes}
}

func (s *upstreamStats) recordSuccess(sample time.Duration, alpha float64) {
	if sample < time.Nanosecond {
		sample = time.Nanosecond
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rttEWMA == 0 {
		s.rttEWMA = sample
	} else {
		ewma := time.Duration(math.Round(alpha*float64(sample) + (1-alpha)*float64(s.rttEWMA)))
		if ewma < time.Nanosecond {
			ewma = time.Nanosecond
		}
		s.rttEWMA = ewma
	}
	if s.outcomes == 0 {
		s.successRate = 1
	} else {
		s.successRate = alpha + (1-alpha)*s.successRate
	}
	s.outcomes++
}

func (s *upstreamStats) recordFailure(alpha float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := 1.0
	if s.outcomes != 0 {
		old = s.successRate
	}
	s.successRate = (1 - alpha) * old
	s.outcomes++
}
