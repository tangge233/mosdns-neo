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

import "testing"

func sieveQueueOrder(t *testing.T, p *sievePolicy) []*item {
	t.Helper()
	var out []*item
	seen := make(map[*item]struct{})
	for it := p.q.head; it != nil; it = it.evictNext {
		if _, ok := seen[it]; ok {
			t.Fatal("cycle in SIEVE queue")
		}
		seen[it] = struct{}{}
		out = append(out, it)
		if len(out) > 10000 {
			t.Fatal("SIEVE queue too large")
		}
	}
	if len(out) != p.q.n {
		t.Fatalf("queue length = %d, q.n = %d", len(out), p.q.n)
	}
	if len(out) > 0 {
		if p.q.head.evictPrev != nil || p.q.tail.evictNext != nil {
			t.Fatal("broken queue boundary links")
		}
		for i, it := range out {
			var prev *item
			if i > 0 {
				prev = out[i-1]
			}
			if it.evictPrev != prev {
				t.Fatal("broken queue prev link")
			}
		}
	}
	return out
}

func wantSieveOrder(t *testing.T, p *sievePolicy, want ...*item) {
	t.Helper()
	got := sieveQueueOrder(t, p)
	if len(got) != len(want) {
		t.Fatalf("queue length = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("queue[%d] = %q, want %q", i, got[i].key(), want[i].key())
		}
	}
}

func TestSievePolicyScanAndTouch(t *testing.T) {
	p := newSievePolicy()
	a, b, c := testItem("a"), testItem("b"), testItem("c")
	p.insertLocked(a, 0, false)
	p.insertLocked(b, 0, false)
	p.insertLocked(c, 0, false)
	if a.referenced.Load() || b.referenced.Load() || c.referenced.Load() {
		t.Fatal("new SIEVE entries must start unvisited")
	}
	// New entries enter at head, so order is newest to oldest: c, b, a.
	wantSieveOrder(t, p, c, b, a)

	p.touch(a, 0)
	if !a.referenced.Load() {
		t.Fatal("touch did not set visited bit")
	}
	wantSieveOrder(t, p, c, b, a)

	// hand starts at tail a: clear visited a, then evict unvisited b.
	d := testItem("d")
	if victim := p.insertLocked(d, 0, true); victim != b {
		t.Fatalf("victim = %q, want b", victim.key())
	}
	if a.referenced.Load() {
		t.Fatal("visited bit of a was not cleared")
	}
	if p.hand != c {
		t.Fatalf("hand = %q, want c", p.hand.key())
	}
	wantSieveOrder(t, p, d, c, a)

	// hand at c is unvisited, so c is the next victim.
	e := testItem("e")
	if victim := p.insertLocked(e, 0, true); victim != c {
		t.Fatalf("victim = %q, want c", victim.key())
	}
	if p.hand != d {
		t.Fatalf("hand = %q, want d", p.hand.key())
	}
	wantSieveOrder(t, p, e, d, a)
}

func TestSievePolicyAllVisitedWrap(t *testing.T) {
	p := newSievePolicy()
	x, y, z := testItem("x"), testItem("y"), testItem("z")
	p.insertLocked(x, 0, false)
	p.insertLocked(y, 0, false)
	p.insertLocked(z, 0, false)
	wantSieveOrder(t, p, z, y, x)
	for _, it := range []*item{x, y, z} {
		it.referenced.Store(true)
	}

	w := testItem("w")
	if victim := p.insertLocked(w, 0, true); victim != x {
		t.Fatalf("victim = %q, want oldest x", victim.key())
	}
	for _, it := range []*item{x, y, z} {
		if it.referenced.Load() {
			t.Fatalf("%q should have been cleared", it.key())
		}
	}
	if p.hand != y {
		t.Fatalf("hand = %q, want y", p.hand.key())
	}
	wantSieveOrder(t, p, w, z, y)
}

func TestSievePolicyRemoveAndReplace(t *testing.T) {
	p := newSievePolicy()
	a, b, c := testItem("a"), testItem("b"), testItem("c")
	p.insertLocked(a, 0, false)
	p.insertLocked(b, 0, false)
	p.insertLocked(c, 0, false)
	wantSieveOrder(t, p, c, b, a)

	b.referenced.Store(true)
	p.hand = b
	b2 := testItem("b")
	p.replaceLocked(b, b2)
	if !b2.referenced.Load() {
		t.Fatal("replace must preserve visited bit")
	}
	if p.hand != b2 {
		t.Fatal("replace must update hand when replacing hand node")
	}
	if b.evictPrev != nil || b.evictNext != nil {
		t.Fatal("old item links not cleared")
	}
	wantSieveOrder(t, p, c, b2, a)

	// Removing the hand node advances hand toward the head.
	p.removeLocked(b2)
	if p.hand != c {
		t.Fatalf("hand = %v, want c", p.hand)
	}
	wantSieveOrder(t, p, c, a)

	// Removing the head when it is the hand resets hand to nil.
	p.removeLocked(c)
	if p.hand != nil {
		t.Fatalf("hand = %v, want nil", p.hand)
	}
	wantSieveOrder(t, p, a)

	// With hand nil the next eviction starts from the tail.
	d := testItem("d")
	if victim := p.insertLocked(d, 0, true); victim != a {
		t.Fatalf("victim = %q, want a", victim.key())
	}
	wantSieveOrder(t, p, d)
	if p.hand != nil {
		t.Fatalf("hand = %v, want nil after evicting head", p.hand)
	}
}
