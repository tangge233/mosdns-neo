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

const (
	frequencySketchRows     = 4
	frequencyCounterMax     = 15
	frequencySampleFactor   = 10
	frequencyHalfNibbleMask = uint64(0x7777777777777777)
)

// frequencySketch is a compact 4-bit Count-Min Sketch with conservative
// updates and periodic halving. Each of the four rows is stored in its own
// disjoint counter range to avoid duplicate probes on the same counter.
type frequencySketch struct {
	width      uint64
	mask       uint64
	table      []uint64
	additions  uint64
	sampleSize uint64
}

func newFrequencySketch(capacity int) *frequencySketch {
	if capacity < 1 {
		capacity = 1
	}
	width := uint64(16)
	target := uint64(capacity) * 2
	for width < target {
		width <<= 1
	}
	// Each row has width counters, total 4*width nibbles. width is a power of
	// two >= 16, so the total counter count is divisible by 16.
	words := (frequencySketchRows * width) / 16
	return &frequencySketch{
		width:      width,
		mask:       width - 1,
		table:      make([]uint64, words),
		sampleSize: uint64(capacity) * frequencySampleFactor,
	}
}

var frequencyProbeSeeds = [frequencySketchRows]uint64{
	0x9e3779b97f4a7c15,
	0xbf58476d1ce4e5b9,
	0x94d049bb133111eb,
	0xd1b54a32d192ed03,
}

func mixFrequencyHash(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

func (s *frequencySketch) positions(hash uint64) [frequencySketchRows]uint64 {
	var pos [frequencySketchRows]uint64
	h := hash
	for i := 0; i < frequencySketchRows; i++ {
		h = mixFrequencyHash(h + frequencyProbeSeeds[i])
		pos[i] = uint64(i)*s.width + (h & s.mask)
	}
	return pos
}

func (s *frequencySketch) getCounter(pos uint64) uint8 {
	word := s.table[pos>>4]
	return uint8(word>>((pos&15)<<2)) & 0x0f
}

func (s *frequencySketch) incCounter(pos uint64) {
	s.table[pos>>4] += uint64(1) << ((pos & 15) << 2)
}

func (s *frequencySketch) frequency(hash uint64) uint8 {
	pos := s.positions(hash)
	minVal := uint8(frequencyCounterMax)
	for _, p := range pos {
		if v := s.getCounter(p); v < minVal {
			minVal = v
		}
	}
	return minVal
}

func (s *frequencySketch) increment(hash uint64) {
	pos := s.positions(hash)
	var vals [frequencySketchRows]uint8
	minVal := uint8(frequencyCounterMax)
	for i, p := range pos {
		v := s.getCounter(p)
		vals[i] = v
		if v < minVal {
			minVal = v
		}
	}
	if minVal < frequencyCounterMax {
		for i, p := range pos {
			if vals[i] == minVal {
				s.incCounter(p)
			}
		}
	}
	s.additions++
	if s.additions >= s.sampleSize {
		s.reset()
	}
}

func (s *frequencySketch) reset() {
	for i, word := range s.table {
		s.table[i] = (word >> 1) & frequencyHalfNibbleMask
	}
	s.additions >>= 1
}

func (s *frequencySketch) clear() {
	clear(s.table)
	s.additions = 0
}
