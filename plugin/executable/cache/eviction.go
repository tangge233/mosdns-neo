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
	"strings"
)

type evictionKind uint8

const (
	evictionClock evictionKind = iota
	evictionSieve
	evictionWTinyLFU
)

func parseEvictionKind(s string) (evictionKind, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "", "sieve":
		return evictionSieve, nil
	case "clock":
		return evictionClock, nil
	case "wtinylfu":
		return evictionWTinyLFU, nil
	case "arc":
		return 0, fmt.Errorf("invalid algorithm %q: ARC is not supported, use one of clock, sieve, wtinylfu", s)
	default:
		return 0, fmt.Errorf("invalid algorithm %q: must be one of clock, sieve, wtinylfu", s)
	}
}

func (k evictionKind) hitRequiresWriteLock() bool {
	return k == evictionWTinyLFU
}

func (k evictionKind) String() string {
	switch k {
	case evictionClock:
		return "clock"
	case evictionSieve:
		return "sieve"
	case evictionWTinyLFU:
		return "wtinylfu"
	default:
		return "unknown"
	}
}

type evictionPolicy interface {
	touch(it *item, hash uint64)
	insertLocked(it *item, hash uint64, atCapacity bool) (victim *item)
	replaceLocked(old, new *item)
	removeLocked(it *item)
	resetLocked()
}

func newEvictionPolicy(kind evictionKind, capacity int) evictionPolicy {
	switch kind {
	case evictionClock:
		return newClockPolicy()
	case evictionSieve:
		return newSievePolicy()
	case evictionWTinyLFU:
		return newWTinyLFUPolicy(capacity)
	default:
		return newSievePolicy()
	}
}

// itemList is an intrusive doubly-linked list. head is the MRU/newest entry
// and tail is the LRU/oldest entry. evictPrev points toward head, evictNext
// points toward tail.
type itemList struct {
	head *item
	tail *item
	n    int
}

func (l *itemList) pushFront(it *item) {
	it.evictPrev = nil
	it.evictNext = l.head
	if l.head != nil {
		l.head.evictPrev = it
	} else {
		l.tail = it
	}
	l.head = it
	l.n++
}

func (l *itemList) remove(it *item) {
	if it.evictPrev != nil {
		it.evictPrev.evictNext = it.evictNext
	} else {
		l.head = it.evictNext
	}
	if it.evictNext != nil {
		it.evictNext.evictPrev = it.evictPrev
	} else {
		l.tail = it.evictPrev
	}
	it.evictPrev = nil
	it.evictNext = nil
	l.n--
}

func (l *itemList) moveToFront(it *item) {
	if l.head == it {
		return
	}
	l.remove(it)
	l.pushFront(it)
}

func (l *itemList) popTail() *item {
	it := l.tail
	if it != nil {
		l.remove(it)
	}
	return it
}

func (l *itemList) replace(old, newIt *item) {
	newIt.evictPrev = old.evictPrev
	newIt.evictNext = old.evictNext
	if old.evictPrev != nil {
		old.evictPrev.evictNext = newIt
	} else {
		l.head = newIt
	}
	if old.evictNext != nil {
		old.evictNext.evictPrev = newIt
	} else {
		l.tail = newIt
	}
	old.evictPrev = nil
	old.evictNext = nil
}

func (l *itemList) reset() {
	l.head = nil
	l.tail = nil
	l.n = 0
}
