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

// clockPolicy implements the classic CLOCK (Second-Chance) replacement
// algorithm over an intrusive circular list. Items are ordered oldest to
// newest along evictNext, and hand points at the next eviction candidate.
type clockPolicy struct {
	hand *item
}

func newClockPolicy() *clockPolicy {
	return &clockPolicy{}
}

func (p *clockPolicy) touch(it *item, _ uint64) {
	if !it.referenced.Load() {
		it.referenced.Store(true)
	}
}

func (p *clockPolicy) insertLocked(it *item, _ uint64, atCapacity bool) *item {
	it.referenced.Store(true)
	if p.hand == nil {
		it.evictPrev = it
		it.evictNext = it
		p.hand = it
		return nil
	}

	if !atCapacity {
		newest := p.hand.evictPrev
		it.evictNext = p.hand
		it.evictPrev = newest
		newest.evictNext = it
		p.hand.evictPrev = it
		return nil
	}

	victim := p.hand
	for victim.referenced.Load() {
		victim.referenced.Store(false)
		victim = victim.evictNext
	}

	next := victim.evictNext
	if next == victim {
		it.evictPrev = it
		it.evictNext = it
		p.hand = it
	} else {
		prev := victim.evictPrev
		it.evictPrev = prev
		it.evictNext = next
		prev.evictNext = it
		next.evictPrev = it
		p.hand = next
	}
	victim.evictPrev = nil
	victim.evictNext = nil
	return victim
}

func (p *clockPolicy) replaceLocked(old, newIt *item) {
	newIt.referenced.Store(old.referenced.Load())
	if old.evictNext == old {
		newIt.evictPrev = newIt
		newIt.evictNext = newIt
	} else {
		prev, next := old.evictPrev, old.evictNext
		newIt.evictPrev = prev
		newIt.evictNext = next
		prev.evictNext = newIt
		next.evictPrev = newIt
	}
	if p.hand == old {
		p.hand = newIt
	}
	old.evictPrev = nil
	old.evictNext = nil
}

func (p *clockPolicy) removeLocked(it *item) {
	if p.hand == nil {
		return
	}
	if it.evictNext == it {
		p.hand = nil
	} else {
		if p.hand == it {
			p.hand = it.evictNext
		}
		it.evictPrev.evictNext = it.evictNext
		it.evictNext.evictPrev = it.evictPrev
	}
	it.evictPrev = nil
	it.evictNext = nil
}

func (p *clockPolicy) resetLocked() {
	p.hand = nil
}
