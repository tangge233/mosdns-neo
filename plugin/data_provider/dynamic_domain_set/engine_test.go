package dynamic_domain_set

import (
	"context"
	"sync"
	"testing"
)

func newMatcherFromRules(t *testing.T, rules string) *DynamicDomainSet {
	t.Helper()
	snap, err := buildSnapshot([]string{rules})
	if err != nil {
		t.Fatalf("buildSnapshot(): %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &DynamicDomainSet{
		client: newHTTPClient(),
		ctx:    ctx,
		cancel: cancel,
	}
	d.snapshot.Store(snap)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestAdGuardMatchSemantics(t *testing.T) {
	tests := []struct {
		name  string
		rules string
		host  string
		want  bool
	}{
		{"domain rule exact", "||example.com^", "example.com", true},
		{"domain rule subdomain", "||example.com^", "sub.example.com", true},
		{"domain rule suffix not matched", "||example.com^", "notexample.com", false},
		{"domain rule other domain", "||example.com^", "example.org", false},
		{"bare domain exact", "example.org", "example.org", true},
		{"bare domain not subdomain", "example.org", "www.example.org", false},
		{"hosts multiple domains", "0.0.0.0 a.example.com b.example.com", "b.example.com", true},
		{"hosts inline comment", "0.0.0.0 c.example.com # block c", "c.example.com", true},
		{"exception cancels block", "||ads.example^\n@@||safe.ads.example^", "safe.ads.example", false},
		{"exception cancels subdomain", "||ads.example^\n@@||safe.ads.example^", "x.safe.ads.example", false},
		{"exception does not cancel sibling", "||ads.example^\n@@||safe.ads.example^", "x.ads.example", true},
		{"exception only is not a match", "@@||safe.example^", "safe.example", false},
		{"important block beats basic exception", "||block.example^$important\n@@||block.example^", "block.example", true},
		{"important exception beats important block", "||allow.example^$important\n@@||allow.example^$important", "allow.example", false},
		{"badfilter removes domain rule", "||bad.example^\n||bad.example^$badfilter", "bad.example", false},
		{"badfilter removes exception", "@@||ok.example^\n@@||ok.example^$badfilter\n||ok.example^", "ok.example", true},
		{"dnstype restricted does not match empty type", "||aaaa.example^$dnstype=AAAA", "aaaa.example", false},
		{"dnstype negated matches empty type", "||notaaaa.example^$dnstype=~AAAA", "notaaaa.example", true},
		{"dnsrewrite is not a block match", "||rewrite.example^$dnsrewrite=1.2.3.4", "rewrite.example", false},
		{"client restricted does not match empty metadata", "||client.example^$client=1.2.3.4", "client.example", false},
		{"hostname normalized case and trailing dot", "||example.com^", "SUB.Example.COM.", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newMatcherFromRules(t, tt.rules)
			if _, got := d.Match(tt.host); got != tt.want {
				t.Fatalf("Match(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

func TestAdGuardRegexRule(t *testing.T) {
	d := newMatcherFromRules(t, "/^ad[0-9]+\\.example$/")
	if _, ok := d.Match("ad12.example"); !ok {
		t.Fatal("regex rule did not match ad12.example")
	}
	if _, ok := d.Match("nomatch.example"); ok {
		t.Fatal("regex rule matched nomatch.example")
	}
}

func TestDynamicDomainSetMatchEmptyState(t *testing.T) {
	d := &DynamicDomainSet{}
	if _, ok := d.Match("example.com"); ok {
		t.Fatal("Match() on zero-value set returned true")
	}
	d = newMatcherFromRules(t, "||example.com^")
	if _, ok := d.Match(""); ok {
		t.Fatal("Match() with empty hostname returned true")
	}
}

func TestBuildSnapshotRejectsNoRules(t *testing.T) {
	tests := []struct {
		name  string
		texts []string
	}{
		{"empty", []string{""}},
		{"comments only", []string{"! comment\n# comment\n"}},
		{"cosmetic only", []string{"example.com##.banner\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := buildSnapshot(tt.texts); err == nil {
				t.Fatal("buildSnapshot() succeeded, want error")
			}
		})
	}
}

func TestCountDNSRules(t *testing.T) {
	tests := []struct {
		name string
		text string
		want int
	}{
		{"network and host rules", "||example.com^\n0.0.0.0 a.example b.example\n", 2},
		{"cosmetic ignored", "example.com##.ad\n||ok.example^\n", 1},
		{"comments ignored", "! comment\n# comment\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := countDNSRules(tt.text, 1); got != tt.want {
				t.Fatalf("countDNSRules() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestDynamicDomainSetMatchConcurrent(t *testing.T) {
	d := newMatcherFromRules(t, "||example.com^\n@@||safe.example.com^")
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if _, ok := d.Match("sub.example.com"); !ok {
					t.Errorf("sub.example.com did not match")
					return
				}
				if _, ok := d.Match("safe.example.com"); ok {
					t.Errorf("safe.example.com matched exception")
					return
				}
			}
		}()
	}
	wg.Wait()
}
