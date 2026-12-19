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

package qclass

import (
	"github.com/tangge233/mosdns-neo/pkg/query_context"
	"github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	"github.com/tangge233/mosdns-neo/plugin/matcher/base_int"
)

const PluginType = "qclass"

func init() {
	sequence.MustRegMatchQuickSetup(PluginType, base_int.QuickSetup(matchQClass))
}

func matchQClass(qCtx *query_context.Context, m base_int.IntMatcher) (bool, error) {
	for _, question := range qCtx.Q().Question {
		if m.Has(int(question.Qclass)) {
			return true, nil
		}
	}
	return false, nil
}
