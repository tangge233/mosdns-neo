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

package sequence

import (
	"reflect"
	"testing"

	"github.com/tangge233/mosdns-neo/pkg/utils"
)

func Test_parseExec(t *testing.T) {

	tests := []struct {
		name     string
		args     string
		wantTag  string
		wantTyp  string
		wantArgs string
	}{
		{"", " $t1   a 1  ", "t1", "", "a 1"},
		{"", " typ   a 1  ", "", "typ", "a 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotTag, gotTyp, gotArgs := parseExec(tt.args)
			if gotTag != tt.wantTag {
				t.Errorf("parseExec() gotTag = %v, want %v", gotTag, tt.wantTag)
			}
			if gotTyp != tt.wantTyp {
				t.Errorf("parseExec() gotTyp = %v, want %v", gotTyp, tt.wantTyp)
			}
			if gotArgs != tt.wantArgs {
				t.Errorf("parseExec() gotArgs = %v, want %v", gotArgs, tt.wantArgs)
			}
		})
	}
}

func TestParseArgsExecList(t *testing.T) {
	got := parseArgs(RuleArgs{Exec: []string{"$t1 a 1", " typ  a 1 "}})
	want := []ExecConfig{
		{Tag: "t1", Args: "a 1"},
		{Type: "typ", Args: "a 1"},
	}
	if !reflect.DeepEqual(got.Execs, want) {
		t.Errorf("parseArgs() Execs = %+v, want %+v", got.Execs, want)
	}
}

func TestRuleArgsExecDecode(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
		want  []string
	}{
		{
			name:  "scalar string",
			input: map[string]any{"exec": "$forward up1 up2"},
			want:  []string{"$forward up1 up2"},
		},
		{
			name:  "string list",
			input: map[string]any{"exec": []any{"prefer_ipv4", "$something"}},
			want:  []string{"prefer_ipv4", "$something"},
		},
		{
			name:  "missing",
			input: map[string]any{},
			want:  nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got RuleArgs
			if err := utils.WeakDecode(tt.input, &got); err != nil {
				t.Fatal(err)
			}
			if tt.want == nil {
				if len(got.Exec) != 0 {
					t.Errorf("Exec = %v, want empty", got.Exec)
				}
				return
			}
			if !reflect.DeepEqual(got.Exec, tt.want) {
				t.Errorf("Exec = %v, want %v", got.Exec, tt.want)
			}
		})
	}
}

func Test_parseMatch(t *testing.T) {
	tests := []struct {
		name string
		args string
		want MatchConfig
	}{
		{"", " $m1  a 1 ", MatchConfig{
			Tag:     "m1",
			Type:    "",
			Args:    "a 1",
			Reverse: false,
		}},
		{"", " ! typ  a 1 ", MatchConfig{
			Tag:     "",
			Type:    "typ",
			Args:    "a 1",
			Reverse: true,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseMatch(tt.args); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseMatch() = %v, want %v", got, tt.want)
			}
		})
	}
}
