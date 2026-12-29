package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCodexLimitsKeepLastWindow(t *testing.T) {
	const empty = `{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":null,"secondary":null}}}` + "\n"
	const full = `{"timestamp":"2026-12-25T10:00:00.123Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":100,"window_minutes":10080}}}}` + "\n"
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, first string
		more        int
	}{
		{"same file", full + empty, 0}, {"older file", full, 7}, {"recently touched", full, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			root := filepath.Join(home, ".codex")
			t.Setenv("CODEX_HOME", root)
			dir := filepath.Join(root, "sessions", "2026", "12", "25")
			require.NoError(t, os.MkdirAll(dir, 0700))
			for i := 0; i <= tc.more; i++ {
				p := filepath.Join(dir, fmt.Sprintf("rollout-%d.jsonl", i))
				data := empty
				if i == 0 {
					data = tc.first
				}
				require.NoError(t, os.WriteFile(p, []byte(data), 0600))
				stamp := now.Add(time.Duration(i-tc.more) * time.Minute)
				require.NoError(t, os.Chtimes(p, stamp, stamp))
			}
			got := codexLimits(nil, now)
			require.Len(t, got, 1)
			require.Equal(t, []limitWindowJSON{{Window: "weekly", UsedPct: 100}}, got[0].Windows)
			require.True(t, got[0].Stale)
			require.Equal(t, "2026-12-25T10:00:00Z", got[0].UpdatedAt)
		})
	}
}
