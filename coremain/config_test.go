package coremain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tangge233/mosdns-neo/mlog"
)

func TestResolveMaxJumpDepth(t *testing.T) {
	tests := []struct {
		name    string
		in      int
		want    int
		wantErr bool
	}{
		{"default", 0, DefaultMaxJumpDepth, false},
		{"custom", 128, 128, false},
		{"negative", -1, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveMaxJumpDepth(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveMaxJumpDepth(%d) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("resolveMaxJumpDepth(%d) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestLoadConfigMaxJumpDepth(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want int
	}{
		{"omitted", "log:\n  level: info\n", 0},
		{"configured", "max_jump_depth: 128\n", 128},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tt.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, _, err := loadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MaxJumpDepth != tt.want {
				t.Fatalf("MaxJumpDepth = %d, want %d", cfg.MaxJumpDepth, tt.want)
			}
		})
	}
}

func TestMosdnsNeoMaxJumpDepth(t *testing.T) {
	t.Run("test instance default", func(t *testing.T) {
		m := NewTestMosdnsNeoWithPlugins(map[string]any{})
		if got := m.MaxJumpDepth(); got != DefaultMaxJumpDepth {
			t.Fatalf("MaxJumpDepth() = %d, want %d", got, DefaultMaxJumpDepth)
		}
	})

	t.Run("configured", func(t *testing.T) {
		m, err := NewMosdnsNeo(&Config{
			Log:          mlog.LogConfig{Level: "error"},
			MaxJumpDepth: 7,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			m.GetSafeClose().SendCloseSignal(nil)
			_ = m.GetSafeClose().WaitClosed()
		}()
		if got := m.MaxJumpDepth(); got != 7 {
			t.Fatalf("MaxJumpDepth() = %d, want 7", got)
		}
	})

	t.Run("negative rejected", func(t *testing.T) {
		if _, err := NewMosdnsNeo(&Config{MaxJumpDepth: -1}); err == nil {
			t.Fatal("NewMosdnsNeo() error = nil, want error for negative max_jump_depth")
		}
	})
}
