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
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"
)

var testEvictionKinds = []evictionKind{evictionClock, evictionSieve, evictionWTinyLFU}

func testItem(key string) *item {
	b := []byte(key)
	return &item{data: b, keyLen: uint32(len(b))}
}

func TestStoreExpire(t *testing.T) {
	for _, kind := range testEvictionKinds {
		t.Run(fmt.Sprintf("kind-%d", kind), func(t *testing.T) {
			s := newStore(1024, 0, kind)
			defer s.Close()
			now := time.Now().UnixNano()
			key := []byte("expire-me")
			it := testItem("expire-me")
			s.put(it, now+int64(time.Hour), now)
			if _, ok := s.get(key, now); !ok {
				t.Fatal("entry not found before expire")
			}
			if !s.expire(key, now) {
				t.Fatal("expire returned false for live entry")
			}
			if _, ok := s.get(key, now+1); ok {
				t.Fatal("expired entry still returned by get")
			}
			if s.expire(key, now+1) {
				t.Fatal("expire returned true for already expired entry")
			}
			if s.expire([]byte("missing"), now) {
				t.Fatal("expire returned true for missing entry")
			}
			snapCount := 0
			if err := s.snapshot(now+1, func(entries []storeEntry) error {
				snapCount += len(entries)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if snapCount != 0 {
				t.Fatalf("snapshot returned %d entries, want 0 after expire", snapCount)
			}
			if got := s.Len(); got != 1 {
				t.Fatalf("Len() = %d, want 1 (reclaimed by GC)", got)
			}
		})
	}
}

func TestStoreShardBackwardShift(t *testing.T) {
	s := &storeShard{max: 12, policy: newSievePolicy()}
	now := int64(100)

	// Hashes 0,16,32,48,64 all map to home slot 0 in a 16-slot table.
	hashes := []uint64{0, 16, 32, 48, 64}
	for _, h := range hashes {
		it := testItem(fmt.Sprintf("k%d", h))
		s.putLocked(it, it.key(), h, now+100, now)
	}
	if s.live != len(hashes) {
		t.Fatalf("live = %d, want %d", s.live, len(hashes))
	}

	// Delete a middle entry of the probe cluster.
	idx := s.findLocked([]byte("k32"), 32)
	if idx < 0 {
		t.Fatal("k32 not found")
	}
	it := s.slots[idx].it
	s.policy.removeLocked(it)
	s.removeAtLocked(idx)
	if s.findLocked([]byte("k32"), 32) >= 0 {
		t.Fatal("deleted key still found")
	}
	for _, h := range []uint64{0, 16, 48, 64} {
		it := testItem(fmt.Sprintf("k%d", h))
		if got := s.findLocked(it.key(), h); got < 0 {
			t.Fatalf("k%d not found after backward shift", h)
		}
	}

	// Build a cluster that wraps around the end of the table.
	w := &storeShard{max: 12, policy: newSievePolicy()}
	for _, h := range []uint64{14, 30, 46, 62, 78, 94} {
		it := testItem(fmt.Sprintf("w%d", h))
		w.putLocked(it, it.key(), h, now+100, now)
	}
	home := w.findLocked([]byte("w14"), 14)
	if home < 0 {
		t.Fatal("w14 not found")
	}
	it = w.slots[home].it
	w.policy.removeLocked(it)
	w.removeAtLocked(home)
	for _, h := range []uint64{30, 46, 62, 78, 94} {
		it := testItem(fmt.Sprintf("w%d", h))
		if w.findLocked(it.key(), h) < 0 {
			t.Fatalf("w%d not found after wrapped deletion", h)
		}
	}
}

func TestStoreShardReplaceAndGrow(t *testing.T) {
	s := &storeShard{max: 40, policy: newSievePolicy()}
	now := int64(100)
	for i := 0; i < 30; i++ {
		k := fmt.Sprintf("k%d", i)
		it := testItem(k)
		s.putLocked(it, it.key(), uint64(i), now+100, now)
	}
	if s.live != 30 {
		t.Fatalf("live = %d, want 30", s.live)
	}
	if len(s.slots) < 64 {
		t.Fatalf("slots len = %d, want grown table", len(s.slots))
	}

	replacement := testItem("k3")
	s.putLocked(replacement, replacement.key(), 3, now+200, now)
	if s.live != 30 {
		t.Fatalf("live after replace = %d, want 30", s.live)
	}
	idx := s.findLocked(replacement.key(), 3)
	if idx < 0 || s.slots[idx].it != replacement {
		t.Fatal("replacement item not visible")
	}

	for i := 0; i < 30; i++ {
		k := fmt.Sprintf("k%d", i)
		if s.findLocked([]byte(k), uint64(i)) < 0 {
			t.Fatalf("%s lost after grow", k)
		}
	}
}

func TestStoreExpiryAndSnapshot(t *testing.T) {
	for _, kind := range testEvictionKinds {
		t.Run(kind.String(), func(t *testing.T) {
			st := newStore(1024, time.Hour, kind)
			defer st.Close()

			expired := testItem("expired")
			expired.msgExp = 10
			st.put(expired, 10, 5)
			valid := testItem("valid")
			valid.msgExp = 1000
			st.put(valid, 1000, 5)
			if got := st.Len(); got != 2 {
				t.Fatalf("len = %d, want 2", got)
			}

			if _, ok := st.get([]byte("expired"), 20); ok {
				t.Fatal("expired entry was returned")
			}
			if st.Len() != 2 {
				t.Fatal("lookup must not delete expired entries")
			}

			var seen []string
			if err := st.snapshot(20, func(entries []storeEntry) error {
				for _, e := range entries {
					seen = append(seen, string(e.it.key()))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(seen) != 1 || seen[0] != "valid" {
				t.Fatalf("snapshot = %v, want [valid]", seen)
			}

			st.gc(20)
			if got := st.Len(); got != 1 {
				t.Fatalf("len after gc = %d, want 1", got)
			}
			if _, ok := st.get([]byte("expired"), 20); ok {
				t.Fatal("expired entry survived gc")
			}
			if _, ok := st.get([]byte("valid"), 20); !ok {
				t.Fatal("valid entry lost after gc")
			}
		})
	}
}

func TestStoreCapacityBound(t *testing.T) {
	const size = 12
	for _, kind := range testEvictionKinds {
		t.Run(kind.String(), func(t *testing.T) {
			st := newStore(size, time.Hour, kind)
			defer st.Close()
			for i := 0; i < 200; i++ {
				it := testItem(fmt.Sprintf("key-%d", i))
				st.put(it, 1000, 0)
				if got := st.Len(); got > size {
					t.Fatalf("len = %d, exceeded capacity %d", got, size)
				}
			}
			if got := st.Len(); got != size {
				t.Fatalf("len = %d, want %d", got, size)
			}
		})
	}
}

func TestStoreFlushResetsPolicy(t *testing.T) {
	for _, kind := range testEvictionKinds {
		t.Run(kind.String(), func(t *testing.T) {
			st := newStore(16, time.Hour, kind)
			defer st.Close()
			for i := 0; i < 40; i++ {
				it := testItem(fmt.Sprintf("k-%d", i))
				st.put(it, 1000, 0)
			}
			st.Flush()
			if got := st.Len(); got != 0 {
				t.Fatalf("len after flush = %d, want 0", got)
			}
			it := testItem("fresh")
			st.put(it, 1000, 0)
			if got, ok := st.get(it.key(), 0); !ok || got != it {
				t.Fatal("store unusable after flush")
			}
			if got := st.Len(); got != 1 {
				t.Fatalf("len after fresh put = %d, want 1", got)
			}
		})
	}
}

func TestStoreConcurrent(t *testing.T) {
	for _, kind := range testEvictionKinds {
		t.Run(kind.String(), func(t *testing.T) {
			st := newStore(256, time.Hour, kind)
			defer st.Close()

			const workers = 8
			const iterations = 300
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					for i := 0; i < iterations; i++ {
						k := fmt.Sprintf("key-%d-%d", w, i%64)
						it := testItem(k)
						exp := int64(2000 + i)
						st.put(it, exp, 1000)
						if got, ok := st.get(it.key(), 1000); ok && got != nil {
							if string(got.key()) != k {
								t.Errorf("got key %q, want %q", got.key(), k)
							}
						}
						if i%32 == 0 {
							st.gc(1500)
							_ = st.Len()
							_ = st.snapshot(1500, func([]storeEntry) error { return nil })
						}
						if i%128 == 0 {
							st.Flush()
						}
					}
				}(w)
			}
			wg.Wait()
			if got := st.Len(); got < 0 || got > 256 {
				t.Fatalf("len after concurrent ops = %d", got)
			}
		})
	}
}

func TestStoreShardRandomizedDelete(t *testing.T) {
	s := &storeShard{max: 80, policy: newSievePolicy()}
	rng := rand.New(rand.NewSource(42))
	live := make(map[uint64]string)
	hashes := make([]uint64, 0, 80)

	for step := 0; step < 2000; step++ {
		if len(live) == 0 || (len(live) < 60 && rng.Intn(2) == 0) {
			for {
				h := rng.Uint64()
				if _, exists := live[h]; !exists {
					k := fmt.Sprintf("key-%d", step)
					it := testItem(k)
					s.putLocked(it, it.key(), h, 1000, 0)
					live[h] = k
					hashes = append(hashes, h)
					break
				}
			}
		} else {
			i := rng.Intn(len(hashes))
			h := hashes[i]
			k := live[h]
			idx := s.findLocked([]byte(k), h)
			if idx < 0 {
				t.Fatalf("step %d: key %s (hash %d) not found before delete", step, k, h)
			}
			s.policy.removeLocked(s.slots[idx].it)
			s.removeAtLocked(idx)
			delete(live, h)
			hashes[i] = hashes[len(hashes)-1]
			hashes = hashes[:len(hashes)-1]
		}

		if s.live != len(live) {
			t.Fatalf("step %d: live = %d, want %d", step, s.live, len(live))
		}
		for h, k := range live {
			if s.findLocked([]byte(k), h) < 0 {
				t.Fatalf("step %d: key %s (hash %d) not found", step, k, h)
			}
		}
	}
}
