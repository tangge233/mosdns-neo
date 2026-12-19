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

package plugin

// data providers
import (
	// data provider
	_ "github.com/tangge233/mosdns-neo/plugin/data_provider/domain_set"
	_ "github.com/tangge233/mosdns-neo/plugin/data_provider/ip_set"

	// matcher
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/client_ecs"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/client_ip"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/cname"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/env"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/has_resp"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/has_wanted_ans"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/ptr_ip"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/qclass"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/qname"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/qtype"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/random"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/rcode"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/resp_ip"
	_ "github.com/tangge233/mosdns-neo/plugin/matcher/string_exp"

	// executable
	_ "github.com/tangge233/mosdns-neo/plugin/executable/arbitrary"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/black_hole"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/cache"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/debug_print"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/drop_resp"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/dual_selector"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/ecs_handler"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/forward"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/forward_edns0opt"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/hosts"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/ipset"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/metrics_collector"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/nftset"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/query_summary"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/rate_limiter"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/redirect"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/reverse_lookup"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/sequence"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/sequence/fallback"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/sleep"
	_ "github.com/tangge233/mosdns-neo/plugin/executable/ttl"

	// executable and matcher
	_ "github.com/tangge233/mosdns-neo/plugin/mark"

	// server
	_ "github.com/tangge233/mosdns-neo/plugin/server/http_server"
	_ "github.com/tangge233/mosdns-neo/plugin/server/quic_server"
	_ "github.com/tangge233/mosdns-neo/plugin/server/tcp_server"
	_ "github.com/tangge233/mosdns-neo/plugin/server/udp_server"
)
