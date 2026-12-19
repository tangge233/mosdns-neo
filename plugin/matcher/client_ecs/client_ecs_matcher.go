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
 * along with mosdns-neo.  If not, see <https://www.gnu.org/licenses/>.
 */

package client_ecs

import (
	"net/netip"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/matcher/netlist"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"github.com/tangge233/mosdns-neo/plugin/matcher/base_ip"
)

const PluginType = "client_ecs"

func init() {
	sequence.MustRegMatchQuickSetup(PluginType, QuickSetup)
}

func QuickSetup(bq sequence.BQ, s string) (sequence.Matcher, error) {
	return base_ip.NewMatcher(bq, base_ip.ParseQuickSetupArgs(s), matchClientECSAddr)
}

func matchClientECSAddr(qCtx *query_context.Context, m netlist.Matcher) (bool, error) {
	clientOpt := qCtx.ClientOpt()
	if clientOpt == nil {
		return false, nil
	}
	for _, o := range clientOpt.Option {
		ecs, ok := o.(*dns.EDNS0_SUBNET)
		if !ok || ecs == nil || ecs.SourceNetmask == 0 {
			continue
		}
		addr, ok := ecsAddress(ecs)
		if !ok {
			continue
		}
		if m.Match(addr) {
			return true, nil
		}
	}
	return false, nil
}

func ecsAddress(ecs *dns.EDNS0_SUBNET) (netip.Addr, bool) {
	switch ecs.Family {
	case 1, 2:
	default:
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ecs.Address)
	if !ok {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	bits := 32
	if ecs.Family == 1 {
		if !addr.Is4() {
			return netip.Addr{}, false
		}
	} else {
		if !addr.Is6() {
			return netip.Addr{}, false
		}
		bits = 128
	}
	mask := int(ecs.SourceNetmask)
	if mask <= 0 || mask > bits {
		return netip.Addr{}, false
	}
	p := netip.PrefixFrom(addr, mask)
	if !p.IsValid() {
		return netip.Addr{}, false
	}
	return p.Masked().Addr(), true
}
