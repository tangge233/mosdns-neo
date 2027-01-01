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
	"math"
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
	if args.LazyUpdateQPS == nil || *args.LazyUpdateQPS != defaultLazyUpdateQPS {
		t.Fatalf("lazy_update_qps = %v, want %v", args.LazyUpdateQPS, defaultLazyUpdateQPS)
	}
	if args.LazyUpdateConcurrent != defaultLazyUpdateConcurrent {
		t.Fatalf("lazy_update_concurrent = %d, want %d", args.LazyUpdateConcurrent, defaultLazyUpdateConcurrent)
	}
	if args.LazyRetryInterval != defaultLazyRetryInterval {
		t.Fatalf("lazy_update_retry_interval = %d, want %d", args.LazyRetryInterval, defaultLazyRetryInterval)
	}
	if args.LazyMaxRetry != defaultLazyMaxRetry {
		t.Fatalf("lazy_max_retry = %d, want %d", args.LazyMaxRetry, defaultLazyMaxRetry)
	}
	if err := args.validate(); err != nil {
		t.Fatalf("args.validate(): %v", err)
	}

	var defaults Args
	defaults.init()
	if defaults.Algorithm != "sieve" {
		t.Fatalf("default algorithm = %q, want sieve", defaults.Algorithm)
	}
	if err := defaults.validate(); err != nil {
		t.Fatalf("defaults.validate(): %v", err)
	}

	var rejected Args
	if err := utils.WeakDecode(map[string]any{"algorithm": "sieve", "unknown_field": 1}, &rejected); err == nil {
		t.Fatal("WeakDecode accepted an unknown field")
	}
}

func TestArgsLazyDecode(t *testing.T) {
	tests := []struct {
		name    string
		input   map[string]any
		wantQPS float64
		wantMax int
	}{
		{"explicit values", map[string]any{
			"lazy_update_qps":            5.5,
			"lazy_update_concurrent":     4,
			"lazy_update_retry_interval": 10,
			"lazy_max_retry":             7,
		}, 5.5, 7},
		{"qps zero disables refresh", map[string]any{"lazy_update_qps": 0}, 0, defaultLazyMaxRetry},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var args Args
			if err := utils.WeakDecode(tt.input, &args); err != nil {
				t.Fatal(err)
			}
			args.init()
			if args.LazyUpdateQPS == nil || *args.LazyUpdateQPS != tt.wantQPS {
				t.Fatalf("lazy_update_qps = %v, want %v", args.LazyUpdateQPS, tt.wantQPS)
			}
			if args.LazyMaxRetry != tt.wantMax {
				t.Fatalf("lazy_max_retry = %d, want %d", args.LazyMaxRetry, tt.wantMax)
			}
			if err := args.validate(); err != nil {
				t.Fatalf("validate(): %v", err)
			}
			c, err := NewCache(&args, Opts{})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if c.lazyUpdateDisabled != (tt.wantQPS == 0) {
				t.Fatalf("lazyUpdateDisabled = %v, want %v", c.lazyUpdateDisabled, tt.wantQPS == 0)
			}
		})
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
		{name: "negative lazy qps", args: &Args{LazyUpdateQPS: ptrFloat(-1)}, wantErr: "lazy_update_qps"},
		{name: "NaN lazy qps", args: &Args{LazyUpdateQPS: ptrFloat(math.NaN())}, wantErr: "lazy_update_qps"},
		{name: "infinite lazy qps", args: &Args{LazyUpdateQPS: ptrFloat(math.Inf(1))}, wantErr: "lazy_update_qps"},
		{name: "too large lazy concurrent", args: &Args{LazyUpdateConcurrent: maxConcurrentLazyUpdates + 1}, wantErr: "lazy_update_concurrent"},
		{name: "too large retry interval", args: &Args{LazyRetryInterval: maxLazyUpdateRetryInterval + 1}, wantErr: "lazy_update_retry_interval"},
		{name: "too large lazy max retry", args: &Args{LazyMaxRetry: maxLazyMaxRetry + 1}, wantErr: "lazy_max_retry"},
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

func ptrFloat(v float64) *float64 { return &v }

func TestArgsValidateZeroLazyBounds(t *testing.T) {
	if err := (&Args{LazyUpdateConcurrent: 0}).validate(); err == nil || !strings.Contains(err.Error(), "lazy_update_concurrent") {
		t.Fatalf("validate() error = %v, want lazy_update_concurrent", err)
	}
	if err := (&Args{
		LazyUpdateConcurrent: defaultLazyUpdateConcurrent,
		LazyRetryInterval:    0,
	}).validate(); err == nil || !strings.Contains(err.Error(), "lazy_update_retry_interval") {
		t.Fatalf("validate() error = %v, want lazy_update_retry_interval", err)
	}
	if err := (&Args{
		LazyUpdateConcurrent: defaultLazyUpdateConcurrent,
		LazyRetryInterval:    defaultLazyRetryInterval,
		LazyMaxRetry:         0,
	}).validate(); err == nil || !strings.Contains(err.Error(), "lazy_max_retry") {
		t.Fatalf("validate() error = %v, want lazy_max_retry", err)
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
