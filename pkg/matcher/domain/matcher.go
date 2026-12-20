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

package domain

import (
	"errors"
	"fmt"
	"hash/maphash"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tangge233/mosdns-neo/pkg/utils"
)

var _ WriteableMatcher[any] = (*MixMatcher[any])(nil)
var _ WriteableMatcher[any] = (*SubDomainMatcher[any])(nil)
var _ WriteableMatcher[any] = (*FullMatcher[any])(nil)
var _ WriteableMatcher[any] = (*KeywordMatcher[any])(nil)
var _ WriteableMatcher[any] = (*RegexMatcher[any])(nil)

type SubDomainMatcher[T any] struct {
	root *labelNode[T]
}

func NewSubDomainMatcher[T any]() *SubDomainMatcher[T] {
	return &SubDomainMatcher[T]{root: new(labelNode[T])}
}

func (m *SubDomainMatcher[T]) Match(s string) (T, bool) {
	s = NormalizeDomain(s)
	ds := NewReverseDomainScanner(s)
	currentNode := m.root
	v, ok := currentNode.getValue()
	for ds.Scan() {
		label := ds.NextLabel()
		if nextNode := currentNode.getChild(label); nextNode != nil {
			if nextNode.hasValue() {
				v, ok = nextNode.getValue()
			}
			currentNode = nextNode
		} else {
			break
		}
	}
	return v, ok
}

func (m *SubDomainMatcher[T]) Len() int {
	return m.root.len()
}

func (m *SubDomainMatcher[T]) Add(s string, v T) error {
	s = NormalizeDomain(s)
	ds := NewReverseDomainScanner(s)
	currentNode := m.root
	for ds.Scan() {
		label := ds.NextLabel()
		if child := currentNode.getChild(label); child != nil {
			currentNode = child
		} else {
			currentNode = currentNode.newChild(label)
		}
	}
	currentNode.storeValue(v)
	return nil
}

type FullMatcher[T any] struct {
	m map[string]T // string in is map must be a normalized domain (See NormalizeDomain).
}

func NewFullMatcher[T any]() *FullMatcher[T] {
	return &FullMatcher[T]{
		m: make(map[string]T),
	}
}

// Add adds domain s to this matcher, s can be a fqdn or not.
func (m *FullMatcher[T]) Add(s string, v T) error {
	s = NormalizeDomain(s)
	m.m[s] = v
	return nil
}

func (m *FullMatcher[T]) Match(s string) (v T, ok bool) {
	s = NormalizeDomain(s)
	v, ok = m.m[s]
	return
}

func (m *FullMatcher[T]) Len() int {
	return len(m.m)
}

// keywordACThreshold is the pattern count above which KeywordMatcher switches
// from an insertion-order slice scan to an Aho-Corasick automaton. A short
// slice is faster for tiny sets; the automaton makes large sets O(len(qname))
// instead of O(patterns * len(qname)).
const keywordACThreshold = 32

// KeywordMatcher matches substrings. When several patterns match, the earliest
// added pattern wins. That ordering is deterministic (unlike iterating a map)
// and keeps behavior consistent between the slice and automaton backends.
//
// Add and Match may be called concurrently. Match reads an immutable snapshot;
// Add invalidates it and the next Match rebuilds it lazily.
type KeywordMatcher[T any] struct {
	mu       sync.Mutex
	entries  []keywordEntry[T] // insertion order, guarded by mu
	index    map[string]int    // normalized pattern -> entries index, guarded by mu
	snapshot atomic.Pointer[keywordSnapshot[T]]
}

type keywordEntry[T any] struct {
	pattern string
	value   T
}

type keywordSnapshot[T any] struct {
	entries []keywordEntry[T]
	ac      *keywordAC
}

// keywordAC is a byte-wise Aho-Corasick automaton. The root uses a dense
// transition table (one byte lookup per query start/failure); other nodes use
// contiguous sparse edge lists, which keeps memory proportional to the number
// of trie edges instead of 256 * node count.
type keywordAC struct {
	root    [256]int32
	rootOwn int32 // insertion index of the empty pattern, or -1

	nodes []keywordACNode // index 0 is the root (transitions live in root)
	edges []keywordACEdge
}

type keywordACNode struct {
	edgeStart int32
	edgeLen   int32
	fail      int32
	best      int32 // smallest insertion index matching at this state, or -1
}

type keywordACEdge struct {
	ch   byte
	next int32
}

type keywordBuildNode struct {
	children []keywordACEdge
	own      int32
}

func newKeywordAC[T any](entries []keywordEntry[T]) *keywordAC {
	ac := &keywordAC{rootOwn: -1}
	temp := []keywordBuildNode{{own: -1}}

	for i := range entries {
		pattern := entries[i].pattern
		if pattern == "" {
			ac.rootOwn = int32(i)
			continue
		}
		state := int32(0)
		for j := range len(pattern) {
			c := pattern[j]
			next := int32(-1)
			for _, e := range temp[state].children {
				if e.ch == c {
					next = e.next
					break
				}
			}
			if next < 0 {
				next = int32(len(temp))
				temp = append(temp, keywordBuildNode{own: -1})
				temp[state].children = append(temp[state].children, keywordACEdge{ch: c, next: next})
			}
			state = next
		}
		if temp[state].own < 0 {
			temp[state].own = int32(i)
		}
	}

	ac.nodes = make([]keywordACNode, len(temp))
	for i := range temp {
		ac.nodes[i].best = temp[i].own
	}
	for _, e := range temp[0].children {
		ac.root[e.ch] = e.next
	}
	edgeTotal := 0
	for i := 1; i < len(temp); i++ {
		edgeTotal += len(temp[i].children)
	}
	ac.edges = make([]keywordACEdge, 0, edgeTotal)
	for i := 1; i < len(temp); i++ {
		ac.nodes[i].edgeStart = int32(len(ac.edges))
		ac.nodes[i].edgeLen = int32(len(temp[i].children))
		ac.edges = append(ac.edges, temp[i].children...)
	}
	// The root's "best" is tracked separately through rootOwn so the empty
	// pattern does not have to be propagated into every failure chain.
	ac.nodes[0].best = -1

	queue := make([]int32, 0, len(temp))
	for c := range 256 {
		if u := ac.root[c]; u != 0 {
			queue = append(queue, u)
		}
	}
	for head := 0; head < len(queue); head++ {
		r := queue[head]
		n := ac.nodes[r]
		for i := int(n.edgeStart); i < int(n.edgeStart+n.edgeLen); i++ {
			e := ac.edges[i]
			u := e.next
			f := ac.nodes[r].fail
			for {
				if f == 0 {
					if next := ac.root[e.ch]; next != 0 {
						ac.nodes[u].fail = next
					}
					break
				}
				if next, ok := ac.child(f, e.ch); ok {
					ac.nodes[u].fail = next
					break
				}
				f = ac.nodes[f].fail
			}
			if fb := ac.nodes[ac.nodes[u].fail].best; fb >= 0 &&
				(ac.nodes[u].best < 0 || fb < ac.nodes[u].best) {
				ac.nodes[u].best = fb
			}
			queue = append(queue, u)
		}
	}
	return ac
}

func (ac *keywordAC) child(node int32, c byte) (int32, bool) {
	n := ac.nodes[node]
	for i := int(n.edgeStart); i < int(n.edgeStart+n.edgeLen); i++ {
		e := ac.edges[i]
		if e.ch == c {
			return e.next, true
		}
	}
	return 0, false
}

// match returns the smallest insertion index of any pattern found in s.
func (ac *keywordAC) match(s string) (int32, bool) {
	best := ac.rootOwn
	if best == 0 {
		return best, true
	}
	state := int32(0)
	for i := range len(s) {
		c := s[i]
		if state == 0 {
			state = ac.root[c]
		} else {
			for {
				next, ok := ac.child(state, c)
				if ok {
					state = next
					break
				}
				state = ac.nodes[state].fail
				if state == 0 {
					state = ac.root[c]
					break
				}
			}
		}
		if state == 0 {
			continue
		}
		if b := ac.nodes[state].best; b >= 0 && (best < 0 || b < best) {
			best = b
			if best == 0 {
				return best, true
			}
		}
	}
	return best, best >= 0
}

func NewKeywordMatcher[T any]() *KeywordMatcher[T] {
	return &KeywordMatcher[T]{}
}

func (m *KeywordMatcher[T]) Add(keyword string, v T) error {
	keyword = NormalizeDomain(keyword) // fqdn-insensitive and case-insensitive
	m.mu.Lock()
	if m.index == nil {
		m.index = make(map[string]int)
	}
	if i, ok := m.index[keyword]; ok {
		m.entries[i].value = v
	} else {
		m.index[keyword] = len(m.entries)
		m.entries = append(m.entries, keywordEntry[T]{pattern: keyword, value: v})
	}
	m.snapshot.Store(nil)
	m.mu.Unlock()
	return nil
}

func (m *KeywordMatcher[T]) rebuild() *keywordSnapshot[T] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if snap := m.snapshot.Load(); snap != nil {
		return snap
	}
	entries := make([]keywordEntry[T], len(m.entries))
	copy(entries, m.entries)
	snap := &keywordSnapshot[T]{entries: entries}
	if len(entries) > keywordACThreshold {
		snap.ac = newKeywordAC(entries)
	}
	m.snapshot.Store(snap)
	return snap
}

func (m *KeywordMatcher[T]) Match(s string) (v T, ok bool) {
	s = NormalizeDomain(s)
	snap := m.snapshot.Load()
	if snap == nil {
		snap = m.rebuild()
	}
	if snap.ac != nil {
		idx, ok := snap.ac.match(s)
		if !ok {
			var zero T
			return zero, false
		}
		return snap.entries[idx].value, true
	}
	for i := range snap.entries {
		if strings.Contains(s, snap.entries[i].pattern) {
			return snap.entries[i].value, true
		}
	}
	var zero T
	return zero, false
}

func (m *KeywordMatcher[T]) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

// RegexMatcher contains regexp rules. Rules are evaluated in insertion order;
// the first matching rule wins. Match results (including misses) are memoized
// in a bounded, lock-free direct-mapped cache because a regex scan costs
// microseconds while a cache lookup costs tens of nanoseconds.
type RegexMatcher[T any] struct {
	mu       sync.Mutex
	entries  []regexEntry[T] // insertion order, guarded by mu
	index    map[string]int  // expression -> entries index, guarded by mu
	snapshot atomic.Pointer[regexSnapshot[T]]
}

type regexEntry[T any] struct {
	expr  string
	reg   *regexp.Regexp
	value T
}

type regexCacheEntry[T any] struct {
	key   string
	value T
	ok    bool
}

// The regex result cache is a fixed-size direct-mapped table of atomic
// pointers. It bounds memory to 1024 slots (~8 KiB of pointer storage per
// matcher that has regex rules) and allows lock-free concurrent reads/writes.
// A cache miss allocates one entry for the new result; this is intentional so
// hits and misses can be swapped atomically without blocking other queries.
const (
	regexMatchCacheSize = 1024
	regexMatchCacheMask = regexMatchCacheSize - 1
)

var regexMatchCacheSeed = maphash.MakeSeed()

type regexSnapshot[T any] struct {
	entries []regexEntry[T]
	cache   *[regexMatchCacheSize]atomic.Pointer[regexCacheEntry[T]]
}

func NewRegexMatcher[T any]() *RegexMatcher[T] {
	return &RegexMatcher[T]{}
}

func (m *RegexMatcher[T]) Add(expr string, v T) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.index == nil {
		m.index = make(map[string]int)
	}
	if i, ok := m.index[expr]; ok {
		m.entries[i].value = v
		m.snapshot.Store(nil)
		return nil
	}
	reg, err := regexp.Compile(expr)
	if err != nil {
		return err
	}
	m.index[expr] = len(m.entries)
	m.entries = append(m.entries, regexEntry[T]{expr: expr, reg: reg, value: v})
	m.snapshot.Store(nil)
	return nil
}

func (m *RegexMatcher[T]) rebuild() *regexSnapshot[T] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if snap := m.snapshot.Load(); snap != nil {
		return snap
	}
	entries := make([]regexEntry[T], len(m.entries))
	copy(entries, m.entries)
	snap := &regexSnapshot[T]{entries: entries}
	if len(entries) > 0 {
		snap.cache = new([regexMatchCacheSize]atomic.Pointer[regexCacheEntry[T]])
	}
	m.snapshot.Store(snap)
	return snap
}

func (m *RegexMatcher[T]) Match(s string) (v T, ok bool) {
	s = NormalizeDomain(s)
	snap := m.snapshot.Load()
	if snap == nil {
		snap = m.rebuild()
	}
	if len(snap.entries) == 0 {
		var zero T
		return zero, false
	}

	slot := &snap.cache[int(maphash.String(regexMatchCacheSeed, s))&regexMatchCacheMask]
	if e := slot.Load(); e != nil && e.key == s {
		return e.value, e.ok
	}
	for i := range snap.entries {
		e := &snap.entries[i]
		if e.reg.MatchString(s) {
			slot.Store(&regexCacheEntry[T]{key: s, value: e.value, ok: true})
			return e.value, true
		}
	}
	var zero T
	slot.Store(&regexCacheEntry[T]{key: s, ok: false})
	return zero, false
}

func (m *RegexMatcher[T]) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

const (
	MatcherFull    = "full"
	MatcherDomain  = "domain"
	MatcherRegexp  = "regexp"
	MatcherKeyword = "keyword"
)

type MixMatcher[T any] struct {
	defaultMatcher string

	full    *FullMatcher[T]
	domain  *SubDomainMatcher[T]
	regex   *RegexMatcher[T]
	keyword *KeywordMatcher[T]
}

func NewMixMatcher[T any]() *MixMatcher[T] {
	return &MixMatcher[T]{
		full:    NewFullMatcher[T](),
		domain:  NewSubDomainMatcher[T](),
		regex:   NewRegexMatcher[T](),
		keyword: NewKeywordMatcher[T](),
	}
}

func (m *MixMatcher[T]) SetDefaultMatcher(s string) {
	m.defaultMatcher = s
}

func (m *MixMatcher[T]) GetSubMatcher(typ string) WriteableMatcher[T] {
	switch typ {
	case MatcherFull:
		return m.full
	case MatcherDomain:
		return m.domain
	case MatcherRegexp:
		return m.regex
	case MatcherKeyword:
		return m.keyword
	}
	return nil
}

var ErrNodefaultMatcher = errors.New("default matcher is not set")

func (m *MixMatcher[T]) Add(s string, v T) error {
	typ, pattern := m.splitTypeAndPattern(s)
	if len(typ) == 0 {
		if len(m.defaultMatcher) != 0 {
			typ = m.defaultMatcher
		} else {
			return ErrNodefaultMatcher
		}
	}
	sm := m.GetSubMatcher(typ)
	if sm == nil {
		return fmt.Errorf("unsupported match type [%s]", typ)
	}
	return sm.Add(pattern, v)
}

func (m *MixMatcher[T]) Match(s string) (v T, ok bool) {
	for _, matcher := range [...]Matcher[T]{m.full, m.domain, m.regex, m.keyword} {
		if v, ok = matcher.Match(s); ok {
			return v, true
		}
	}
	return
}

func (m *MixMatcher[T]) Len() int {
	sum := 0
	for _, matcher := range [...]interface{ Len() int }{m.full, m.domain, m.regex, m.keyword} {
		if matcher == nil {
			continue
		}
		sum += matcher.Len()
	}
	return sum
}

func (m *MixMatcher[T]) splitTypeAndPattern(s string) (string, string) {
	typ, pattern, ok := utils.SplitString2(s, ":")
	if !ok {
		pattern = s
	}
	return typ, pattern
}
