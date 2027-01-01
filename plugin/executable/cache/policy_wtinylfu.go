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
	wtStateNone uint8 = iota
	wtStateWindow
	wtStateProbation
	wtStateProtected
)

// wtinylfuPolicy implements W-TinyLFU with a small LRU window and an SLRU
// main cache. New entries enter the window; a window victim must beat the
// main cache's probation LRU victim in estimated TinyLFU frequency to be
// admitted to the main cache.
type wtinylfuPolicy struct {
	capacity     int
	windowMax    int
	mainMax      int
	protectedMax int

	window    itemList
	probation itemList
	protected itemList
	sketch    *frequencySketch
}

func newWTinyLFUPolicy(capacity int) *wtinylfuPolicy {
	if capacity < 1 {
		capacity = 1
	}
	windowMax := (capacity + 99) / 100
	if windowMax < 1 {
		windowMax = 1
	}
	if windowMax > capacity {
		windowMax = capacity
	}
	mainMax := capacity - windowMax
	protectedMax := 0
	if mainMax > 0 {
		protectedMax = mainMax * 4 / 5
		if protectedMax >= mainMax {
			protectedMax = mainMax - 1
		}
	}
	return &wtinylfuPolicy{
		capacity:     capacity,
		windowMax:    windowMax,
		mainMax:      mainMax,
		protectedMax: protectedMax,
		sketch:       newFrequencySketch(capacity),
	}
}

func (p *wtinylfuPolicy) touch(it *item, hash uint64) {
	p.sketch.increment(hash)
	switch it.evictState {
	case wtStateWindow:
		p.window.moveToFront(it)
	case wtStateProbation:
		if p.protectedMax > 0 {
			p.probation.remove(it)
			it.evictState = wtStateProtected
			p.protected.pushFront(it)
			if p.protected.n > p.protectedMax {
				demoted := p.protected.popTail()
				if demoted != nil {
					demoted.evictState = wtStateProbation
					p.probation.pushFront(demoted)
				}
			}
		} else {
			p.probation.moveToFront(it)
		}
	case wtStateProtected:
		p.protected.moveToFront(it)
	}
}

func (p *wtinylfuPolicy) insertLocked(it *item, hash uint64, _ bool) *item {
	p.sketch.increment(hash)
	it.evictState = wtStateWindow
	p.window.pushFront(it)
	if p.window.n <= p.windowMax {
		return nil
	}

	candidate := p.window.popTail()
	if candidate == nil {
		return nil
	}
	candidate.evictState = wtStateNone
	return p.admitLocked(candidate)
}

func (p *wtinylfuPolicy) admitLocked(candidate *item) *item {
	if p.mainMax == 0 {
		return candidate
	}

	if p.probation.n+p.protected.n < p.mainMax {
		candidate.evictState = wtStateProbation
		p.probation.pushFront(candidate)
		return nil
	}

	victim := p.probation.tail
	if victim == nil && p.protected.tail != nil {
		demoted := p.protected.popTail()
		demoted.evictState = wtStateProbation
		p.probation.pushFront(demoted)
		victim = demoted
	}
	if victim == nil {
		return candidate
	}

	candidateHash := hashKey(candidate.key())
	victimHash := hashKey(victim.key())
	if p.sketch.frequency(candidateHash) > p.sketch.frequency(victimHash) {
		p.probation.remove(victim)
		victim.evictState = wtStateNone
		candidate.evictState = wtStateProbation
		p.probation.pushFront(candidate)
		return victim
	}
	return candidate
}

func (p *wtinylfuPolicy) replaceLocked(old, newIt *item) {
	newIt.evictState = old.evictState
	switch old.evictState {
	case wtStateWindow:
		p.window.replace(old, newIt)
	case wtStateProbation:
		p.probation.replace(old, newIt)
	case wtStateProtected:
		p.protected.replace(old, newIt)
	}
	old.evictState = wtStateNone
}

func (p *wtinylfuPolicy) removeLocked(it *item) {
	switch it.evictState {
	case wtStateWindow:
		p.window.remove(it)
	case wtStateProbation:
		p.probation.remove(it)
	case wtStateProtected:
		p.protected.remove(it)
	}
	it.evictState = wtStateNone
}

func (p *wtinylfuPolicy) resetLocked() {
	p.window.reset()
	p.probation.reset()
	p.protected.reset()
	p.sketch.clear()
}
