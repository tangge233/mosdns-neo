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
	"context"
	"errors"
	"testing"

	"github.com/miekg/dns"
	"github.com/tangge233/mosdns-neo/coremain"
	"github.com/tangge233/mosdns-neo/pkg/query_context"
)

type dummy struct {
	matched    bool
	wantErr    error
	wantR      *dns.Msg
	dropR      bool
	wantReturn bool
}

func (d *dummy) Match(ctx context.Context, qCtx *query_context.Context) (bool, error) {
	if d.wantErr != nil {
		return false, d.wantErr
	}
	return d.matched, nil
}

func (d *dummy) Exec(ctx context.Context, qCtx *query_context.Context, next ChainWalker) error {
	if d.wantErr != nil {
		return d.wantErr
	}
	if d.wantR != nil {
		qCtx.SetResponse(d.wantR)
	}
	if d.dropR {
		qCtx.SetResponse(nil)
	}
	if d.wantReturn {
		return nil
	}
	return next.ExecNext(ctx, qCtx)
}

func preparePlugins(p map[string]any) {
	p["target"] = &dummy{wantR: new(dns.Msg)}
	p["err"] = &dummy{wantErr: errors.New("err")}
	p["drop"] = &dummy{dropR: true}
	p["nop"] = &dummy{}
	p["true"] = &dummy{matched: true}
	p["false"] = &dummy{matched: false}
}

func Test_sequence_Exec(t *testing.T) {
	tests := []struct {
		name       string
		ra         []RuleArgs
		ra2        []RuleArgs
		wantErr    bool
		wantTarget bool
	}{
		{
			name: "exec",
			ra: []RuleArgs{
				{Exec: []string{"$nop"}},
				{Exec: []string{"$target"}},
				{Exec: []string{"return"}},
				{Exec: []string{"$err"}}, // skipped
			},
			wantErr:    false,
			wantTarget: true,
		},
		{
			name: "match",
			ra: []RuleArgs{
				{
					Matches: []string{"$true", "$false", "$err"}, // skip following matches when false
					Exec:    []string{"$err"},                    // skip exec when false
				},
				{
					Matches: []string{"$false", "$err"},
					Exec:    []string{"$err"},
				},
				{
					Matches: []string{"$true", "$true"},
					Exec:    []string{"$target"},
				},
			},
			wantErr:    false,
			wantTarget: true,
		},
		{
			name: "goto return",
			ra: []RuleArgs{
				{Exec: []string{"goto seq2"}},
				{Exec: []string{"$err"}}, // goto skips fallowing nodes.
			},
			ra2: []RuleArgs{
				{Exec: []string{"$target"}},
				{Exec: []string{"return"}},
				{Exec: []string{"$err"}}, // return skips fallowing nodes.
			},
			wantErr:    false,
			wantTarget: true,
		},
		{
			name: "jump return",
			ra: []RuleArgs{
				{Exec: []string{"jump seq2"}},
				{Exec: []string{"$target"}},
			},
			ra2: []RuleArgs{
				{Exec: []string{"$nop"}},
				{Exec: []string{"return"}},
				{Exec: []string{"$err"}},
			},
			wantErr:    false,
			wantTarget: true,
		},
		{
			name: "jump accept",
			ra: []RuleArgs{
				{Exec: []string{"jump seq2"}},
				{Exec: []string{"$err"}}, // accepted in seq2, skipped
			},
			ra2: []RuleArgs{
				{Exec: []string{"$target"}},
				{Exec: []string{"accept"}},
				{Exec: []string{"$err"}},
			},
			wantErr:    false,
			wantTarget: true,
		},
		{
			name: "jump end",
			ra: []RuleArgs{
				{Exec: []string{"jump seq2"}},
				{Exec: []string{"$target"}},
			},
			ra2: []RuleArgs{
				{Exec: []string{"$nop"}},
			},
			wantErr:    false,
			wantTarget: true,
		},
		{
			name: "reject",
			ra: []RuleArgs{
				{Exec: []string{"reject"}},
				{Exec: []string{"$err"}}, // skipped
			},
			wantErr:    false,
			wantTarget: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := make(map[string]any)
			m := coremain.NewTestMosdnsNeoWithPlugins(ps)
			preparePlugins(ps)
			if len(tt.ra2) > 0 {
				s, err := NewSequence(coremain.NewBP("test", m), tt.ra2)
				if err != nil {
					t.Fatal(err)
				}
				ps["seq2"] = s
			}
			s, err := NewSequence(coremain.NewBP("test", m), tt.ra)
			if err != nil {
				t.Fatal(err)
			}
			qCtx := query_context.NewContext(new(dns.Msg))
			if err := s.Exec(context.Background(), qCtx); (err != nil) != tt.wantErr {
				t.Errorf("Exec() error = %v, wantErr %v", err, tt.wantErr)
			}
			if getTarget := qCtx.R() != nil; getTarget != tt.wantTarget {
				t.Errorf("Exec() getTarget = %v, wantTarget %v", getTarget, tt.wantTarget)
			}
		})
	}
}

func Test_sequence_ExecList(t *testing.T) {
	t.Run("order and recursive continuation", func(t *testing.T) {
		ps := make(map[string]any)
		m := coremain.NewTestMosdnsNeoWithPlugins(ps)
		var order []string
		for _, tag := range []string{"a", "b", "c"} {
			tag := tag
			ps[tag] = ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
				order = append(order, tag)
				return nil
			})
		}
		ps["r"] = RecursiveExecutableFunc(func(ctx context.Context, qCtx *query_context.Context, next ChainWalker) error {
			order = append(order, "r-before")
			if err := next.ExecNext(ctx, qCtx); err != nil {
				return err
			}
			order = append(order, "r-after")
			return nil
		})
		s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
			{Exec: []string{"$a", "$r", "$b"}},
			{Exec: []string{"$c"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
			t.Fatal(err)
		}
		want := []string{"a", "r-before", "b", "c", "r-after"}
		if len(order) != len(want) {
			t.Fatalf("order = %v, want %v", order, want)
		}
		for i := range want {
			if order[i] != want[i] {
				t.Fatalf("order = %v, want %v", order, want)
			}
		}
	})

	t.Run("recursive without next stops list and following rules", func(t *testing.T) {
		ps := make(map[string]any)
		m := coremain.NewTestMosdnsNeoWithPlugins(ps)
		var order []string
		for _, tag := range []string{"b", "c"} {
			tag := tag
			ps[tag] = ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
				order = append(order, tag)
				return nil
			})
		}
		ps["stop"] = RecursiveExecutableFunc(func(ctx context.Context, qCtx *query_context.Context, next ChainWalker) error {
			order = append(order, "stop")
			return nil
		})
		s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
			{Exec: []string{"$stop", "$b"}},
			{Exec: []string{"$c"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
			t.Fatal(err)
		}
		if len(order) != 1 || order[0] != "stop" {
			t.Fatalf("order = %v, want [stop]", order)
		}
	})

	t.Run("match evaluated once and skips whole exec list on failure", func(t *testing.T) {
		for _, matched := range []bool{true, false} {
			ps := make(map[string]any)
			m := coremain.NewTestMosdnsNeoWithPlugins(ps)
			var order []string
			for _, tag := range []string{"a", "b", "c"} {
				tag := tag
				ps[tag] = ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
					order = append(order, tag)
					return nil
				})
			}
			matchCalls := 0
			ps["m"] = MatchFunc(func(ctx context.Context, qCtx *query_context.Context) (bool, error) {
				matchCalls++
				return matched, nil
			})
			s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
				{Matches: []string{"$m"}, Exec: []string{"$a", "$b"}},
				{Exec: []string{"$c"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			want := []string{"c"}
			if matched {
				want = []string{"a", "b", "c"}
			}
			if matchCalls != 1 {
				t.Fatalf("matched=%v: match calls = %d, want 1", matched, matchCalls)
			}
			if len(order) != len(want) {
				t.Fatalf("matched=%v: order = %v, want %v", matched, order, want)
			}
			for i := range want {
				if order[i] != want[i] {
					t.Fatalf("matched=%v: order = %v, want %v", matched, order, want)
				}
			}
		}
	})

	t.Run("control flow keeps semantics", func(t *testing.T) {
		t.Run("return inside list", func(t *testing.T) {
			ps := make(map[string]any)
			m := coremain.NewTestMosdnsNeoWithPlugins(ps)
			var order []string
			for _, tag := range []string{"a", "b", "c"} {
				tag := tag
				ps[tag] = ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
					order = append(order, tag)
					return nil
				})
			}
			s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
				{Exec: []string{"$a", "return", "$b"}},
				{Exec: []string{"$c"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
				t.Fatal(err)
			}
			if len(order) != 1 || order[0] != "a" {
				t.Fatalf("order = %v, want [a]", order)
			}
		})

		t.Run("jump to sequence containing list return", func(t *testing.T) {
			ps := make(map[string]any)
			m := coremain.NewTestMosdnsNeoWithPlugins(ps)
			var order []string
			for _, tag := range []string{"a", "b", "c"} {
				tag := tag
				ps[tag] = ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
					order = append(order, tag)
					return nil
				})
			}
			seq2, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
				{Exec: []string{"$a", "return", "$b"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			ps["seq2"] = seq2
			s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
				{Exec: []string{"jump seq2"}},
				{Exec: []string{"$c"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
				t.Fatal(err)
			}
			want := []string{"a", "c"}
			if len(order) != len(want) {
				t.Fatalf("order = %v, want %v", order, want)
			}
			for i := range want {
				if order[i] != want[i] {
					t.Fatalf("order = %v, want %v", order, want)
				}
			}
		})
	})

	t.Run("jump and goto in middle of list", func(t *testing.T) {
		tests := []struct {
			name     string
			control  string
			seq2Exec []string
			want     []string
		}{
			{
				name:     "jump target ends naturally",
				control:  "jump seq2",
				seq2Exec: []string{"$d"},
				want:     []string{"a", "d", "b", "c"},
			},
			{
				name:     "jump target returns",
				control:  "jump seq2",
				seq2Exec: []string{"$d", "return", "$e"},
				want:     []string{"a", "d", "b", "c"},
			},
			{
				name:     "goto target ends naturally",
				control:  "goto seq2",
				seq2Exec: []string{"$d"},
				want:     []string{"a", "d"},
			},
			{
				name:     "goto target returns",
				control:  "goto seq2",
				seq2Exec: []string{"$d", "return", "$e"},
				want:     []string{"a", "d"},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				ps := make(map[string]any)
				m := coremain.NewTestMosdnsNeoWithPlugins(ps)
				var order []string
				recordPlugins(ps, &order, "a", "b", "c", "d", "e")
				seq2, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
					{Exec: tt.seq2Exec},
				})
				if err != nil {
					t.Fatal(err)
				}
				ps["seq2"] = seq2
				s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
					{Exec: []string{"$a", tt.control, "$b"}},
					{Exec: []string{"$c"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
					t.Fatal(err)
				}
				assertOrder(t, order, tt.want)
			})
		}
	})

	t.Run("multi-level jump and return unwinds", func(t *testing.T) {
		ps := make(map[string]any)
		m := coremain.NewTestMosdnsNeoWithPlugins(ps)
		var order []string
		recordPlugins(ps, &order, "a", "b", "c", "d", "e", "f", "g")
		seq3, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
			{Exec: []string{"$f", "return", "$g"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ps["seq3"] = seq3
		seq2, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
			{Exec: []string{"$d", "jump seq3", "$e"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ps["seq2"] = seq2
		s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
			{Exec: []string{"$a", "jump seq2", "$b"}},
			{Exec: []string{"$c"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
			t.Fatal(err)
		}
		assertOrder(t, order, []string{"a", "d", "f", "e", "b", "c"})
	})

	t.Run("match failure skips jump and goto in list", func(t *testing.T) {
		for _, control := range []string{"jump seq2", "goto seq2"} {
			t.Run(control, func(t *testing.T) {
				ps := make(map[string]any)
				m := coremain.NewTestMosdnsNeoWithPlugins(ps)
				var order []string
				recordPlugins(ps, &order, "a", "b", "c", "d")
				matchCalls := 0
				ps["m"] = MatchFunc(func(ctx context.Context, qCtx *query_context.Context) (bool, error) {
					matchCalls++
					return false, nil
				})
				seq2, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
					{Exec: []string{"$d"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				ps["seq2"] = seq2
				s, err := NewSequence(coremain.NewBP("test", m), []RuleArgs{
					{Matches: []string{"$m"}, Exec: []string{"$a", control, "$b"}},
					{Exec: []string{"$c"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				if err := s.Exec(context.Background(), query_context.NewContext(new(dns.Msg))); err != nil {
					t.Fatal(err)
				}
				if matchCalls != 1 {
					t.Fatalf("match calls = %d, want 1", matchCalls)
				}
				assertOrder(t, order, []string{"c"})
			})
		}
	})
}

func recordPlugins(ps map[string]any, order *[]string, tags ...string) {
	for _, tag := range tags {
		tag := tag
		ps[tag] = ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
			*order = append(*order, tag)
			return nil
		})
	}
}

func assertOrder(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func Test_sequence_MaxJumpDepth(t *testing.T) {
	newContext := func() *query_context.Context {
		return query_context.NewContext(new(dns.Msg))
	}

	t.Run("depth boundary", func(t *testing.T) {
		var ran int
		chain := []*ChainNode{{E: ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
			ran++
			return nil
		})}}
		for range 3 {
			chain = []*ChainNode{{RE: &ActionJump{To: chain}}}
		}

		s := &Sequence{chain: chain, maxJumpDepth: 3}
		if err := s.Exec(context.Background(), newContext()); err != nil {
			t.Fatalf("depth at limit error = %v", err)
		}
		if ran != 1 {
			t.Fatalf("leaf ran %d times, want 1", ran)
		}

		s.maxJumpDepth = 2
		err := s.Exec(context.Background(), newContext())
		if !errors.Is(err, ErrJumpDepthExceeded) {
			t.Fatalf("depth over limit error = %v, want ErrJumpDepthExceeded", err)
		}
		if ran != 1 {
			t.Fatalf("leaf ran %d times after rejection, want 1", ran)
		}
	})

	t.Run("cyclic chains", func(t *testing.T) {
		tests := []struct {
			name string
			make func(a, b []*ChainNode)
		}{
			{
				name: "jump",
				make: func(a, b []*ChainNode) {
					a[0] = &ChainNode{RE: &ActionJump{To: b}}
					b[0] = &ChainNode{RE: &ActionJump{To: a}}
				},
			},
			{
				name: "goto",
				make: func(a, b []*ChainNode) {
					a[0] = &ChainNode{RE: ActionGoto{To: b}}
					b[0] = &ChainNode{RE: ActionGoto{To: a}}
				},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				chainA := make([]*ChainNode, 1)
				chainB := make([]*ChainNode, 1)
				tt.make(chainA, chainB)
				s := &Sequence{chain: chainA, maxJumpDepth: 3}
				err := s.Exec(context.Background(), newContext())
				if !errors.Is(err, ErrJumpDepthExceeded) {
					t.Fatalf("error = %v, want ErrJumpDepthExceeded", err)
				}
			})
		}
	})

	t.Run("return unwinds depth", func(t *testing.T) {
		var ran int
		target := []*ChainNode{{RE: ActionReturn{}}}
		chain := []*ChainNode{
			{RE: &ActionJump{To: target}},
			{RE: &ActionJump{To: target}},
			{E: ExecutableFunc(func(ctx context.Context, qCtx *query_context.Context) error {
				ran++
				return nil
			})},
		}
		s := &Sequence{chain: chain, maxJumpDepth: 1}
		if err := s.Exec(context.Background(), newContext()); err != nil {
			t.Fatalf("repeated jump after return error = %v", err)
		}
		if ran != 1 {
			t.Fatalf("leaf ran %d times, want 1", ran)
		}
	})

	t.Run("unset limit uses default", func(t *testing.T) {
		chainA := make([]*ChainNode, 1)
		chainB := make([]*ChainNode, 1)
		chainA[0] = &ChainNode{RE: &ActionJump{To: chainB}}
		chainB[0] = &ChainNode{RE: &ActionJump{To: chainA}}
		s := &Sequence{chain: chainA}
		err := s.Exec(context.Background(), newContext())
		if !errors.Is(err, ErrJumpDepthExceeded) {
			t.Fatalf("error = %v, want ErrJumpDepthExceeded", err)
		}
	})

	t.Run("NewSequence uses manager limit", func(t *testing.T) {
		m := coremain.NewTestMosdnsNeoWithPlugins(map[string]any{})
		s, err := NewSequence(coremain.NewBP("test", m), nil)
		if err != nil {
			t.Fatal(err)
		}
		if s.maxJumpDepth != coremain.DefaultMaxJumpDepth {
			t.Fatalf("maxJumpDepth = %d, want %d", s.maxJumpDepth, coremain.DefaultMaxJumpDepth)
		}
	})
}
