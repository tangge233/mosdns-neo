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
	"math/rand"
	"sync"
	"testing"
	"time"
)

type testKey int

func (t testKey) Sum() uint64 {
	return uint64(t)
}

func Test_Cache(t *testing.T) {
	c := New[testKey, int](Opts{
		Size: 1024,
	})
	for i := 0; i < 128; i++ {
		key := testKey(i)
		c.Store(key, i, time.Now().Add(time.Millisecond*200))
		v, _, ok := c.Get(key)

		if v != i {
			t.Fatal("cache kv mismatched")
		}
		if !ok {
			t.Fatal()
		}
	}

	for i := 0; i < 1024*4; i++ {
		key := testKey(i)
		c.Store(key, i, time.Now().Add(time.Millisecond*200))
	}

	if l := c.Len(); l > 1024 {
		t.Fatal("cache overflow")
	}
}

func Test_memCache_cleaner(t *testing.T) {
	now := int64(time.Second)
	c := New[testKey, int](Opts{
		Size:            1024,
		CleanerInterval: time.Hour,
	})
	defer c.Close()
	c.now = func() int64 { return now }

	exp := time.Unix(0, now+int64(10*time.Millisecond))
	for i := 0; i < 64; i++ {
		c.Store(testKey(i), i, exp)
	}
	if c.Len() != 64 {
		t.Fatalf("len = %d, want 64", c.Len())
	}
	c.gc(time.Unix(0, exp.UnixNano()+1))
	if c.Len() != 0 {
		t.Fatalf("len after gc = %d, want 0", c.Len())
	}
}

func Test_memCache_expiredReadIsMiss(t *testing.T) {
	now := int64(time.Second)
	c := New[testKey, int](Opts{Size: 1024, CleanerInterval: time.Hour})
	defer c.Close()
	c.now = func() int64 { return now }

	exp := time.Unix(0, now+int64(time.Second))
	c.Store(testKey(1), 1, exp)
	if v, _, ok := c.Get(testKey(1)); !ok || v != 1 {
		t.Fatalf("Get = %v, %v; want hit", v, ok)
	}

	now = exp.UnixNano() + 1
	if _, _, ok := c.Get(testKey(1)); ok {
		t.Fatal("expired entry was a hit")
	}
	if c.Len() != 1 {
		t.Fatalf("read path deleted entry: len = %d, want 1", c.Len())
	}
	c.gc(time.Unix(0, exp.UnixNano()+1))
	if c.Len() != 0 {
		t.Fatalf("gc len = %d, want 0", c.Len())
	}
}

func Test_memCache_race(t *testing.T) {
	c := New[testKey, int](Opts{
		Size: 1024,
	})
	defer c.Close()

	wg := sync.WaitGroup{}
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 256; i++ {
				key := testKey(i)
				c.Store(key, i, time.Now().Add(time.Minute))
				_, _, _ = c.Get(key)
				c.gc(time.Now())
			}
		}()
	}
	wg.Wait()
}
func TestCacheShardRandomizedDelete(t *testing.T) {
	s := &cacheShard[testKey, int]{max: 80}
	rng := rand.New(rand.NewSource(7))
	live := make(map[testKey]int)
	keys := make([]testKey, 0, 80)

	nextID := uint64(1)
	for step := 0; step < 2000; step++ {
		if len(live) == 0 || (len(live) < 60 && rng.Intn(2) == 0) {
			id := nextID
			nextID++
			k := testKey(id << 32) // spread hashes across probe clusters
			val := int(id)
			s.putLocked(k, val, uint64(k), 1000, 0)
			live[k] = val
			keys = append(keys, k)
		} else {
			i := rng.Intn(len(keys))
			k := keys[i]
			idx := s.findLocked(k, uint64(k))
			if idx < 0 {
				t.Fatalf("step %d: key %d not found before delete", step, k)
			}
			s.removeAtLocked(idx)
			delete(live, k)
			keys[i] = keys[len(keys)-1]
			keys = keys[:len(keys)-1]
		}

		if s.live != len(live) {
			t.Fatalf("step %d: live = %d, want %d", step, s.live, len(live))
		}
		for k := range live {
			if s.findLocked(k, uint64(k)) < 0 {
				t.Fatalf("step %d: key %d not found", step, k)
			}
		}
	}
}

func TestCacheDelete(t *testing.T) {
	now := int64(time.Second)
	c := New[testKey, int](Opts{Size: 128, CleanerInterval: time.Hour})
	defer c.Close()
	c.now = func() int64 { return now }
	exp := time.Unix(0, now+int64(time.Hour))

	c.Store(testKey(1), 11, exp)
	c.Store(testKey(2), 22, exp)
	c.Delete(testKey(1))
	c.Delete(testKey(999)) // missing key is a no-op
	if _, _, ok := c.Get(testKey(1)); ok {
		t.Fatal("deleted key still found")
	}
	if v, _, ok := c.Get(testKey(2)); !ok || v != 22 {
		t.Fatalf("key 2 = (%d, %v), want (22, true)", v, ok)
	}
	if got := c.Len(); got != 1 {
		t.Fatalf("Len() = %d, want 1", got)
	}
}

func TestCacheDeleteCollisionAndConcurrent(t *testing.T) {
	n := int64(time.Second)
	c := New[testKey, int](Opts{Size: 512, CleanerInterval: time.Hour})
	defer c.Close()
	c.now = func() int64 { return n }
	exp := time.Unix(0, n+int64(time.Hour))

	// Keys 0, 1024, 2048, 3072 share the same home slot in a 64-shard cache.
	for _, k := range []testKey{0, 1024, 2048, 3072} {
		c.Store(k, int(k), exp)
	}
	c.Delete(testKey(1024))
	if _, _, ok := c.Get(testKey(1024)); ok {
		t.Fatal("deleted colliding key still found")
	}
	for _, k := range []testKey{0, 2048, 3072} {
		if v, _, ok := c.Get(k); !ok || v != int(k) {
			t.Fatalf("key %d = (%d, %v), want (%d, true)", k, v, ok, k)
		}
	}

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				k := testKey(w*200 + i)
				c.Store(k, i, exp)
				_, _, _ = c.Get(k)
				if i%3 == 0 {
					c.Delete(k)
				}
			}
		}(worker)
	}
	wg.Wait()
}

func BenchmarkCacheGetAndStore(b *testing.B) {
	now := int64(time.Second)
	c := New[testKey, int](Opts{Size: 4096, CleanerInterval: time.Hour})
	defer c.Close()
	c.now = func() int64 { return now }
	exp := time.Unix(0, now+int64(time.Hour))
	key := testKey(1)
	c.Store(key, 1, exp)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if v, _, ok := c.Get(key); !ok || v != 1 {
			b.Fatal("miss")
		}
		c.Store(testKey(2+(i%250)), i, exp)
	}
}
