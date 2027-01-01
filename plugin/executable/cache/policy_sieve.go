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

// sievePolicy implements SIEVE: one FIFO queue with new entries at the head
// and a visited bit per entry. The hand scans from the tail toward the head,
// clearing visited bits, and evicts the first entry with visited == 0.
type sievePolicy struct {
	q    itemList
	hand *item
}

func newSievePolicy() *sievePolicy {
	return &sievePolicy{}
}

func (p *sievePolicy) touch(it *item, _ uint64) {
	if !it.referenced.Load() {
		it.referenced.Store(true)
	}
}

func (p *sievePolicy) insertLocked(it *item, _ uint64, atCapacity bool) *item {
	it.referenced.Store(false)
	if !atCapacity {
		p.q.pushFront(it)
		return nil
	}

	if p.hand == nil {
		p.hand = p.q.tail
	}
	o := p.hand
	for o.referenced.Load() {
		o.referenced.Store(false)
		o = o.evictPrev // toward head
		if o == nil {
			o = p.q.tail
		}
	}
	nextHand := o.evictPrev
	p.q.remove(o)
	p.hand = nextHand
	p.q.pushFront(it)
	return o
}

func (p *sievePolicy) replaceLocked(old, newIt *item) {
	newIt.referenced.Store(old.referenced.Load())
	if p.hand == old {
		p.hand = newIt
	}
	p.q.replace(old, newIt)
}

func (p *sievePolicy) removeLocked(it *item) {
	if p.hand == it {
		p.hand = it.evictPrev
	}
	p.q.remove(it)
	if p.q.n == 0 {
		p.hand = nil
	}
}

func (p *sievePolicy) resetLocked() {
	p.q.reset()
	p.hand = nil
}
