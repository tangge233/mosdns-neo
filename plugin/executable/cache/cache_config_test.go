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
	"strings"
	"testing"

	"github.com/tangge233/mosdns-neo/pkg/utils"
)

func TestParseEvictionKind(t *testing.T) {
	tests := []struct {
		input    string
		wantKind evictionKind
		wantErr  string
	}{
		{input: "", wantKind: evictionSieve},
		{input: "sieve", wantKind: evictionSieve},
		{input: "SIEVE", wantKind: evictionSieve},
		{input: "clock", wantKind: evictionClock},
		{input: "wtinylfu", wantKind: evictionWTinyLFU},
		{input: "arc", wantErr: "ARC is not supported"},
		{input: "lru", wantErr: "invalid algorithm"},
	}
	for _, tt := range tests {
		kind, err := parseEvictionKind(tt.input)
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("parseEvictionKind(%q) error = %v, want %q", tt.input, err, tt.wantErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseEvictionKind(%q): %v", tt.input, err)
		}
		if kind != tt.wantKind {
			t.Fatalf("parseEvictionKind(%q) = %v, want %v", tt.input, kind, tt.wantKind)
		}
	}
}

func TestArgsDefaultsAndDecode(t *testing.T) {
	var args Args
	if err := utils.WeakDecode(map[string]any{
		"algorithm":      "wtinylfu",
		"lazy_cache_ttl": 60,
	}, &args); err != nil {
		t.Fatal(err)
	}
	args.init()
	if args.Size != 1024 {
		t.Fatalf("default size = %d, want 1024", args.Size)
	}
	if args.DumpInterval != 600 {
		t.Fatalf("default dump interval = %d, want 600", args.DumpInterval)
	}
	if args.Algorithm != "wtinylfu" {
		t.Fatalf("algorithm = %q, want wtinylfu", args.Algorithm)
	}
	if args.LazyCacheTTL != 60 {
		t.Fatalf("lazy_cache_ttl = %d, want 60", args.LazyCacheTTL)
	}

	var defaults Args
	defaults.init()
	if defaults.Algorithm != "sieve" {
		t.Fatalf("default algorithm = %q, want sieve", defaults.Algorithm)
	}

	var rejected Args
	if err := utils.WeakDecode(map[string]any{"algorithm": "sieve", "unknown_field": 1}, &rejected); err == nil {
		t.Fatal("WeakDecode accepted an unknown field")
	}
}

func TestNewCacheRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		args    *Args
		wantErr string
	}{
		{name: "arc rejected", args: &Args{Algorithm: "arc"}, wantErr: "ARC is not supported"},
		{name: "unknown algorithm", args: &Args{Algorithm: "lru"}, wantErr: "invalid algorithm"},
		{name: "negative lazy ttl", args: &Args{LazyCacheTTL: -1}, wantErr: "lazy_cache_ttl"},
		{name: "lazy ttl too large", args: &Args{LazyCacheTTL: int(maxCacheTTLSeconds + 1)}, wantErr: "lazy_cache_ttl"},
		{name: "dump interval too large", args: &Args{DumpInterval: int(maxCacheTTLSeconds + 1)}, wantErr: "dump_interval"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := NewCache(tt.args, Opts{})
			if err == nil {
				_ = c.Close()
				t.Fatalf("NewCache succeeded, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestNewCacheValidAlgorithms(t *testing.T) {
	for _, name := range []string{"", "clock", "sieve", "wtinylfu"} {
		t.Run("alg-"+name, func(t *testing.T) {
			c, err := NewCache(&Args{Size: 1024, Algorithm: name}, Opts{})
			if err != nil {
				t.Fatalf("NewCache(%q): %v", name, err)
			}
			defer c.Close()
		})
	}
}
