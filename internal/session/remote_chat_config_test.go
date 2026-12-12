package session

import (
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// [remote] chat_cache_rows and chat_retain_days (#3404 stage 5).
func TestRemoteChatSettings(t *testing.T) {
	for _, tc := range []struct {
		toml   string
		rows   int
		retain time.Duration
	}{
		{"", 2000, 7 * 24 * time.Hour},
		{"[remote]\nchat_cache_rows = 500\nchat_retain_days = 30\n", 500, 30 * 24 * time.Hour},
		{"[remote]\nchat_cache_rows = 5\nchat_retain_days = 0\n", 100, 7 * 24 * time.Hour},
		{"[remote]\nchat_cache_rows = 900000\nchat_retain_days = 4000\n", 20000, 365 * 24 * time.Hour},
		{"[remote]\nchat_cache_rows = -1\nchat_retain_days = -3\n", 2000, 7 * 24 * time.Hour},
	} {
		var cfg UserConfig
		if _, err := toml.Decode(tc.toml, &cfg); err != nil {
			t.Fatal(err)
		}
		if got := cfg.Remote.ChatCacheRowsOrDefault(); got != tc.rows {
			t.Errorf("%q: rows = %d, want %d", tc.toml, got, tc.rows)
		}
		if got := cfg.Remote.ChatRetainOrDefault(); got != tc.retain {
			t.Errorf("%q: retain = %v, want %v", tc.toml, got, tc.retain)
		}
	}
}
