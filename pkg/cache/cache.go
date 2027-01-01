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
	"math/bits"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangge233/mosdns-neo/pkg/utils"
)

const (
	defaultCleanerInterval = time.Second * 10
	maxCacheShards         = 64
	gcSlotsPerShard        = 1024
)

type Key interface {
	comparable
	Sum() uint64
}

type Value interface {
	any
}

// Cache is a bounded, sharded in-memory cache. It is safe for concurrent use.
// Entries live inline in flat open-addressed tables, so each entry costs one
// slot instead of a Go map entry plus a separately allocated element.
type Cache[K Key, V Value] struct {
	shards []cacheShard[K, V]
	total  atomic.Int64

	closed      atomic.Bool
	closeNotify chan struct{}
	wg          sync.WaitGroup
	now         func() int64 // injectable clock for tests
}

type Opts struct {
	Size            int
	CleanerInterval time.Duration
}

func (opts *Opts) init() {
	utils.SetDefaultUnsignNum(&opts.Size, 1024)
	utils.SetDefaultNum(&opts.CleanerInterval, defaultCleanerInterval)
}

type cacheSlot[K Key, V Value] struct {
	hash       uint64
	expiration int64
	key        K
	value      V
	used       bool
}

type cacheShard[K Key, V Value] struct {
	mu     sync.RWMutex
	shift  uint
	slots  []cacheSlot[K, V]
	live   int
	max    int
	cursor int
	clock  int
}

type cacheRangeEntry[K Key, V Value] struct {
	key K
	val V
	exp int64
}

// New initializes a Cache. Size defaults to 1024 and CleanerInterval defaults
// to 10s. A non-positive value selects the default. The cleaner periodically
// discards expired entries.
func New[K Key, V Value](opts Opts) *Cache[K, V] {
	opts.init()
	if opts.Size < 1 {
		opts.Size = 1
	}
	if opts.CleanerInterval <= 0 {
		opts.CleanerInterval = defaultCleanerInterval
	}

	shardCount := 1
	for shardCount < maxCacheShards && shardCount*2 <= opts.Size {
		shardCount *= 2
	}
	shardBits := uint(bits.TrailingZeros(uint(shardCount)))
	c := &Cache[K, V]{
		shards:      make([]cacheShard[K, V], shardCount),
		closeNotify: make(chan struct{}),
		now:         func() int64 { return time.Now().UnixNano() },
	}
	base, rem := opts.Size/shardCount, opts.Size%shardCount
	for i := range c.shards {
		max := base
		if i < rem {
			max++
		}
		c.shards[i].max = max
		c.shards[i].shift = shardBits
	}
	c.wg.Add(1)
	go c.gcLoop(opts.CleanerInterval)
	return c
}

func (c *Cache[K, V]) shardIndex(hash uint64) int {
	return int(hash & uint64(len(c.shards)-1))
}

// Close stops the cleaner and waits for it to exit. Subsequent cache
// operations remain memory-safe but no automatic cleanup runs.
func (c *Cache[K, V]) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		close(c.closeNotify)
	}
	c.wg.Wait()
	return nil
}

// Get returns the value stored under key. Expired entries are reported as
// misses and are reclaimed by the cleaner or by eviction on insert; the read
// path never takes a write lock.
func (c *Cache[K, V]) Get(key K) (v V, expirationTime time.Time, ok bool) {
	now := c.now()
	hash := key.Sum()
	sd := &c.shards[c.shardIndex(hash)]
	sd.mu.RLock()
	idx := sd.findLocked(key, hash)
	if idx < 0 {
		sd.mu.RUnlock()
		return v, time.Time{}, false
	}
	sl := sd.slots[idx]
	sd.mu.RUnlock()
	if sl.expiration < now {
		return v, time.Time{}, false
	}
	return sl.value, time.Unix(0, sl.expiration), true
}

// Range calls f for every entry in the cache. Expired entries that have not
// been reclaimed yet may still be visited. If f returns an error, Range stops
// and returns it.
func (c *Cache[K, V]) Range(f func(key K, v V, expirationTime time.Time) error) error {
	var entries []cacheRangeEntry[K, V]
	for i := range c.shards {
		sd := &c.shards[i]
		sd.mu.RLock()
		entries = entries[:0]
		for _, sl := range sd.slots {
			if sl.used {
				entries = append(entries, cacheRangeEntry[K, V]{key: sl.key, val: sl.value, exp: sl.expiration})
			}
		}
		sd.mu.RUnlock()
		for _, e := range entries {
			if err := f(e.key, e.val, time.Unix(0, e.exp)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Store stores this kv in cache. If expirationTime is before time.Now(),
// Store is a no-op.
func (c *Cache[K, V]) Store(key K, v V, expirationTime time.Time) {
	nowNano := c.now()
	if expirationTime.IsZero() || expirationTime.UnixNano() < nowNano {
		return
	}
	hash := key.Sum()
	sd := &c.shards[c.shardIndex(hash)]
	sd.mu.Lock()
	delta := sd.putLocked(key, v, hash, expirationTime.UnixNano(), nowNano)
	sd.mu.Unlock()
	if delta != 0 {
		c.total.Add(int64(delta))
	}
}

// Delete removes the entry for key if present. It is a no-op for missing keys.
func (c *Cache[K, V]) Delete(key K) {
	hash := key.Sum()
	sd := &c.shards[c.shardIndex(hash)]
	sd.mu.Lock()
	defer sd.mu.Unlock()
	idx := sd.findLocked(key, hash)
	if idx < 0 {
		return
	}
	sd.removeAtLocked(idx)
	c.total.Add(-1)
}

// Len returns the current number of stored entries, including expired entries
// awaiting cleanup.
func (c *Cache[K, V]) Len() int {
	return int(c.total.Load())
}

// Flush removes all entries.
func (c *Cache[K, V]) Flush() {
	var removed int64
	for i := range c.shards {
		sd := &c.shards[i]
		sd.mu.Lock()
		removed += int64(sd.live)
		sd.slots = nil
		sd.live = 0
		sd.cursor = 0
		sd.clock = 0
		sd.mu.Unlock()
	}
	if removed != 0 {
		c.total.Add(-removed)
	}
}

func (c *Cache[K, V]) gcLoop(interval time.Duration) {
	defer c.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.closeNotify:
			return
		case now := <-ticker.C:
			c.gc(now)
		}
	}
}

func (c *Cache[K, V]) gc(now time.Time) {
	nowNano := now.UnixNano()
	var removed int64
	for i := range c.shards {
		removed += int64(c.shards[i].gc(nowNano, gcSlotsPerShard))
	}
	if removed != 0 {
		c.total.Add(-removed)
	}
}

func (s *cacheShard[K, V]) putLocked(key K, val V, hash uint64, exp int64, now int64) int {
	s.initSlotsLocked()
	if idx := s.findLocked(key, hash); idx >= 0 {
		s.slots[idx].value = val
		s.slots[idx].expiration = exp
		return 0
	}

	delta := 0
	if s.live >= s.max {
		if s.evictLocked(now) {
			delta--
		}
	}
	if (s.live+1)*4 > len(s.slots)*3 {
		s.growLocked()
	}
	idx := s.emptySlotLocked(hash)
	s.slots[idx] = cacheSlot[K, V]{hash: hash, expiration: exp, key: key, value: val, used: true}
	s.live++
	delta++
	return delta
}

func (s *cacheShard[K, V]) initSlotsLocked() {
	if s.slots == nil {
		s.slots = make([]cacheSlot[K, V], 16)
	}
}

func (s *cacheShard[K, V]) slotIndex(hash uint64) int {
	return int((hash >> s.shift) & uint64(len(s.slots)-1))
}

func (s *cacheShard[K, V]) findLocked(key K, hash uint64) int {
	if len(s.slots) == 0 {
		return -1
	}
	mask := len(s.slots) - 1
	idx := s.slotIndex(hash)
	for range s.slots {
		sl := s.slots[idx]
		if !sl.used {
			return -1
		}
		if sl.hash == hash && sl.key == key {
			return idx
		}
		idx = (idx + 1) & mask
	}
	return -1
}

func (s *cacheShard[K, V]) emptySlotLocked(hash uint64) int {
	mask := len(s.slots) - 1
	idx := s.slotIndex(hash)
	for range s.slots {
		if !s.slots[idx].used {
			return idx
		}
		idx = (idx + 1) & mask
	}
	panic("cache: full hash table")
}

func (s *cacheShard[K, V]) growLocked() {
	old := s.slots
	s.slots = make([]cacheSlot[K, V], len(old)*2)
	s.cursor = 0
	s.clock = 0
	mask := len(s.slots) - 1
	for _, sl := range old {
		if !sl.used {
			continue
		}
		idx := s.slotIndex(sl.hash)
		for s.slots[idx].used {
			idx = (idx + 1) & mask
		}
		s.slots[idx] = sl
	}
}

// removeAtLocked removes the slot at idx and closes the probe gap by shifting
// subsequent entries backwards.
func (s *cacheShard[K, V]) removeAtLocked(idx int) {
	slots := s.slots
	n := len(slots)
	mask := n - 1
	hole := idx
	for steps := 1; steps < n; steps++ {
		j := (idx + steps) & mask
		sl := slots[j]
		if !sl.used {
			break
		}
		home := s.slotIndex(sl.hash)
		if ((hole - home + n) & mask) <= ((j - home + n) & mask) {
			slots[hole] = sl
			hole = j
		}
	}
	slots[hole] = cacheSlot[K, V]{}
	s.live--
}

func (s *cacheShard[K, V]) evictLocked(now int64) bool {
	if s.live == 0 || len(s.slots) == 0 {
		return false
	}
	n := len(s.slots)
	samples := 32
	if samples > n {
		samples = n
	}
	for i := 0; i < samples; i++ {
		idx := s.clock
		s.clock = (s.clock + 1) & (n - 1)
		sl := s.slots[idx]
		if sl.used && sl.expiration < now {
			s.removeAtLocked(idx)
			return true
		}
	}
	for i := 0; i < n; i++ {
		idx := s.clock
		s.clock = (s.clock + 1) & (n - 1)
		if s.slots[idx].used {
			s.removeAtLocked(idx)
			return true
		}
	}
	return false
}

func (s *cacheShard[K, V]) gc(nowNano int64, budget int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.slots)
	if n == 0 {
		return 0
	}
	if budget > n {
		budget = n
	}
	removed := 0
	for i := 0; i < budget; i++ {
		idx := s.cursor
		s.cursor = (s.cursor + 1) & (n - 1)
		sl := s.slots[idx]
		if sl.used && sl.expiration < nowNano {
			s.removeAtLocked(idx)
			removed++
		}
	}
	return removed
}
