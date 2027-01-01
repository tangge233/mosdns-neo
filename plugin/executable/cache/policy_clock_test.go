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

func clockRingOrder(t *testing.T, p *clockPolicy) []*item {
	t.Helper()
	if p.hand == nil {
		return nil
	}
	var out []*item
	seen := make(map[*item]struct{})
	cur := p.hand
	for {
		if cur == nil {
			t.Fatal("nil node in clock ring")
		}
		if _, ok := seen[cur]; ok {
			if len(out) == 0 || cur != p.hand {
				t.Fatal("cycle does not return to hand")
			}
			break
		}
		seen[cur] = struct{}{}
		out = append(out, cur)
		cur = cur.evictNext
		if len(out) > 10000 {
			t.Fatal("clock ring too large")
		}
	}
	if len(out) == 1 && (p.hand.evictNext != p.hand || p.hand.evictPrev != p.hand) {
		t.Fatal("single node ring links are not circular")
	}
	for i, it := range out {
		prev := out[(i-1+len(out))%len(out)]
		next := out[(i+1)%len(out)]
		if it.evictPrev != prev || it.evictNext != next {
			t.Fatal("broken clock ring links")
		}
	}
	return out
}

func wantClockOrder(t *testing.T, p *clockPolicy, want ...*item) {
	t.Helper()
	got := clockRingOrder(t, p)
	if len(got) != len(want) {
		t.Fatalf("ring length = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ring[%d] = %q, want %q", i, got[i].key(), want[i].key())
		}
	}
}

func TestClockPolicyInsertAndEvict(t *testing.T) {
	p := newClockPolicy()
	a, b, c := testItem("a"), testItem("b"), testItem("c")
	if v := p.insertLocked(a, 0, false); v != nil {
		t.Fatalf("first insert evicted %v", v)
	}
	if !a.referenced.Load() {
		t.Fatal("inserted item must start referenced")
	}
	if v := p.insertLocked(b, 0, false); v != nil {
		t.Fatalf("second insert evicted %v", v)
	}
	if v := p.insertLocked(c, 0, false); v != nil {
		t.Fatalf("third insert evicted %v", v)
	}
	wantClockOrder(t, p, a, b, c)

	// All entries are referenced: one wrap clears all bits and evicts a.
	d := testItem("d")
	if victim := p.insertLocked(d, 0, true); victim != a {
		t.Fatalf("victim = %v, want a", victim)
	}
	if b.referenced.Load() || c.referenced.Load() {
		t.Fatal("eviction sweep did not clear reference bits")
	}
	if !d.referenced.Load() {
		t.Fatal("new entry must start referenced")
	}
	if p.hand != b {
		t.Fatalf("hand = %q, want b", p.hand.key())
	}
	wantClockOrder(t, p, b, c, d)

	// A hit protects b; c is then the first unreferenced entry.
	p.touch(b, 0)
	if !b.referenced.Load() {
		t.Fatal("touch did not set reference bit")
	}
	wantClockOrder(t, p, b, c, d)

	e := testItem("e")
	if victim := p.insertLocked(e, 0, true); victim != c {
		t.Fatalf("victim = %v, want c", victim)
	}
	if b.referenced.Load() {
		t.Fatal("b should have been cleared during the sweep")
	}
	if p.hand != d {
		t.Fatalf("hand = %q, want d", p.hand.key())
	}
	wantClockOrder(t, p, d, b, e)
}

func TestClockPolicyReplaceAndRemove(t *testing.T) {
	p := newClockPolicy()
	a, b, c := testItem("a"), testItem("b"), testItem("c")
	p.insertLocked(a, 0, false)
	p.insertLocked(b, 0, false)
	p.insertLocked(c, 0, false)
	b.referenced.Store(false)

	b2 := testItem("b")
	p.replaceLocked(b, b2)
	if b2.referenced.Load() {
		t.Fatal("replace must preserve reference bit")
	}
	if b.evictPrev != nil || b.evictNext != nil {
		t.Fatal("old item links not cleared")
	}
	wantClockOrder(t, p, a, b2, c)

	// Replacing the item pointed at by hand moves the hand to the new item.
	a2 := testItem("a")
	p.replaceLocked(a, a2)
	if p.hand != a2 {
		t.Fatal("hand was not moved to replacement item")
	}
	wantClockOrder(t, p, a2, b2, c)

	// Removing a non-hand node keeps hand unchanged.
	p.removeLocked(b2)
	if p.hand != a2 {
		t.Fatal("hand changed after non-hand removal")
	}
	wantClockOrder(t, p, a2, c)

	// Removing the hand node advances hand to its next ring position.
	p.removeLocked(a2)
	if p.hand != c {
		t.Fatalf("hand = %v, want c", p.hand)
	}
	wantClockOrder(t, p, c)

	// Removing the sole item empties the ring.
	p.removeLocked(c)
	if p.hand != nil {
		t.Fatal("hand not cleared after removing last item")
	}
	if got := clockRingOrder(t, p); len(got) != 0 {
		t.Fatalf("ring not empty: %v", got)
	}
}

func TestClockPolicySingleNodeEviction(t *testing.T) {
	p := newClockPolicy()
	a := testItem("a")
	p.insertLocked(a, 0, false)
	p.hand.referenced.Store(false)

	b := testItem("b")
	if victim := p.insertLocked(b, 0, true); victim != a {
		t.Fatalf("victim = %q, want a", a.key())
	}
	if p.hand != b {
		t.Fatal("hand should point to new sole node")
	}
	if !b.referenced.Load() {
		t.Fatal("new sole node should be referenced")
	}
	wantClockOrder(t, p, b)
}
