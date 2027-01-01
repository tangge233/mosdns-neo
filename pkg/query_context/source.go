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

package query_context

import "context"

// QuerySource identifies what originated a query so metrics can separate
// client traffic from internal background work.
type QuerySource string

const (
	QuerySourceForeground QuerySource = "foreground"
	QuerySourceLazy       QuerySource = "lazy"
	QuerySourceBootstrap  QuerySource = "bootstrap"
)

type querySourceCtxKey struct{}

// WithQuerySource attaches source to ctx. An empty source is treated as
// QuerySourceForeground.
func WithQuerySource(ctx context.Context, source QuerySource) context.Context {
	if source == "" {
		source = QuerySourceForeground
	}
	return context.WithValue(ctx, querySourceCtxKey{}, source)
}

// QuerySourceFromContext returns the source stored in ctx, or
// QuerySourceForeground when none is set.
func QuerySourceFromContext(ctx context.Context) QuerySource {
	if ctx != nil {
		if source, ok := ctx.Value(querySourceCtxKey{}).(QuerySource); ok && source != "" {
			return source
		}
	}
	return QuerySourceForeground
}
