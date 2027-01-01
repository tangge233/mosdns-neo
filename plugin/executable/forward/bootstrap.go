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

package fastforward

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/pkg/upstream/bootstrap"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
)

func newExecBootstrapResolver(exec sequence.Executable, tag string) bootstrap.Resolver {
	return func(ctx context.Context, fqdn string, qt uint16) (netip.Addr, uint32, error) {
		q := new(dns.Msg)
		q.SetQuestion(dns.Fqdn(fqdn), qt)
		q.Id = dns.Id()
		q.RecursionDesired = true

		qCtx := query_context.NewContext(q)
		ctx = query_context.WithQuerySource(ctx, query_context.QuerySourceBootstrap)
		if err := exec.Exec(ctx, qCtx); err != nil {
			return netip.Addr{}, 0, fmt.Errorf("bootstrap executable %s: %w", tag, err)
		}
		resp := qCtx.R()
		if resp == nil {
			return netip.Addr{}, 0, fmt.Errorf("bootstrap executable %s returned no response", tag)
		}
		return bootstrap.ValidateResponse(fqdn, qt, q, resp)
	}
}
