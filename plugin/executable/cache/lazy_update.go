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

package cache

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/utils"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"go.uber.org/zap"
)

const (
	defaultLazyUpdateTimeout    = time.Second * 10
	defaultLazyUpdateQPS        = 20.0
	defaultLazyUpdateConcurrent = 16
	defaultLazyRetryInterval    = 30 // seconds
	defaultLazyMaxRetry         = 3
	maxLazyMaxRetry             = 100
	expiredMsgTtl               = 5
	maxConcurrentLazyUpdates    = 64
	lazyCooldownSize            = 16384
	maxLazyUpdateRetryInterval  = 3600 // seconds
	maxLazyFailureStateTTL      = 24 * time.Hour
)

// lazyKey is the bounded failure-state table key for background refreshes.
type lazyKey string

func (k lazyKey) Sum() uint64 {
	return hashKey([]byte(k))
}

// lazyFailureState tracks consecutive failed background refreshes for a key.
// cooldownUntil is Unix nanoseconds; attempts persists across cooldown windows
// until a refresh succeeds or the cache slot is expired.
type lazyFailureState struct {
	attempts      int
	cooldownUntil int64
}

type lazyMetrics struct {
	updateTotal    prometheus.Counter
	updateErrTotal prometheus.Counter
	exhaustedTotal prometheus.Counter
	skippedTotal   *prometheus.CounterVec
}

func newLazyMetrics(lb map[string]string) lazyMetrics {
	return lazyMetrics{
		updateTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "lazy_update_total",
			Help:        "The total number of background cache refreshes started",
			ConstLabels: lb,
		}),
		updateErrTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "lazy_update_err_total",
			Help:        "The total number of failed background cache refreshes",
			ConstLabels: lb,
		}),
		exhaustedTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "lazy_update_exhausted_total",
			Help:        "The total number of cache slots expired after repeated background refresh failures",
			ConstLabels: lb,
		}),
		skippedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "lazy_update_skipped_total",
			Help:        "The total number of background refreshes skipped by reason",
			ConstLabels: lb,
		}, []string{"reason"}),
	}
}

func (m lazyMetrics) collectors() []prometheus.Collector {
	return []prometheus.Collector{m.updateTotal, m.updateErrTotal, m.exhaustedTotal, m.skippedTotal}
}

func initLazyArgs(a *Args) {
	if a.LazyUpdateQPS == nil {
		v := defaultLazyUpdateQPS
		a.LazyUpdateQPS = &v
	}
	utils.SetDefaultUnsignNum(&a.LazyUpdateConcurrent, defaultLazyUpdateConcurrent)
	utils.SetDefaultUnsignNum(&a.LazyRetryInterval, defaultLazyRetryInterval)
	utils.SetDefaultUnsignNum(&a.LazyMaxRetry, defaultLazyMaxRetry)
}

func validateLazyArgs(a *Args) error {
	qps := 0.0
	if a.LazyUpdateQPS != nil {
		qps = *a.LazyUpdateQPS
	}
	if math.IsNaN(qps) || math.IsInf(qps, 0) || qps < 0 {
		return fmt.Errorf("invalid lazy_update_qps %v: must be >= 0", qps)
	}
	if a.LazyUpdateConcurrent < 1 || a.LazyUpdateConcurrent > maxConcurrentLazyUpdates {
		return fmt.Errorf("invalid lazy_update_concurrent %d: must be in [1, %d]", a.LazyUpdateConcurrent, maxConcurrentLazyUpdates)
	}
	if a.LazyRetryInterval < 1 || a.LazyRetryInterval > maxLazyUpdateRetryInterval {
		return fmt.Errorf("invalid lazy_update_retry_interval %d: must be in [1, %d]", a.LazyRetryInterval, maxLazyUpdateRetryInterval)
	}
	if a.LazyMaxRetry < 1 || a.LazyMaxRetry > maxLazyMaxRetry {
		return fmt.Errorf("invalid lazy_max_retry %d: must be in [1, %d]", a.LazyMaxRetry, maxLazyMaxRetry)
	}
	return nil
}

// beginLazyUpdate starts a tracked background refresh for inflightKey.
// Refreshes are deduplicated per key, rate-limited, bounded in concurrency and
// suppressed for keys whose previous refresh failed within the cooldown window.
// skipLazyUpdate records a skipped background refresh with its reason and
// reports false for callers.
func (c *Cache) skipLazyUpdate(reason string) bool {
	c.lazyMetrics.skippedTotal.WithLabelValues(reason).Inc()
	return false
}

func (c *Cache) lazyInflightLen() float64 {
	c.lazyMu.Lock()
	defer c.lazyMu.Unlock()
	return float64(len(c.lazyInflight))
}

func (c *Cache) beginLazyUpdate(inflightKey string) bool {
	if c.lazyUpdateDisabled {
		return c.skipLazyUpdate("disabled")
	}
	if state, _, ok := c.lazyCooldown.Get(lazyKey(inflightKey)); ok && time.Now().UnixNano() < state.cooldownUntil {
		return c.skipLazyUpdate("cooldown")
	}
	c.lazyMu.Lock()
	defer c.lazyMu.Unlock()
	if c.lazyClosing {
		return c.skipLazyUpdate("closing")
	}
	if _, exists := c.lazyInflight[inflightKey]; exists {
		return c.skipLazyUpdate("inflight")
	}
	if len(c.lazyInflight) >= c.lazyMaxConcurrent {
		return c.skipLazyUpdate("concurrency")
	}
	if !c.lazyLimiter.Allow() {
		return c.skipLazyUpdate("rate_limit")
	}
	c.lazyInflight[inflightKey] = struct{}{}
	c.lazyWG.Add(1)
	return true
}

func (c *Cache) endLazyUpdate(inflightKey string) {
	c.lazyMu.Lock()
	delete(c.lazyInflight, inflightKey)
	c.lazyMu.Unlock()
	c.lazyWG.Done()
}

func (c *Cache) doLazyUpdate(msgKey []byte, qCtx *query_context.Context, next sequence.ChainWalker) bool {
	inflightKey := string(msgKey)
	if !c.beginLazyUpdate(inflightKey) {
		return false
	}
	c.lazyMetrics.updateTotal.Inc()

	keyCopy := append([]byte(nil), msgKey...)
	qCtxCopy := qCtx.Copy()
	go func() {
		defer c.endLazyUpdate(inflightKey)

		c.logger.Debug("start lazy cache update", qCtxCopy.InfoField())
		parent := c.lazyCtx
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithTimeout(parent, c.lazyTimeout)
		defer cancel()
		ctx = query_context.WithQuerySource(ctx, query_context.QuerySourceLazy)

		err := next.ExecNext(ctx, qCtxCopy)
		r := qCtxCopy.R()
		if err != nil || r == nil {
			if err == nil {
				err = errors.New("lazy cache update returned no response")
			}
			c.recordLazyFailure(inflightKey, keyCopy, qCtxCopy, err)
			return
		}

		c.lazyCooldown.Delete(lazyKey(inflightKey))
		if saveRespToCache(keyCopy, r, qCtxCopy.UpstreamOpt(), c.backend, c.args.LazyCacheTTL) {
			c.updatedKey.Add(1)
		}
		c.logger.Debug("lazy cache updated", qCtxCopy.InfoField())
	}()
	return true
}

// recordLazyFailure applies failure cooldown and consecutive retry accounting
// for a background refresh. Once lazy_max_retry is reached, the cache slot is
// expired so the next query goes upstream through the normal foreground path.
func (c *Cache) recordLazyFailure(inflightKey string, key []byte, qCtx *query_context.Context, err error) {
	c.lazyMetrics.updateErrTotal.Inc()
	c.logger.Warn("failed to update lazy cache", qCtx.InfoField(), zap.Error(err))

	now := time.Now()
	state := lazyFailureState{attempts: 1, cooldownUntil: now.Add(c.lazyRetryInterval).UnixNano()}
	if prev, _, ok := c.lazyCooldown.Get(lazyKey(inflightKey)); ok {
		state.attempts = prev.attempts + 1
	}
	c.lazyCooldown.Store(lazyKey(inflightKey), state, now.Add(c.lazyFailureStateTTL()))

	if state.attempts >= c.lazyMaxRetry {
		c.backend.expire(key, now.UnixNano())
		c.lazyMetrics.exhaustedTotal.Inc()
		c.logger.Warn("lazy cache retries exhausted, expiring entry", qCtx.InfoField(), zap.Int("attempts", state.attempts))
	}
}

// lazyFailureStateTTL keeps the consecutive failure counter alive across
// cooldown windows for the remaining lazy retention of the cached entry.
func (c *Cache) lazyFailureStateTTL() time.Duration {
	ttl := time.Duration(c.args.LazyCacheTTL)*time.Second + c.lazyRetryInterval
	if ttl > maxLazyFailureStateTTL {
		ttl = maxLazyFailureStateTTL
	}
	return ttl
}

func (c *Cache) stopLazy() {
	c.lazyMu.Lock()
	c.lazyClosing = true
	c.lazyMu.Unlock()
	close(c.closeNotify)
	if c.lazyCancel != nil {
		c.lazyCancel()
	}
	_ = c.lazyCooldown.Close()
}
