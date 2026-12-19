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

package ptr_ip

import (
	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/dnsutils"
	"github.com/tangge233/mosdns-neo/pkg/matcher/netlist"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"github.com/tangge233/mosdns-neo/plugin/matcher/base_ip"
)

const PluginType = "ptr_ip"

func init() {
	sequence.MustRegMatchQuickSetup(PluginType, QuickSetup)
}

type Args = base_ip.Args

func QuickSetup(bq sequence.BQ, s string) (sequence.Matcher, error) {
	return base_ip.NewMatcher(bq, base_ip.ParseQuickSetupArgs(s), MatchQueryPtrIP)
}

func MatchQueryPtrIP(qCtx *query_context.Context, m netlist.Matcher) (bool, error) {
	q := qCtx.Q()
	for _, question := range q.Question {
		if question.Qtype == dns.TypePTR {
			addr, _ := dnsutils.ParsePTRQName(question.Name) // Ignore parse error.
			if addr.IsValid() && m.Match(addr) {
				return true, nil
			}
		}
	}
	return false, nil
}
