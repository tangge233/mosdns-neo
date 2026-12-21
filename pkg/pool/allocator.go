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
	"math/bits"
	"sync"
)

const (
	// maxPooledBufBit is the largest bucket whose buffers have capacity
	// (1<<maxPooledBufBit)-1. Larger requests are allocated directly and are
	// not returned to the pool.
	maxPooledBufBit = 20
)

var bufPools [maxPooledBufBit + 1]sync.Pool

// GetBuf returns a buffer whose length is size and whose capacity is the
// smallest (2^n)-1 bucket that fits. Buffers that fit in a pool bucket are
// reused across calls. Callers must release the returned pointer with
// ReleaseBuf when done.
//
// The returned slice is not zeroed.
func GetBuf(size int) *[]byte {
	if size < 0 {
		panic("pool: negative buffer size")
	}
	bit := bits.Len(uint(size))
	if bit > maxPooledBufBit {
		b := make([]byte, size)
		return &b
	}
	if bp, ok := bufPools[bit].Get().(*[]byte); ok {
		*bp = (*bp)[:size]
		return bp
	}
	b := make([]byte, size, (1<<bit)-1)
	return &b
}

// ReleaseBuf returns a buffer obtained from GetBuf to the pool. Buffers with
// a non-pool bucket capacity are ignored. Releasing a buffer with an invalid
// capacity panics; the caller must not release the same buffer more than once.
func ReleaseBuf(bp *[]byte) {
	if bp == nil {
		panic("pool: release nil buffer")
	}
	c := cap(*bp)
	bit := bits.Len(uint(c))
	if bit > maxPooledBufBit {
		return
	}
	if c != (1<<bit)-1 {
		panic("pool: invalid buffer capacity")
	}
	bufPools[bit].Put(bp)
}
