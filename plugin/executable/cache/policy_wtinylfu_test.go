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
	"testing"
)

func wtFindDisjointItems(t *testing.T, sketch *frequencySketch, n int) []*item {
	t.Helper()
	used := make(map[uint64]struct{}, n*frequencySketchRows)
	out := make([]*item, 0, n)
	for i := 0; len(out) < n; i++ {
		if i > 200000 {
			t.Fatalf("could not find %d items with disjoint sketch probes", n)
		}
		it := testItem(fmt.Sprintf("wt-key-%d", i))
		pos := sketch.positions(hashKey(it.key()))
		conflict := false
		for _, p := range pos {
			if _, ok := used[p]; ok {
				conflict = true
				break
			}
		}
		if conflict {
			continue
		}
		for _, p := range pos {
			used[p] = struct{}{}
		}
		out = append(out, it)
	}
	return out
}

func wtWalkList(t *testing.T, l *itemList, wantState uint8) []*item {
	t.Helper()
	var out []*item
	var prev *item
	for it := l.head; it != nil; it = it.evictNext {
		if it.evictPrev != prev {
			t.Fatal("broken list prev link")
		}
		if it.evictState != wantState {
			t.Fatalf("item %q state = %d, want %d", it.key(), it.evictState, wantState)
		}
		out = append(out, it)
		if len(out) > 200000 {
			t.Fatal("list too large")
		}
		prev = it
	}
	if prev != l.tail {
		t.Fatal("list tail mismatch")
	}
	if l.head != nil && l.head.evictPrev != nil {
		t.Fatal("head.prev is not nil")
	}
	if l.tail != nil && l.tail.evictNext != nil {
		t.Fatal("tail.next is not nil")
	}
	if len(out) != l.n {
		t.Fatalf("list n = %d, walked %d", l.n, len(out))
	}
	return out
}

func wtCheckInvariants(t *testing.T, p *wtinylfuPolicy, active map[*item]bool) {
	t.Helper()
	window := wtWalkList(t, &p.window, wtStateWindow)
	probation := wtWalkList(t, &p.probation, wtStateProbation)
	protected := wtWalkList(t, &p.protected, wtStateProtected)

	if p.window.n > p.windowMax {
		t.Fatalf("window n=%d > max=%d", p.window.n, p.windowMax)
	}
	mainLen := p.probation.n + p.protected.n
	if mainLen > p.mainMax {
		t.Fatalf("main n=%d > max=%d", mainLen, p.mainMax)
	}
	if p.protected.n > p.protectedMax {
		t.Fatalf("protected n=%d > max=%d", p.protected.n, p.protectedMax)
	}
	if p.capacity != p.windowMax+p.mainMax {
		t.Fatalf("capacity split %d+%d != %d", p.windowMax, p.mainMax, p.capacity)
	}

	total := len(window) + len(probation) + len(protected)
	if total > p.capacity {
		t.Fatalf("total active=%d > capacity=%d", total, p.capacity)
	}
	if total != len(active) {
		t.Fatalf("policy active=%d, tracked active=%d", total, len(active))
	}
	seen := make(map[*item]struct{}, total)
	for _, list := range [][]*item{window, probation, protected} {
		for _, it := range list {
			if _, ok := seen[it]; ok {
				t.Fatalf("item %q appears in multiple lists", it.key())
			}
			seen[it] = struct{}{}
			if !active[it] {
				t.Fatalf("untracked item %q in policy list", it.key())
			}
		}
	}
	for it := range active {
		if _, ok := seen[it]; !ok {
			t.Fatalf("active item %q missing from policy lists", it.key())
		}
	}
}

func TestWTinyLFUPolicyLayout(t *testing.T) {
	cases := []struct {
		capacity     int
		windowMax    int
		mainMax      int
		protectedMax int
	}{
		{1, 1, 0, 0},
		{2, 1, 1, 0},
		{16, 1, 15, 12},
		{100, 1, 99, 79},
		{640, 7, 633, 506},
	}
	for _, tc := range cases {
		p := newWTinyLFUPolicy(tc.capacity)
		if p.windowMax != tc.windowMax || p.mainMax != tc.mainMax || p.protectedMax != tc.protectedMax {
			t.Fatalf("capacity %d: got window=%d main=%d protected=%d, want %d/%d/%d",
				tc.capacity, p.windowMax, p.mainMax, p.protectedMax,
				tc.windowMax, tc.mainMax, tc.protectedMax)
		}
	}
}

func TestWTinyLFUPolicyFillAndTieReject(t *testing.T) {
	p := newWTinyLFUPolicy(10)
	items := wtFindDisjointItems(t, p.sketch, 11)
	active := make(map[*item]bool, 10)
	for i := 0; i < 10; i++ {
		it := items[i]
		if victim := p.insertLocked(it, hashKey(it.key()), false); victim != nil {
			t.Fatalf("insert %d unexpectedly evicted %q", i, victim.key())
		}
		active[it] = true
	}
	wtCheckInvariants(t, p, active)

	if p.window.n != 1 || p.window.head != items[9] {
		t.Fatalf("window = %v, want sole newest item", wtWalkList(t, &p.window, wtStateWindow))
	}
	if p.probation.n != 9 || p.probation.head != items[8] || p.probation.tail != items[0] {
		t.Fatal("unexpected probation order after fill")
	}
	if p.protected.n != 0 {
		t.Fatal("protected should be empty after fill")
	}

	// Equal candidate/victim frequencies must reject the candidate.
	candidate := items[9]
	victim := items[0]
	if f := p.sketch.frequency(hashKey(candidate.key())); f != 1 {
		t.Fatalf("candidate freq = %d, want 1", f)
	}
	if f := p.sketch.frequency(hashKey(victim.key())); f != 1 {
		t.Fatalf("victim freq = %d, want 1", f)
	}
	newIt := items[10]
	evicted := p.insertLocked(newIt, hashKey(newIt.key()), false)
	if evicted != candidate {
		t.Fatalf("evicted = %q, want rejected candidate %q", evicted.key(), candidate.key())
	}
	active[newIt] = true
	delete(active, candidate)
	wtCheckInvariants(t, p, active)
	if candidate.evictState != wtStateNone || candidate.evictPrev != nil || candidate.evictNext != nil {
		t.Fatal("rejected candidate left policy metadata")
	}
	if p.window.head != newIt || p.window.n != 1 {
		t.Fatal("window should contain only the new item")
	}
	if p.probation.n != 9 || p.probation.head != items[8] || p.probation.tail != items[0] {
		t.Fatal("rejected candidate modified main cache")
	}
}

func TestWTinyLFUPolicyAdmissionComparisons(t *testing.T) {
	t.Run("hotter candidate admitted", func(t *testing.T) {
		p := newWTinyLFUPolicy(10)
		items := wtFindDisjointItems(t, p.sketch, 11)
		active := make(map[*item]bool, 10)
		for i := 0; i < 10; i++ {
			p.insertLocked(items[i], hashKey(items[i].key()), false)
			active[items[i]] = true
		}
		candidate := items[9]
		victim := items[0]
		for i := 0; i < 3; i++ {
			p.sketch.increment(hashKey(candidate.key())) // candidate freq 4
		}
		if p.sketch.frequency(hashKey(candidate.key())) <= p.sketch.frequency(hashKey(victim.key())) {
			t.Fatal("test setup failed: candidate not hotter")
		}
		newIt := items[10]
		evicted := p.insertLocked(newIt, hashKey(newIt.key()), false)
		if evicted != victim {
			t.Fatalf("evicted = %q, want probation victim %q", evicted.key(), victim.key())
		}
		active[newIt] = true
		delete(active, victim)
		wtCheckInvariants(t, p, active)
		if victim.evictState != wtStateNone {
			t.Fatal("victim kept policy state")
		}
		if candidate.evictState != wtStateProbation || p.probation.head != candidate {
			t.Fatal("candidate was not admitted to probation MRU")
		}
		if p.window.head != newIt || p.window.n != 1 {
			t.Fatal("new item not in window")
		}
	})

	t.Run("hotter victim rejects candidate", func(t *testing.T) {
		p := newWTinyLFUPolicy(10)
		items := wtFindDisjointItems(t, p.sketch, 11)
		active := make(map[*item]bool, 10)
		for i := 0; i < 10; i++ {
			p.insertLocked(items[i], hashKey(items[i].key()), false)
			active[items[i]] = true
		}
		victim := items[0]
		for i := 0; i < 5; i++ {
			p.sketch.increment(hashKey(victim.key())) // victim freq 6
		}
		candidate := items[9]
		newIt := items[10]
		evicted := p.insertLocked(newIt, hashKey(newIt.key()), false)
		if evicted != candidate {
			t.Fatalf("evicted = %q, want rejected candidate %q", evicted.key(), candidate.key())
		}
		active[newIt] = true
		delete(active, candidate)
		wtCheckInvariants(t, p, active)
		if p.probation.tail != victim || p.probation.n != 9 {
			t.Fatal("hot victim should remain in main cache")
		}
	})
}

func TestWTinyLFUPolicySLRUPromotionAndDemotion(t *testing.T) {
	p := newWTinyLFUPolicy(10)
	items := wtFindDisjointItems(t, p.sketch, 11)
	active := make(map[*item]bool, 10)
	for i := 0; i < 10; i++ {
		p.insertLocked(items[i], hashKey(items[i].key()), false)
		active[items[i]] = true
	}

	// Promote 0..7 from probation to protected. The 8th promotion exceeds
	// protectedMax=7 and demotes the LRU protected item (0) to probation MRU.
	for i := 0; i < 8; i++ {
		p.touch(items[i], hashKey(items[i].key()))
	}
	wtCheckInvariants(t, p, active)
	if p.protected.n != 7 || p.protected.head != items[7] || p.protected.tail != items[1] {
		t.Fatal("unexpected protected list after 8 promotions")
	}
	if p.probation.n != 2 || p.probation.head != items[0] || p.probation.tail != items[8] {
		t.Fatal("unexpected probation list after demotion")
	}
	if items[0].evictState != wtStateProbation || items[7].evictState != wtStateProtected {
		t.Fatal("wrong segment state after promotion/demotion")
	}

	// Promote the remaining probation item 8; protected LRU item 1 is demoted.
	p.touch(items[8], hashKey(items[8].key()))
	wtCheckInvariants(t, p, active)
	if p.protected.n != 7 || p.protected.head != items[8] || p.protected.tail != items[2] {
		t.Fatal("unexpected protected list after promoting item 8")
	}
	if p.probation.n != 2 || p.probation.head != items[1] || p.probation.tail != items[0] {
		t.Fatal("unexpected probation list after demoting item 1")
	}

	// Hit in protected moves to MRU without size changes.
	p.touch(items[5], hashKey(items[5].key()))
	wtCheckInvariants(t, p, active)
	if p.protected.head != items[5] || p.protected.n != 7 {
		t.Fatal("protected hit did not move item to MRU")
	}
}

func TestWTinyLFUPolicyWindowTouchAndRemoval(t *testing.T) {
	t.Run("window hit moves MRU and stays in window", func(t *testing.T) {
		p := newWTinyLFUPolicy(200)
		if p.windowMax != 2 {
			t.Fatalf("windowMax = %d, want 2", p.windowMax)
		}
		items := wtFindDisjointItems(t, p.sketch, 2)
		active := make(map[*item]bool)
		for _, it := range items {
			if v := p.insertLocked(it, hashKey(it.key()), false); v != nil {
				t.Fatal("unexpected eviction")
			}
			active[it] = true
		}
		if p.window.head != items[1] || p.window.tail != items[0] {
			t.Fatal("window order before touch is wrong")
		}
		p.touch(items[0], hashKey(items[0].key()))
		wtCheckInvariants(t, p, active)
		if p.window.head != items[0] || p.window.tail != items[1] {
			t.Fatal("window touch did not move item to MRU")
		}
		if items[0].evictState != wtStateWindow {
			t.Fatal("window hit left window segment")
		}
		if got := p.sketch.frequency(hashKey(items[0].key())); got != 2 {
			t.Fatalf("window item frequency = %d, want 2", got)
		}
	})

	t.Run("remove probation and window entries", func(t *testing.T) {
		p := newWTinyLFUPolicy(10)
		items := wtFindDisjointItems(t, p.sketch, 11)
		active := make(map[*item]bool, 10)
		for i := 0; i < 10; i++ {
			p.insertLocked(items[i], hashKey(items[i].key()), false)
			active[items[i]] = true
		}

		// Remove a probation entry: main cache has room again.
		p.removeLocked(items[5])
		delete(active, items[5])
		wtCheckInvariants(t, p, active)
		if p.probation.n != 8 || items[5].evictState != wtStateNone {
			t.Fatal("probation removal did not update state")
		}

		// Window overflows; candidate 9 is admitted directly because main has room.
		newIt := items[10]
		if victim := p.insertLocked(newIt, hashKey(newIt.key()), false); victim != nil {
			t.Fatalf("unexpected victim %q", victim.key())
		}
		active[newIt] = true
		wtCheckInvariants(t, p, active)
		if items[9].evictState != wtStateProbation {
			t.Fatal("candidate was not admitted to main cache")
		}

		// Removing the sole window entry leaves window empty; next insert fits directly.
		p.removeLocked(newIt)
		delete(active, newIt)
		wtCheckInvariants(t, p, active)
		if p.window.n != 0 || p.window.head != nil || p.window.tail != nil {
			t.Fatal("window not empty after removing its only item")
		}
	})
}

func TestWTinyLFUPolicyReplaceAndFlush(t *testing.T) {
	p := newWTinyLFUPolicy(10)
	items := wtFindDisjointItems(t, p.sketch, 10)
	active := make(map[*item]bool, 10)
	for i := 0; i < 10; i++ {
		p.insertLocked(items[i], hashKey(items[i].key()), false)
		active[items[i]] = true
	}
	old := items[5]
	prev, next := old.evictPrev, old.evictNext
	replacement := testItem("replacement-key")
	p.replaceLocked(old, replacement)
	delete(active, old)
	active[replacement] = true
	wtCheckInvariants(t, p, active)
	if replacement.evictState != wtStateProbation || replacement.evictPrev != prev || replacement.evictNext != next {
		t.Fatal("replace did not preserve segment position")
	}
	if old.evictPrev != nil || old.evictNext != nil || old.evictState != wtStateNone {
		t.Fatal("old item kept metadata after replace")
	}

	p.resetLocked()
	if p.window.n != 0 || p.probation.n != 0 || p.protected.n != 0 {
		t.Fatal("reset did not clear segment lists")
	}
	if p.sketch.additions != 0 {
		t.Fatal("reset did not clear sketch additions")
	}
	if got := p.sketch.frequency(hashKey(items[0].key())); got != 0 {
		t.Fatalf("reset did not clear sketch counters: %d", got)
	}
	it := testItem("after-reset")
	if v := p.insertLocked(it, hashKey(it.key()), false); v != nil {
		t.Fatal("insert after reset evicted an item")
	}
	wtCheckInvariants(t, p, map[*item]bool{it: true})
}

func TestWTinyLFUPolicyScanProtectsProtected(t *testing.T) {
	p := newWTinyLFUPolicy(10)
	items := wtFindDisjointItems(t, p.sketch, 10)
	active := make(map[*item]bool, 10)
	for i := 0; i < 10; i++ {
		p.insertLocked(items[i], hashKey(items[i].key()), false)
		active[items[i]] = true
	}
	for i := 0; i < 5; i++ {
		p.touch(items[i], hashKey(items[i].key()))
	}
	wtCheckInvariants(t, p, active)
	protectedHot := append([]*item(nil), items[:5]...)

	for i := 0; i < 50; i++ {
		it := testItem(fmt.Sprintf("scan-%d", i))
		victim := p.insertLocked(it, hashKey(it.key()), false)
		active[it] = true
		if victim != nil {
			if victim == it {
				t.Fatal("new scan item evicted itself")
			}
			if !active[victim] {
				t.Fatal("policy evicted an untracked item")
			}
			delete(active, victim)
		}
		wtCheckInvariants(t, p, active)
	}
	for _, hot := range protectedHot {
		if !active[hot] || hot.evictState != wtStateProtected {
			t.Fatalf("scan evicted hot protected item %q", hot.key())
		}
	}
}

func TestWTinyLFUPolicyRandomizedInvariants(t *testing.T) {
	for _, capacity := range []int{1, 2, 16, 100, 640} {
		t.Run(fmt.Sprintf("cap-%d", capacity), func(t *testing.T) {
			p := newWTinyLFUPolicy(capacity)
			rng := rand.New(rand.NewSource(int64(capacity)*7919 + 1))
			active := make(map[*item]bool)
			activeList := make([]*item, 0, capacity)

			removeActive := func(v *item) {
				delete(active, v)
				for i, it := range activeList {
					if it == v {
						activeList[i] = activeList[len(activeList)-1]
						activeList = activeList[:len(activeList)-1]
						break
					}
				}
			}

			for step := 0; step < 400; step++ {
				op := rng.Intn(100)
				switch {
				case len(active) == 0 || op < 55:
					it := testItem(fmt.Sprintf("step-%d", step))
					victim := p.insertLocked(it, hashKey(it.key()), false)
					active[it] = true
					activeList = append(activeList, it)
					if victim != nil {
						if victim == it {
							t.Fatalf("step %d: new item evicted itself", step)
						}
						if !active[victim] {
							t.Fatalf("step %d: victim not tracked", step)
						}
						removeActive(victim)
					}
				case op < 80:
					it := activeList[rng.Intn(len(activeList))]
					p.touch(it, hashKey(it.key()))
				default:
					it := activeList[rng.Intn(len(activeList))]
					p.removeLocked(it)
					removeActive(it)
				}
				wtCheckInvariants(t, p, active)
				if len(active) > capacity {
					t.Fatalf("step %d: active %d > capacity %d", step, len(active), capacity)
				}
			}
		})
	}
}
