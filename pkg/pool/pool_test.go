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

package pool

import (
	"sync"
	"testing"
)

func TestGetBufBuckets(t *testing.T) {
	for _, tc := range []struct {
		size    int
		wantCap int
	}{
		{0, 0},
		{1, 1},
		{2, 3},
		{3, 3},
		{4, 7},
		{63, 63},
		{64, 127},
		{1000, 1023},
		{1<<maxPooledBufBit - 1, 1<<maxPooledBufBit - 1},
	} {
		bp := GetBuf(tc.size)
		if len(*bp) != tc.size {
			t.Fatalf("GetBuf(%d) len = %d", tc.size, len(*bp))
		}
		if cap(*bp) != tc.wantCap {
			t.Fatalf("GetBuf(%d) cap = %d, want %d", tc.size, cap(*bp), tc.wantCap)
		}
		ReleaseBuf(bp)
	}
}

func TestGetBufOversizeNotPooled(t *testing.T) {
	size := 1 << maxPooledBufBit
	bp := GetBuf(size)
	if len(*bp) != size || cap(*bp) != size {
		t.Fatalf("oversize buffer len/cap = %d/%d, want %d", len(*bp), cap(*bp), size)
	}
	ReleaseBuf(bp) // must be a no-op
}

func TestGetBufInvalidInput(t *testing.T) {
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("GetBuf(-1) did not panic")
			}
		}()
		GetBuf(-1)
	}()

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("ReleaseBuf with invalid capacity did not panic")
			}
		}()
		b := make([]byte, 1, 5)
		ReleaseBuf(&b)
	}()

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("ReleaseBuf(nil) did not panic")
			}
		}()
		ReleaseBuf(nil)
	}()
}

func TestBufferPoolConcurrent(t *testing.T) {
	const workers = 8
	const iterations = 500
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				size := 1 + (id*97+i)%2048
				bp := GetBuf(size)
				if len(*bp) != size {
					t.Errorf("len = %d, want %d", len(*bp), size)
					return
				}
				b := *bp
				for j := range b {
					b[j] = byte(id)
				}
				for j, v := range b {
					if v != byte(id) {
						t.Errorf("buffer overlap at %d: got %d, want %d", j, v, byte(id))
						return
					}
				}
				ReleaseBuf(bp)
			}
		}(w)
	}
	wg.Wait()
}

func BenchmarkGetBufRelease(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		bp := GetBuf(512)
		(*bp)[0] = 1
		ReleaseBuf(bp)
	}
}
