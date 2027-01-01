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

package coremain

import (
	"fmt"
	"time"

	"github.com/tangge233/mosdns-neo/mlog"
)

// DefaultMaxJumpDepth is the default limit for nested sequence jump/goto calls
// within one top-level execution.
const DefaultMaxJumpDepth = 64

// DefaultQueryTimeout is the default timeout in seconds for one base query
// cycle (server handler, forward exchange and cache lazy refresh).
const DefaultQueryTimeout = 10

// maxQueryTimeout bounds the configurable query timeout in seconds so a
// misconfiguration cannot pin goroutines and connections indefinitely.
const maxQueryTimeout = 300

type Config struct {
	Log     mlog.LogConfig `yaml:"log"`
	Include []string       `yaml:"include"`
	Plugins []PluginConfig `yaml:"plugins"`
	API     APIConfig      `yaml:"api"`

	// MaxJumpDepth limits nested jump/goto calls across sequence chains for
	// one top-level execution. Zero uses DefaultMaxJumpDepth.
	MaxJumpDepth int `yaml:"max_jump_depth"`

	// QueryTimeout limits one base query cycle in seconds. Zero uses
	// DefaultQueryTimeout.
	QueryTimeout int `yaml:"query_timeout"`
}

func resolveQueryTimeout(v int) (time.Duration, error) {
	if v < 0 || v > maxQueryTimeout {
		return 0, fmt.Errorf("invalid query_timeout %d: must be in [0, %d]", v, maxQueryTimeout)
	}
	if v == 0 {
		v = DefaultQueryTimeout
	}
	return time.Duration(v) * time.Second, nil
}

func resolveMaxJumpDepth(v int) (int, error) {
	if v < 0 {
		return 0, fmt.Errorf("invalid max_jump_depth %d: must be >= 0", v)
	}
	if v == 0 {
		return DefaultMaxJumpDepth, nil
	}
	return v, nil
}

// PluginConfig represents a plugin config
type PluginConfig struct {
	// Tag for this plugin. Optional. If omitted, this plugin will
	// be registered with a random tag.
	Tag string `yaml:"tag"`

	// Type, required.
	Type string `yaml:"type"`

	// Args, might be required by some plugins.
	// The type of Args is depended on RegNewPluginFunc.
	// If it's a map[string]any, it will be converted by mapstruct.
	Args any `yaml:"args"`
}

type APIConfig struct {
	HTTP string `yaml:"http"`
	// AllowPublic disables the default private-network-only access check for
	// the API server. Only enable it when the API is otherwise protected.
	AllowPublic bool `yaml:"allow_public"`
}
