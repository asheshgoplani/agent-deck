package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/quota"
)

func TestAutoAccountAddSkipsDeletedLogin(t *testing.T) {
	for _, mode := range []string{"expired", "fresh but deleted", "no usage"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
			past := time.Now().Add(-50 * 24 * time.Hour).Unix()
			future := time.Now().Add(3 * time.Hour).Unix()
			if mode == "fresh but deleted" {
				past = future
			}
			for name, r := range map[string]int64{"old": past, "work": future} {
				if mode == "no usage" {
					continue
				}
				pct := 5.0
				if name == "old" {
					pct = 1
				}
				st, err := quota.NewStore(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Save(quota.Snapshot{ID: quota.ProviderClaude, UpdatedAt: time.Now().Unix(), Windows: []quota.Window{{Kind: quota.WindowFiveHour, UsedPercentage: pct, ResetsAt: &r}, {Kind: quota.WindowSevenDay, UsedPercentage: pct, ResetsAt: &r}}}); err != nil {
					t.Fatal(err)
				}
			}
			writeTestConfig(t, home, `[claude]
default_account = "auto"
[profiles.work.claude]
config_dir = "~/.claude-example"
[profiles.old.claude]
config_dir = "~/.claude-old"
`)
			_ = os.MkdirAll(filepath.Join(home, ".claude-example"), 0o755)
			_ = os.WriteFile(filepath.Join(home, ".claude-example", ".credentials.json"), []byte(`{"claudeAiOauth":{}}`), 0o600)
			p := filepath.Join(home, "project")
			_ = os.MkdirAll(p, 0o755)
			so, se, code := runAgentDeck(t, home, "add", p, "--no-parent", "-t", "x", "-c", "claude", "--json")
			if code != 0 {
				t.Fatalf("add exit %d: %s", code, se)
			}
			var result struct {
				Account string
				Note    string `json:"account_note"`
			}
			if err := json.Unmarshal([]byte(so), &result); err != nil {
				t.Fatal(err)
			}
			want := "auto · 5h"
			if mode == "no usage" {
				want = "login fallback"
			}
			if result.Account != "work" || !strings.Contains(result.Note, want) {
				t.Errorf("unexpected account selection %+v", result)
			}
			so, _, _ = runAgentDeck(t, home, "list", "--json")
			if !strings.Contains(so, `"account": "work"`) {
				t.Error("not created on the logged-in account work")
			}
		})
	}
}
