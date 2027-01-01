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
	"hash/maphash"
	"math/bits"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxStoreShards    = 64
	storeGCBudget     = 1024
	defaultStoreGCInt = 10 * time.Second
)

var keySeed = maphash.MakeSeed()

func hashKey(key []byte) uint64 {
	return maphash.Bytes(keySeed, key)
}

// store is a sharded, fixed-capacity cache of *item entries.
//
// Each shard owns a flat open-addressed index (linear probing with
// backward-shift deletion), so entries live in bounded memory and deletions
// leave no tombstones behind. Items are immutable and own their key, response
// bytes and upstream OPT bytes in a single data block, so a table slot only
// holds a hash, a cache expiration timestamp and an item pointer. Eviction
// order is maintained by the shard's configured evictionPolicy.
type store struct {
	shards    []storeShard
	shardBits uint
	total     atomic.Int64
	kind      evictionKind

	closed      atomic.Bool
	closeNotify chan struct{}
	wg          sync.WaitGroup
}

type storeEntry struct {
	it  *item
	exp int64
}

type storeSlot struct {
	hash uint64
	exp  int64
	it   *item
}

type storeShard struct {
	mu     sync.RWMutex
	shift  uint
	slots  []storeSlot
	live   int
	max    int
	cursor int // incremental GC cursor
	policy evictionPolicy
}

// newStore creates a store bounded to at most maxEntries live entries.
func newStore(maxEntries int, cleanerInterval time.Duration, kind evictionKind) *store {
	if maxEntries < 1 {
		maxEntries = 1
	}
	if cleanerInterval <= 0 {
		cleanerInterval = defaultStoreGCInt
	}

	shardCount := 1
	for shardCount < maxStoreShards && shardCount*2 <= maxEntries {
		shardCount *= 2
	}

	s := &store{
		shards:      make([]storeShard, shardCount),
		shardBits:   uint(bits.TrailingZeros(uint(shardCount))),
		kind:        kind,
		closeNotify: make(chan struct{}),
	}
	base, rem := maxEntries/shardCount, maxEntries%shardCount
	for i := range s.shards {
		max := base
		if i < rem {
			max++
		}
		sd := &s.shards[i]
		sd.max = max
		sd.shift = s.shardBits
		sd.policy = newEvictionPolicy(kind, max)
	}

	s.wg.Add(1)
	go s.gcLoop(cleanerInterval)
	return s
}

func (s *store) shardIndex(hash uint64) int {
	return int(hash & uint64(len(s.shards)-1))
}

func (s *store) get(key []byte, now int64) (*item, bool) {
	hash := hashKey(key)
	sd := &s.shards[s.shardIndex(hash)]

	if s.kind.hitRequiresWriteLock() {
		sd.mu.Lock()
		idx := sd.findLocked(key, hash)
		if idx < 0 {
			sd.mu.Unlock()
			return nil, false
		}
		sl := sd.slots[idx]
		if sl.exp < now {
			sd.mu.Unlock()
			return nil, false
		}
		sd.policy.touch(sl.it, hash)
		sd.mu.Unlock()
		return sl.it, true
	}

	sd.mu.RLock()
	idx := sd.findLocked(key, hash)
	if idx < 0 {
		sd.mu.RUnlock()
		return nil, false
	}
	sl := sd.slots[idx]
	if sl.exp < now {
		sd.mu.RUnlock()
		return nil, false
	}
	it := sl.it
	sd.mu.RUnlock()
	sd.policy.touch(it, hash)
	return it, true
}

// put stores it with cache expiration exp.
func (s *store) put(it *item, exp int64, now int64) {
	key := it.key()
	hash := hashKey(key)
	sd := &s.shards[s.shardIndex(hash)]
	sd.mu.Lock()
	delta := sd.putLocked(it, key, hash, exp, now)
	sd.mu.Unlock()
	if delta != 0 {
		s.total.Add(int64(delta))
	}
}

// expire marks the live entry for key as expired at now so subsequent lookups
// treat it as a miss and the next GC reclaims it. Eviction metadata is left
// untouched; the slot is removed by the policy or GC as usual.
func (s *store) expire(key []byte, now int64) bool {
	hash := hashKey(key)
	sd := &s.shards[s.shardIndex(hash)]
	sd.mu.Lock()
	defer sd.mu.Unlock()
	idx := sd.findLocked(key, hash)
	if idx < 0 || sd.slots[idx].exp <= now {
		return false
	}
	sd.slots[idx].exp = now - 1
	return true
}

func (s *store) Len() int {
	return int(s.total.Load())
}

func (s *store) Flush() {
	var removed int64
	for i := range s.shards {
		sd := &s.shards[i]
		sd.mu.Lock()
		removed += int64(sd.live)
		sd.policy.resetLocked()
		sd.slots = nil
		sd.live = 0
		sd.cursor = 0
		sd.mu.Unlock()
	}
	if removed != 0 {
		s.total.Add(-removed)
	}
}

// snapshot calls fn once per shard with the entries that are not expired at
// now. The slice passed to fn is only valid during that call.
func (s *store) snapshot(now int64, fn func([]storeEntry) error) error {
	var entries []storeEntry
	for i := range s.shards {
		sd := &s.shards[i]
		sd.mu.RLock()
		entries = sd.snapshotLocked(entries[:0], now)
		sd.mu.RUnlock()
		if len(entries) == 0 {
			continue
		}
		if err := fn(entries); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		close(s.closeNotify)
	}
	s.wg.Wait()
	return nil
}

func (s *store) gcLoop(interval time.Duration) {
	defer s.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.closeNotify:
			return
		case now := <-ticker.C:
			s.gc(now.UnixNano())
		}
	}
}

// gc incrementally scans a bounded number of slots per shard.
func (s *store) gc(now int64) {
	var removed int64
	for i := range s.shards {
		removed += int64(s.shards[i].gc(now, storeGCBudget))
	}
	if removed != 0 {
		s.total.Add(-removed)
	}
}

func (s *storeShard) putLocked(it *item, key []byte, hash uint64, exp int64, now int64) int {
	s.initSlotsLocked()
	if idx := s.findLocked(key, hash); idx >= 0 {
		old := s.slots[idx].it
		s.policy.replaceLocked(old, it)
		s.slots[idx].it = it
		s.slots[idx].exp = exp
		return 0
	}

	victim := s.policy.insertLocked(it, hash, s.live >= s.max)
	delta := 0
	if victim != nil {
		if s.removeItemSlotLocked(victim) {
			delta--
		}
	}
	if (s.live+1)*4 > len(s.slots)*3 {
		s.growLocked()
	}
	idx := s.emptySlotLocked(hash)
	s.slots[idx] = storeSlot{hash: hash, exp: exp, it: it}
	s.live++
	delta++
	return delta
}

func (s *storeShard) removeItemSlotLocked(it *item) bool {
	key := it.key()
	hash := hashKey(key)
	idx := s.findLocked(key, hash)
	if idx < 0 {
		return false
	}
	s.removeAtLocked(idx)
	return true
}

func (s *storeShard) initSlotsLocked() {
	if s.slots == nil {
		s.slots = make([]storeSlot, 16)
	}
}

func (s *storeShard) slotIndex(hash uint64) int {
	return int((hash >> s.shift) & uint64(len(s.slots)-1))
}

func (s *storeShard) findLocked(key []byte, hash uint64) int {
	if len(s.slots) == 0 {
		return -1
	}
	mask := len(s.slots) - 1
	idx := s.slotIndex(hash)
	for range s.slots {
		sl := s.slots[idx]
		if sl.it == nil {
			return -1
		}
		if sl.hash == hash && sl.it.equalKey(key) {
			return idx
		}
		idx = (idx + 1) & mask
	}
	return -1
}

func (s *storeShard) emptySlotLocked(hash uint64) int {
	mask := len(s.slots) - 1
	idx := s.slotIndex(hash)
	for range s.slots {
		if s.slots[idx].it == nil {
			return idx
		}
		idx = (idx + 1) & mask
	}
	panic("cache store: full hash table")
}

func (s *storeShard) growLocked() {
	old := s.slots
	s.slots = make([]storeSlot, len(old)*2)
	s.cursor = 0
	mask := len(s.slots) - 1
	for _, sl := range old {
		if sl.it == nil {
			continue
		}
		idx := s.slotIndex(sl.hash)
		for s.slots[idx].it != nil {
			idx = (idx + 1) & mask
		}
		s.slots[idx] = sl
	}
}

// removeAtLocked removes the slot at idx and closes the probe gap by shifting
// subsequent entries backwards.
func (s *storeShard) removeAtLocked(idx int) {
	slots := s.slots
	n := len(slots)
	mask := n - 1
	hole := idx
	for steps := 1; steps < n; steps++ {
		j := (idx + steps) & mask
		sl := slots[j]
		if sl.it == nil {
			break
		}
		home := s.slotIndex(sl.hash)
		if ((hole - home + n) & mask) <= ((j - home + n) & mask) {
			slots[hole] = sl
			hole = j
		}
	}
	slots[hole] = storeSlot{}
	s.live--
}

func (s *storeShard) gc(now int64, budget int) int {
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
		if sl.it != nil && sl.exp < now {
			s.policy.removeLocked(sl.it)
			s.removeAtLocked(idx)
			removed++
		}
	}
	return removed
}

func (s *storeShard) snapshotLocked(dst []storeEntry, now int64) []storeEntry {
	for _, sl := range s.slots {
		if sl.it != nil && !(sl.exp < now) {
			dst = append(dst, storeEntry{it: sl.it, exp: sl.exp})
		}
	}
	return dst
}
