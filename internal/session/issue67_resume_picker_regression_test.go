package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Regression for #67: `claude --resume` on a long session shows a
// "Resume from summary / Resume full session" picker and waits for a key.
// Unattended sessions (conductors, CLI start/restart) sat frozen on it
// forever. The fix makes PostStartSync, which every CLI start/restart runs
// for Claude sessions, press Enter once on that picker unless
// [claude].auto_resume_summary = false.
//
// A real tmux pane plays the picker: it prints the two options and records
// whether a line (Enter) arrives on its terminal.
func TestRegression_Issue67_PostStartSyncConfirmsResumePicker(t *testing.T) {
	skipIfNoTmuxBinary(t)
	cases := []struct {
		name      string
		pane      string // what the fake claude prints
		config    string // config.toml body, "" = none
		wantEnter bool
	}{
		{"picker_default_config", `Resume from summary (recommended)\n  Resume full session as-is\n`, "", true},
		{"picker_explicitly_enabled", `Resume from summary\nResume full session\n`, "[claude]\nauto_resume_summary = true\n", true},
		{"picker_disabled_by_config", `Resume from summary\nResume full session\n`, "[claude]\nauto_resume_summary = false\n", false},
		{"no_picker", `Welcome back. Resume from summary is not offered here.\n`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)
			if tc.config != "" {
				cfgPath, err := GetUserConfigPath()
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(cfgPath, []byte(tc.config), 0o644); err != nil {
					t.Fatal(err)
				}
				ClearUserConfigCache()
			}

			marker := filepath.Join(home, "enter-received")
			script := filepath.Join(home, "fake-claude.sh")
			body := fmt.Sprintf("#!/bin/sh\nprintf '%s'\nread -r _line\n: > %q\nexec sleep 3600\n", tc.pane, marker)
			if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}

			inst := NewInstanceWithTool("resume-picker-"+tc.name, home, "claude")
			if err := inst.tmuxSession.Start("sh " + script); err != nil {
				t.Fatalf("tmux start: %v", err)
			}
			t.Cleanup(func() { _ = inst.tmuxSession.Kill() })

			// Let the pane draw before the post-start sync samples it.
			deadline := time.Now().Add(5 * time.Second)
			for {
				out, _ := inst.tmuxSession.CapturePaneFresh()
				if len(out) > 0 && (looksLikeClaudeResumePicker(out) || !tc.wantEnter) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("fake picker never drew; pane:\n%s", out)
				}
				time.Sleep(50 * time.Millisecond)
			}

			inst.PostStartSync(200 * time.Millisecond)

			got := false
			wait := time.Now().Add(2 * time.Second)
			for time.Now().Before(wait) {
				if _, err := os.Stat(marker); err == nil {
					got = true
					break
				}
				if !tc.wantEnter {
					// Nothing should arrive; a short settle is enough.
					time.Sleep(300 * time.Millisecond)
					_, err := os.Stat(marker)
					got = err == nil
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if got != tc.wantEnter {
				pane, _ := inst.tmuxSession.CapturePaneFresh()
				t.Fatalf("Enter sent to the pane = %v, want %v; pane:\n%s", got, tc.wantEnter, pane)
			}
		})
	}
}
