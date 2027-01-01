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

func TestFrequencySketchConservativeIncrementAndReset(t *testing.T) {
	s := newFrequencySketch(1000)
	h := uint64(0x123456789abcdef0)
	if got := s.frequency(h); got != 0 {
		t.Fatalf("initial frequency = %d, want 0", got)
	}

	s.increment(h)
	if got := s.frequency(h); got != 1 {
		t.Fatalf("frequency after one increment = %d, want 1", got)
	}
	// Each row starts disjoint and only minimal counters are incremented.
	nonZero := 0
	for _, word := range s.table {
		for i := 0; i < 16; i++ {
			v := (word >> (i * 4)) & 0x0f
			if v != 0 {
				if v != 1 {
					t.Fatalf("counter = %d, want 1", v)
				}
				nonZero++
			}
		}
	}
	if nonZero != frequencySketchRows {
		t.Fatalf("non-zero counters = %d, want %d", nonZero, frequencySketchRows)
	}

	for i := 0; i < 2; i++ {
		s.increment(h)
	}
	if got := s.frequency(h); got != 3 {
		t.Fatalf("frequency after 3 increments = %d, want 3", got)
	}
	s.reset()
	if got := s.frequency(h); got != 1 {
		t.Fatalf("frequency after halving 3 = %d, want 1", got)
	}

	for i := 0; i < 30; i++ {
		s.increment(h)
	}
	if got := s.frequency(h); got != frequencyCounterMax {
		t.Fatalf("frequency at saturation = %d, want %d", got, frequencyCounterMax)
	}
	s.reset()
	if got := s.frequency(h); got != frequencyCounterMax/2 {
		t.Fatalf("frequency after halving saturation = %d, want %d", got, frequencyCounterMax/2)
	}

	s.clear()
	if got := s.frequency(h); got != 0 {
		t.Fatalf("frequency after clear = %d, want 0", got)
	}
	if s.additions != 0 {
		t.Fatalf("additions after clear = %d, want 0", s.additions)
	}
}

func TestFrequencySketchAutomaticReset(t *testing.T) {
	s := newFrequencySketch(1) // sampleSize = 10
	hA := uint64(0x0102030405060708)
	var hB uint64
	posA := s.positions(hA)
	for cand := uint64(1); ; cand++ {
		posB := s.positions(cand)
		disjoint := true
		for _, a := range posA {
			for _, b := range posB {
				if a == b {
					disjoint = false
					break
				}
			}
			if !disjoint {
				break
			}
		}
		if disjoint {
			hB = cand
			break
		}
	}
	for i := 0; i < 9; i++ {
		s.increment(hA)
	}
	if s.additions != 9 || s.frequency(hA) != 9 {
		t.Fatalf("before reset: additions=%d freq=%d", s.additions, s.frequency(hA))
	}
	s.increment(hB) // reaches sampleSize 10 and triggers reset
	if s.additions != 5 {
		t.Fatalf("after reset additions = %d, want 5", s.additions)
	}
	if got := s.frequency(hA); got != 4 {
		t.Fatalf("after reset frequency = %d, want 4", got)
	}
	if got := s.frequency(hB); got != 0 {
		t.Fatalf("hB after reset frequency = %d, want 0", got)
	}
}

func TestFrequencySketchNibbleMaskHalvesAllCounters(t *testing.T) {
	s := newFrequencySketch(16)
	for i := range s.table {
		s.table[i] = ^uint64(0) // every nibble is 15
	}
	s.reset()
	for _, word := range s.table {
		for i := 0; i < 16; i++ {
			if v := (word >> (i * 4)) & 0x0f; v != 7 {
				t.Fatalf("halved nibble = %d, want 7", v)
			}
		}
	}
}
