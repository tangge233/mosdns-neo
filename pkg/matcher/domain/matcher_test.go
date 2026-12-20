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
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func assertFunc[T any](t *testing.T, m Matcher[T]) func(domain string, wantBool bool, wantV any) {
	return func(domain string, wantBool bool, wantV any) {
		t.Helper()
		v, ok := m.Match(domain)
		if ok != wantBool {
			t.Fatalf("%s, wantBool = %v, got = %v", domain, wantBool, ok)
		}

		if !reflect.DeepEqual(v, wantV) {
			t.Fatalf("%s, wantV = %v, got = %v", domain, wantV, v)
		}
	}
}

type aStr struct {
	s string
}

func s(str string) *aStr {
	return &aStr{s: str}
}

func (a *aStr) Append(v any) {
	a.s = a.s + v.(*aStr).s
}

func TestDomainMatcher(t *testing.T) {
	m := NewSubDomainMatcher[any]()
	add := func(domain string, v any) {
		m.Add(domain, v)
	}
	assert := assertFunc[any](t, m)

	add("cn", nil)
	assertInt(t, 1, m.Len())
	assert("cn", true, nil)
	assert("a.cn.", true, nil)
	assert("a.com", false, nil)
	add("a.b.com", nil)
	assertInt(t, 2, m.Len())
	assert("a.b.com.", true, nil)
	assert("q.w.e.r.a.b.com.", true, nil)
	assert("b.com.", false, nil)

	// test replace
	add("append", 0)
	assertInt(t, 3, m.Len())
	assert("append.", true, 0)
	add("append.", 1)
	assert("append.", true, 1)
	add("append", nil)
	assert("append.", true, nil)

	// test sub domain
	add("sub", 1)
	assertInt(t, 4, m.Len())
	add("a.sub", 2)
	assertInt(t, 5, m.Len())
	assert("sub", true, 1)
	assert("b.sub", true, 1)
	assert("a.sub", true, 2)
	assert("a.a.sub", true, 2)

	// test case-insensitive
	add("UPpER", 1)
	assert("LowER.Upper", true, 1)

	// root match
	add(".", 9)
	assert("any.domain", true, 9)
}

func assertInt(t testing.TB, want, got int) {
	t.Helper()
	if want != got {
		t.Errorf("assertion failed: want %d, got %d", want, got)
	}
}

func Test_FullMatcher(t *testing.T) {
	m := NewFullMatcher[any]()
	assert := assertFunc[any](t, m)
	add := func(domain string, v any) {
		m.Add(domain, v)
	}

	add("cn", nil)
	assert("cn", true, nil)
	assert("a.cn", false, nil)
	add("test.test", nil)
	assert("test.test", true, nil)
	assert("test.a.test", false, nil)

	// test replace
	add("append", 0)
	assert("append", true, 0)
	add("append", 1)
	assert("append", true, 1)
	add("append", nil)
	assert("append", true, nil)

	assertInt(t, m.Len(), 3)

	// test case-insensitive
	add("UPpER", 1)
	assert("Upper", true, 1)
}

func Test_KeywordMatcher(t *testing.T) {
	m := NewKeywordMatcher[any]()
	add := func(domain string, v any) {
		m.Add(domain, v)
	}

	assert := assertFunc[any](t, m)

	add("123", s("a"))
	assert("123456.cn", true, s("a"))
	assert("111123.com", true, s("a"))
	assert("111111.cn", false, nil)
	add("example.com", nil)
	assert("sub.example.com", true, nil)
	assert("example_sub.com", false, nil)

	// test replace
	add("append", 0)
	assert("append", true, 0)
	add("append", 1)
	assert("append", true, 1)
	add("append", nil)
	assert("append", true, nil)

	assertInt(t, m.Len(), 3)

	// test case-insensitive
	add("UPpER", 1)
	assert("L.Upper.U", true, 1)
}

func Test_RegexMatcher(t *testing.T) {
	m := NewRegexMatcher[any]()
	add := func(expr string, v any, wantErr bool) {
		err := m.Add(expr, v)
		if (err != nil) != wantErr {
			t.Fatalf("%s: want err %v, got %v", expr, wantErr, err != nil)
		}
	}

	assert := assertFunc[any](t, m)

	expr := "^github-production-release-asset-[0-9a-za-z]{6}\\.s3\\.amazonaws\\.com$"
	add(expr, nil, false)
	assert("github-production-release-asset-000000.s3.amazonaws.com", true, nil)
	assert("github-production-release-asset-aaaaaa.s3.amazonaws.com", true, nil)
	assert("github-production-release-asset-aa.s3.amazonaws.com", false, nil)
	assert("prefix_github-production-release-asset-000000.s3.amazonaws.com", false, nil)
	assert("github-production-release-asset-000000.s3.amazonaws.com.suffix", false, nil)

	expr = "^example"
	add(expr, nil, false)
	assert("example.com", true, nil)
	assert("sub.example.com", false, nil)

	// test replace
	add("append", 0, false)
	assert("append", true, 0)
	add("append", 1, false)
	assert("append", true, 1)
	add("append", nil, false)
	assert("append", true, nil)

	expr = "*"
	add(expr, nil, true)
}

func TestKeywordMatcherOrderAndThreshold(t *testing.T) {
	// Exercise the slice backend (below threshold), the exact boundary, and
	// the Aho-Corasick backend (above threshold).
	for _, n := range []int{8, keywordACThreshold, keywordACThreshold + 8} {
		t.Run(fmt.Sprintf("rules_%d", n), func(t *testing.T) {
			m := NewKeywordMatcher[string]()
			for i := range n {
				kw := fmt.Sprintf("kw%03dunique", i)
				if err := m.Add(kw, kw); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Add("ads", "first"); err != nil {
				t.Fatal(err)
			}
			if err := m.Add("adsystem", "second"); err != nil {
				t.Fatal(err)
			}
			// Both patterns match; the earliest inserted one must win for
			// both backends.
			if v, ok := m.Match("sub.adsystem.example"); !ok || v != "first" {
				t.Fatalf("overlap match = (%v, %v), want (first, true)", v, ok)
			}
			for i := range n {
				kw := fmt.Sprintf("kw%03dunique", i)
				if v, ok := m.Match("x." + kw + ".example"); !ok || v != kw {
					t.Fatalf("keyword %s match = (%v, %v)", kw, v, ok)
				}
			}
			if _, ok := m.Match("api.service.example"); ok {
				t.Fatal("unexpected match")
			}
			// Updating the value invalidates snapshots for both backends.
			if err := m.Add("ads", "updated"); err != nil {
				t.Fatal(err)
			}
			if v, ok := m.Match("sub.adsystem.example"); !ok || v != "updated" {
				t.Fatalf("updated match = (%v, %v), want (updated, true)", v, ok)
			}
			if got, want := m.Len(), n+2; got != want {
				t.Fatalf("Len() = %d, want %d", got, want)
			}
		})
	}

	// Empty keyword matches every domain, but an earlier rule still wins.
	for _, emptyFirst := range []bool{false, true} {
		m := NewKeywordMatcher[string]()
		if emptyFirst {
			m.Add("", "empty")
			m.Add("example", "example")
		} else {
			m.Add("example", "example")
			m.Add("", "empty")
		}
		want := "example"
		if emptyFirst {
			want = "empty"
		}
		if v, ok := m.Match("example.com"); !ok || v != want {
			t.Fatalf("emptyFirst=%v: match = (%v, %v), want (%s, true)", emptyFirst, v, ok, want)
		}
		if v, ok := m.Match("other.com"); !ok || v != "empty" {
			t.Fatalf("emptyFirst=%v: empty pattern match = (%v, %v)", emptyFirst, v, ok)
		}
	}
}

func TestRegexMatcherOrderAndCache(t *testing.T) {
	m := NewRegexMatcher[string]()
	if err := m.Add("^ads", "first"); err != nil {
		t.Fatal(err)
	}
	if err := m.Add("ads$", "second"); err != nil {
		t.Fatal(err)
	}
	if v, ok := m.Match("ads"); !ok || v != "first" {
		t.Fatalf("overlap match = (%v, %v), want (first, true)", v, ok)
	}
	if err := m.Add("^ads", "updated"); err != nil {
		t.Fatal(err)
	}
	if v, ok := m.Match("ads"); !ok || v != "updated" {
		t.Fatalf("updated match = (%v, %v), want (updated, true)", v, ok)
	}
	if v, ok := m.Match("x.ads"); !ok || v != "second" {
		t.Fatalf("second pattern match = (%v, %v), want (second, true)", v, ok)
	}

	// Fill the direct-mapped cache with many distinct names and verify hits
	// and collisions still return the correct result.
	for i := range 3000 {
		name := fmt.Sprintf("host%04d.example.org", i)
		if _, ok := m.Match(name); ok {
			t.Fatalf("unexpected match for %s", name)
		}
		if _, ok := m.Match(name); ok {
			t.Fatalf("unexpected cached match for %s", name)
		}
	}
	if v, ok := m.Match("ads"); !ok || v != "updated" {
		t.Fatalf("final match = (%v, %v), want (updated, true)", v, ok)
	}
}

func TestMatchersConcurrentAddAndMatch(t *testing.T) {
	kw := NewKeywordMatcher[string]()
	if err := kw.Add("stable", "stable"); err != nil {
		t.Fatal(err)
	}
	re := NewRegexMatcher[string]()
	if err := re.Add("^stable\\.example$", "stable"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if v, ok := kw.Match("stable.example"); !ok || v != "stable" {
					t.Errorf("keyword match = (%v, %v)", v, ok)
					return
				}
				if v, ok := re.Match("stable.example"); !ok || v != "stable" {
					t.Errorf("regex match = (%v, %v)", v, ok)
					return
				}
			}
		}()
	}

	for i := range 100 {
		if err := kw.Add(fmt.Sprintf("extra%03d", i), "extra"); err != nil {
			t.Error(err)
		}
		if err := re.Add(fmt.Sprintf("^extra%03d\\.example$", i), "extra"); err != nil {
			t.Error(err)
		}
		// Ensure rebuilds happen concurrently with Matches.
		if i%10 == 0 {
			kw.Match("stable.example")
			re.Match("stable.example")
		}
	}
	close(stop)
	wg.Wait()
}

func TestKeywordMatcherMatchesBruteForce(t *testing.T) {
	patterns := []string{
		"ads", "ad", "adsystem", ".", "tracker", "track", "ck", "er",
		"example", "ample", "com", "c", "o", "m", "a", "bc", "abc",
		"cn", "sub.example", "s", "ub", "b", "x", "yz", "xyz", "zz",
	}
	for range 20 {
		patterns = append(patterns, fmt.Sprintf("filler%02dxyz", len(patterns)))
	}
	qnames := []string{
		"sub.adsystem.example.com",
		"api.service.example.org",
		"tracker123.example.com",
		"a.bc.com",
		"zz.xyz.cn",
		"no-match.invalid",
		"",
	}

	m := NewKeywordMatcher[string]()
	bruteForce := func(s string) (string, bool) {
		s = NormalizeDomain(s)
		for _, p := range patterns {
			norm := NormalizeDomain(p)
			if strings.Contains(s, norm) {
				return norm, true
			}
		}
		return "", false
	}
	for _, p := range patterns {
		if err := m.Add(p, NormalizeDomain(p)); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range qnames {
		wantV, wantOK := bruteForce(q)
		gotV, gotOK := m.Match(q)
		if gotOK != wantOK || (gotOK && gotV != wantV) {
			t.Fatalf("Match(%q) = (%q, %v), want (%q, %v)", q, gotV, gotOK, wantV, wantOK)
		}
	}
}
