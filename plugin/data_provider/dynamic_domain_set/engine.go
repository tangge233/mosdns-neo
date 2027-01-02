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

package dynamic_domain_set

import (
	"errors"
	"fmt"
	"strings"

	"github.com/AdguardTeam/urlfilter"
	"github.com/AdguardTeam/urlfilter/filterlist"
	"github.com/AdguardTeam/urlfilter/rules"
)

// snapshot is an immutable AdGuard DNS engine built from one successful load.
// It is published with an atomic pointer swap and never mutated afterwards.
type snapshot struct {
	engine *urlfilter.DNSEngine
	rules  uint64
}

func sourceListID(index int) rules.ListID {
	// ListID 0 is avoided so an unset ID is easy to spot while debugging.
	return rules.ListID(index + 1)
}

// countDNSRules counts rules that the AdGuard DNS engine can use for hostname
// filtering: hosts-style rules and host-level network rules.
func countDNSRules(text string, id rules.ListID) int {
	scanner := filterlist.NewRuleScanner(strings.NewReader(text), id, true)
	count := 0
	for scanner.Scan() {
		rule, _ := scanner.Rule()
		switch r := rule.(type) {
		case *rules.HostRule:
			count++
		case *rules.NetworkRule:
			if r.IsHostLevelNetworkRule() {
				count++
			}
		}
	}
	return count
}

func buildSnapshot(texts []string) (*snapshot, error) {
	lists := make([]filterlist.Interface, 0, len(texts))
	for i, text := range texts {
		lists = append(lists, filterlist.NewString(&filterlist.StringConfig{
			RulesText:      text,
			ID:             sourceListID(i),
			IgnoreCosmetic: true,
		}))
	}
	storage, err := filterlist.NewRuleStorage(lists)
	if err != nil {
		return nil, fmt.Errorf("create rule storage: %w", err)
	}
	engine := urlfilter.NewDNSEngine(storage)
	n := engine.RulesCount()
	if n == 0 {
		return nil, errors.New("no usable DNS rules")
	}
	return &snapshot{engine: engine, rules: n}, nil
}
