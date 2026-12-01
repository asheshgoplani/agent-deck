package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeGlobalTelegramSettings writes <home>/.claude/settings.json with the
// telegram plugin enabled (or not) for every session of the profile.
func writeGlobalTelegramSettings(t *testing.T, home string, enabled bool) {
	t.Helper()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"enabledPlugins": map[string]bool{"telegram@claude-plugins-official": enabled},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Regression for #658: child sessions of a telegram conductor started their
// own telegram pollers (409 Conflict, dropped messages) because the plugin was
// enabled globally in the profile's settings.json, or loaded twice, or its
// state dir was injected through the session wrapper. The fix surfaces those
// topologies where the user configures them: `session set` of channels or
// wrapper, and `conductor setup`. This drives the real binary, so it fails if
// the warnings are computed but no longer emitted by those commands.
func TestRegression_Issue658_TelegramTopologyWarningsReachTheUser(t *testing.T) {
	addClaude := func(t *testing.T, home string) string {
		t.Helper()
		project := filepath.Join(home, "proj")
		if err := os.MkdirAll(project, 0o755); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runAgentDeck(t, home, "add", "-t", "tg-child", "-c", "claude", "--no-parent", "--json", project)
		if code != 0 {
			t.Fatalf("add: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		var resp struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(stdout), &resp); err != nil || resp.ID == "" {
			t.Fatalf("add response: %v\n%s", err, stdout)
		}
		return resp.ID
	}

	cases := []struct {
		name       string
		global     bool
		field      string
		value      string
		wantCodes  []string
		forbidCode []string
	}{
		{
			name: "channels_with_global_plugin_double_load", global: true,
			field: "channels", value: "plugin:telegram@claude-plugins-official",
			wantCodes: []string{"GLOBAL_ANTIPATTERN", "DOUBLE_LOAD"},
		},
		{
			name: "wrapper_injecting_state_dir", global: false,
			field: "wrapper", value: "TELEGRAM_STATE_DIR=/tmp/tg {command}",
			// WRAPPER_DEPRECATED needs a telegram channel; set below first.
			wantCodes:  []string{"WRAPPER_DEPRECATED"},
			forbidCode: []string{"GLOBAL_ANTIPATTERN"},
		},
		{
			name: "clean_channels_stay_silent", global: false,
			field: "channels", value: "plugin:telegram@claude-plugins-official",
			forbidCode: []string{"GLOBAL_ANTIPATTERN", "DOUBLE_LOAD", "WRAPPER_DEPRECATED"},
		},
	}
	for _, tc := range cases {
		t.Run("session_set_"+tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeGlobalTelegramSettings(t, home, tc.global)
			id := addClaude(t, home)
			if tc.field == "wrapper" {
				if _, stderr, code := runAgentDeck(t, home, "session", "set", id, "channels", "plugin:telegram@claude-plugins-official", "--json"); code != 0 {
					t.Fatalf("set channels: exit %d\n%s", code, stderr)
				}
			}
			stdout, stderr, code := runAgentDeck(t, home, "session", "set", id, tc.field, tc.value, "--json")
			if code != 0 {
				t.Fatalf("session set %s: exit %d\nstdout: %s\nstderr: %s", tc.field, code, stdout, stderr)
			}
			for _, c := range tc.wantCodes {
				if !strings.Contains(stderr, c) {
					t.Errorf("session set %s did not warn %s\nstderr: %s", tc.field, c, stderr)
				}
			}
			for _, c := range tc.forbidCode {
				if strings.Contains(stderr, c) {
					t.Errorf("session set %s warned %s for a topology without it\nstderr: %s", tc.field, c, stderr)
				}
			}
		})
	}

	t.Run("conductor_setup_global_plugin", func(t *testing.T) {
		home := t.TempDir()
		writeGlobalTelegramSettings(t, home, true)
		args := []string{"conductor", "setup", "tg-ops", "--json", "--no-heartbeat", "--no-orders"}
		stdout, stderr, code := runAgentDeck(t, home, args...)
		if code != 0 {
			t.Fatalf("conductor setup: exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "GLOBAL_ANTIPATTERN") {
			t.Errorf("conductor setup did not warn GLOBAL_ANTIPATTERN with the telegram plugin enabled globally\nstderr: %s", stderr)
		}
	})
}
