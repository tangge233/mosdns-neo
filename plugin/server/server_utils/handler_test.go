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

package server_utils

import (
	"context"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/mlog"
	"github.com/tangge233/mosdns-neo/pkg/pool"
	"github.com/tangge233/mosdns-neo/pkg/server"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/sleep"
)

func TestNewHandlerUsesConfiguredQueryTimeout(t *testing.T) {
	m, err := coremain.NewMosdnsNeo(&coremain.Config{
		Log:          mlog.LogConfig{Level: "error"},
		QueryTimeout: 1,
		Plugins: []coremain.PluginConfig{{
			Tag:  "slow_entry",
			Type: "sleep",
			Args: map[string]any{"duration": 5000},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		m.GetSafeClose().SendCloseSignal(nil)
		_ = m.GetSafeClose().WaitClosed()
	}()

	h, err := NewHandler(coremain.NewBP("udp", m), "slow_entry")
	if err != nil {
		t.Fatal(err)
	}
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	packer := server.PayloadPacker{Msg: pool.PackBuffer, Wire: pool.CopyBuffer}
	start := time.Now()
	payload := h.Handle(context.Background(), q, server.QueryMeta{FromUDP: true}, packer)
	elapsed := time.Since(start)
	if payload == nil {
		t.Fatal("Handle returned nil")
	}
	defer pool.ReleaseBuf(payload)
	if elapsed > 3*time.Second {
		t.Fatalf("elapsed = %v, want query_timeout=1s to abort before 3s", elapsed)
	}
	r := new(dns.Msg)
	if err := r.Unpack(*payload); err != nil {
		t.Fatal(err)
	}
	if r.Rcode != dns.RcodeServerFailure {
		t.Fatalf("rcode = %d, want SERVFAIL", r.Rcode)
	}
}

func TestNewHandlerMissingEntry(t *testing.T) {
	m := coremain.NewTestMosdnsNeoWithPlugins(map[string]any{})
	if _, err := NewHandler(coremain.NewBP("udp", m), "missing"); err == nil {
		t.Fatal("NewHandler succeeded for missing entry")
	}
}
