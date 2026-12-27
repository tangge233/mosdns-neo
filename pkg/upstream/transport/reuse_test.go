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

package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/pool"
)

func Test_ReuseConnTransport(t *testing.T) {
	const idleTimeout = time.Second * 5
	r := require.New(t)

	po := ReuseConnOpts{
		DialContext: func(ctx context.Context) (NetConn, error) {
			return newDummyEchoNetConn(0, 0, 0), nil
		},
		IdleTimeout: idleTimeout,
	}
	rt := NewReuseConnTransport(po)
	defer rt.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	q := new(dns.Msg)
	q.SetQuestion("test.", dns.TypeA)
	queryPayload, err := q.Pack()
	r.NoError(err)
	concurrentQueryNum := 10
	for l := 0; l < 4; l++ {
		wg := new(sync.WaitGroup)
		for i := 0; i < concurrentQueryNum; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := rt.ExchangeContext(ctx, queryPayload)
				if err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if t.Failed() {
			return
		}
	}

	rt.m.Lock()
	connNum := len(rt.conns)
	idledConnNum := len(rt.idleConns)
	rt.m.Unlock()

	r.Equal(0, connNum-idledConnNum, "there should be no active conn")
	r.Equal(concurrentQueryNum, connNum)
	r.Equal(concurrentQueryNum, idledConnNum, "all conn should be in idle status")
}

func Test_ReuseConnTransport_Read_err_and_close(t *testing.T) {
	const idleTimeout = time.Second * 5
	r := require.New(t)

	po := ReuseConnOpts{
		DialContext: func(ctx context.Context) (NetConn, error) {
			return newDummyEchoNetConn(1, 0, 0), nil // 100% read err
		},
		IdleTimeout: idleTimeout,
	}
	rt := NewReuseConnTransport(po)
	defer rt.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	q := new(dns.Msg)
	q.SetQuestion("test.", dns.TypeA)
	queryPayload, err := q.Pack()
	r.NoError(err)

	wg := new(sync.WaitGroup)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := rt.ExchangeContext(ctx, queryPayload)
			r.Error(err)
		}()
		if t.Failed() {
			return
		}
	}
	wg.Wait()

	rt.m.Lock()
	connNum := len(rt.conns)
	idledConnNum := len(rt.idleConns)
	rt.m.Unlock()

	r.Equal(0, connNum)
	r.Equal(0, idledConnNum)
}

func Test_ReuseConnTransport_conn_lose_and_close(t *testing.T) {
	r := require.New(t)
	po := ReuseConnOpts{
		DialContext: func(ctx context.Context) (NetConn, error) {
			return newDummyEchoNetConn(0, time.Second, 0), nil // 100% read timeout
		},
	}
	rt := NewReuseConnTransport(po)
	defer rt.Close()
	rt.testWaitRespTimeout = time.Millisecond * 1

	q := new(dns.Msg)
	q.SetQuestion("test.", dns.TypeA)
	queryPayload, err := q.Pack()
	r.NoError(err)

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond*50)
	defer cancel()
	_, err = rt.ExchangeContext(ctx, queryPayload) // canceled ctx
	r.Error(err)

	time.Sleep(time.Millisecond * 100)

	rt.m.Lock()
	connNum := len(rt.conns)
	idledConnNum := len(rt.idleConns)
	rt.m.Unlock()

	// connection should be closed and removed
	r.Equal(0, connNum)
	r.Equal(0, idledConnNum)
}

func TestReuseConnTransportRandomizesQueryID(t *testing.T) {
	const queries = 8
	c1, c2 := net.Pipe()
	defer c1.Close()

	ids := make(chan uint16, queries)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		defer c2.Close()
		for range queries {
			msg, err := dnsutils.ReadRawMsgFromTCP(c2)
			if err != nil {
				return
			}
			ids <- binary.BigEndian.Uint16(*msg)
			_, err = dnsutils.WriteRawMsgToTCP(c2, *msg)
			pool.ReleaseBuf(msg)
			if err != nil {
				return
			}
		}
	}()

	rt := NewReuseConnTransport(ReuseConnOpts{
		DialContext: func(ctx context.Context) (NetConn, error) { return c1, nil },
		IdleTimeout: time.Minute,
	})
	defer rt.Close()

	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x1234
	queryPayload, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for range queries {
		resp, err := rt.ExchangeContext(ctx, queryPayload)
		if err != nil {
			t.Fatal(err)
		}
		if got := binary.BigEndian.Uint16(*resp); got != q.Id {
			pool.ReleaseBuf(resp)
			t.Fatalf("response message ID = %#x, want %#x", got, q.Id)
		}
		pool.ReleaseBuf(resp)
	}

	randomized := false
	for range queries {
		select {
		case id := <-ids:
			if id != q.Id {
				randomized = true
			}
		case <-time.After(time.Second):
			t.Fatal("server did not observe query")
		}
	}
	if !randomized {
		t.Fatal("upstream query message ID was not randomized")
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("echo server did not exit")
	}
}

func TestReuseConnTransportRejectsUnexpectedResponseID(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c2.Close()

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		defer c2.Close()
		msg, err := dnsutils.ReadRawMsgFromTCP(c2)
		if err != nil {
			return
		}
		binary.BigEndian.PutUint16(*msg, binary.BigEndian.Uint16(*msg)^0xffff)
		_, _ = dnsutils.WriteRawMsgToTCP(c2, *msg)
		pool.ReleaseBuf(msg)
	}()

	rt := NewReuseConnTransport(ReuseConnOpts{
		DialContext: func(ctx context.Context) (NetConn, error) { return c1, nil },
		IdleTimeout: time.Minute,
	})
	defer rt.Close()

	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.Id = 0x1234
	queryPayload, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := rt.ExchangeContext(ctx, queryPayload)
	if resp != nil {
		pool.ReleaseBuf(resp)
	}
	if !errors.Is(err, errUnexpectedResp) {
		t.Fatalf("err = %v, want unexpected response", err)
	}
	rt.m.Lock()
	conns := len(rt.conns)
	rt.m.Unlock()
	if conns != 0 {
		t.Fatalf("connections = %d, want 0", conns)
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("server did not exit")
	}
}
