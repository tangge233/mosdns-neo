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

package qname_matcher

import (
	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/pkg/matcher/domain"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"github.com/tangge233/mosdns-neo/plugin/matcher/base_domain"
)

const PluginType = "cname"

func init() {
	sequence.MustRegMatchQuickSetup(PluginType, QuickSetup)
}

type Args = base_domain.Args

func QuickSetup(bq sequence.BQ, s string) (sequence.Matcher, error) {
	return base_domain.NewMatcher(bq, base_domain.ParseQuickSetupArgs(s), matchCName)
}

func matchCName(qCtx *query_context.Context, m domain.Matcher[struct{}]) (bool, error) {
	r := qCtx.R()
	if r == nil {
		return false, nil
	}
	for _, rr := range r.Answer {
		if cname, ok := rr.(*dns.CNAME); ok {
			if _, ok := m.Match(cname.Target); ok {
				return true, nil
			}
		}
	}
	return false, nil
}
