package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// These tests hold the security guide's Claude statusLine lines to what the
// TUI and `web --no-tui` do at start: both build the same home model
// (cmd/agent-deck/main.go builds it with headless = webHeadless), and its
// Claude hooks block wraps the statusLine in the default and the
// profile-bound Claude folders.

const guideStatusLineFixture = `{"cleanupPeriodDays": 36500, "statusLine": {"type": "command", "command": "echo mine"}}`

func guideStartStatusLine(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		StatusLine struct {
			Command string `json:"command"`
		} `json:"statusLine"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse %s/settings.json: %v\n%s", dir, err, data)
	}
	return doc.StatusLine.Command
}

type guideStartCase struct {
	name      string
	config    string // extra config.toml lines before the profile table
	hooks     bool   // agent-deck's Claude hooks already in ~/.claude
	prompted  string // recorded answer to the TUI's hooks question
	installed bool   // the binary runs from an install dir ($HOME/.local/bin)
	// want: the statusLine in the default and the profile folder is wrapped.
	wantDefault, wantProfile bool
	wantHooks                bool // Claude hooks in ~/.claude after start
}

func runGuideStartCase(t *testing.T, tc guideStartCase, headless bool) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "sg-start")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	defDir := filepath.Join(home, ".claude")
	workDir := filepath.Join(home, "claude-work")
	for _, d := range []string{defDir, workDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "settings.json"), []byte(guideStatusLineFixture), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := tc.config + "\n[profiles.work.claude]\nconfig_dir = \"" + workDir + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()

	if tc.installed {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		real, err := filepath.EvalSymlinks(exe)
		if err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(bin, filepath.Base(real))); err != nil {
			t.Fatal(err)
		}
	}
	if tc.hooks {
		if _, err := session.InjectClaudeHooks(defDir); err != nil {
			t.Fatal(err)
		}
		if !session.CheckClaudeHooksPresent(defDir) {
			t.Fatal("fixture: Claude hooks not in ~/.claude")
		}
	}

	db, err := statedb.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if tc.prompted != "" {
		if err := db.SetMeta("hooks_prompted", tc.prompted); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = db.Close() })
	previousDB := statedb.GetGlobal()
	statedb.SetGlobal(db)
	t.Cleanup(func() { statedb.SetGlobal(previousDB) })
	previousWorkers := homeBackgroundWorkersEnabled
	homeBackgroundWorkersEnabled = true
	t.Cleanup(func() { homeBackgroundWorkersEnabled = previousWorkers })
	stubLogMaintenance(t)

	h := NewHomeWithProfileAndMode("", headless)
	t.Cleanup(func() {
		h.cancel()
		if h.hookWatcher != nil {
			h.hookWatcher.Stop()
		}
		if h.storageWatcher != nil {
			h.storageWatcher.Close()
		}
		if h.storage != nil {
			_ = h.storage.Close()
		}
	})

	mode := "TUI start"
	if headless {
		mode = "web --no-tui start"
	}
	for _, c := range []struct {
		dir  string
		want bool
	}{{defDir, tc.wantDefault}, {workDir, tc.wantProfile}} {
		cmd := guideStartStatusLine(t, c.dir)
		if got := strings.Contains(cmd, "statusline-wrap"); got != c.want {
			t.Errorf("%s: %s statusLine wrapped=%v, want %v (command %q)", mode, c.dir, got, c.want, cmd)
		}
		if !c.want && cmd != "echo mine" {
			t.Errorf("%s: %s statusLine = %q, want the original \"echo mine\"", mode, c.dir, cmd)
		}
	}
	if got := session.CheckClaudeHooksPresent(defDir); got != tc.wantHooks {
		t.Errorf("%s: Claude hooks in ~/.claude = %v, want %v", mode, got, tc.wantHooks)
	}
}

// The TUI and `web --no-tui` wrap the statusLine at start in the same cases;
// the guide must name both, with their conditions.
func TestSecurityGuide_StatusLineStartPaths(t *testing.T) {
	cases := []guideStartCase{
		{name: "hooks in place", hooks: true, installed: true,
			wantDefault: true, wantProfile: true, wantHooks: true},
		{name: "hooks gone, never asked", installed: true},
		{name: "hooks gone, said yes once: hooks put back", prompted: "accepted", installed: true,
			wantDefault: true, wantProfile: true, wantHooks: true},
		{name: "hooks gone, said no", prompted: "declined", installed: true},
		{name: "hooks_enabled = false", config: "[claude]\nhooks_enabled = false\n", hooks: true, installed: true,
			wantHooks: true},
		{name: "statusline_feed = false", config: "[claude]\nstatusline_feed = false\n", hooks: true, installed: true,
			wantHooks: true},
		{name: "binary not installed", hooks: true, wantHooks: true},
	}
	for _, headless := range []bool{false, true} {
		mode := "tui"
		if headless {
			mode = "web-no-tui"
		}
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				runGuideStartCase(t, tc, headless)
			})
		}
	}

	t.Run("guide text", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", "security.md"))
		if err != nil {
			t.Fatal(err)
		}
		var paras []string
		for _, p := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n\n") {
			if p = strings.TrimSpace(p); p != "" {
				paras = append(paras, p)
			}
		}
		// The statusLine part runs from the paragraph naming the wrapper to
		// the one naming the opt-out.
		var part []string
		for _, p := range paras {
			if len(part) == 0 && !strings.Contains(p, "statusline-wrap") {
				continue
			}
			part = append(part, p)
			if strings.Contains(p, "statusline_feed = false") {
				break
			}
		}
		if len(part) == 0 {
			t.Fatal("guide has no statusLine part (no paragraph naming statusline-wrap)")
		}
		all := strings.Join(part, "\n\n")
		// Every statusLine paragraph that names the TUI as a path that
		// wraps the statusLine (the start list, the hooks_enabled line and
		// the "wraps them again" line) must also name web --no-tui.
		named := 0
		for _, p := range part {
			if !strings.Contains(p, "TUI") {
				continue
			}
			named++
			if !strings.Contains(p, "`web --no-tui`") && !strings.Contains(p, "`agent-deck web --no-tui`") {
				t.Errorf("this statusLine paragraph names the TUI but not `web --no-tui`, which wraps the statusLine at start the same way:\n%s", p)
			}
		}
		if named < 3 {
			t.Errorf("the statusLine part must name the TUI and `web --no-tui` in the start list, the hooks_enabled line and the re-wrap line (found %d paragraphs):\n%s", named, all)
		}
		for _, w := range []string{"`[claude] hooks_enabled = false`", "installed", "`notify-daemon`", "said yes"} {
			if !strings.Contains(all, w) {
				t.Errorf("the statusLine part must say %s:\n%s", w, all)
			}
		}
		// The "puts the hooks back" line: a yes once given makes both the
		// TUI and web --no-tui reinstall the hooks.
		back := false
		for _, p := range paras {
			if !strings.Contains(p, "Claude hooks back") {
				continue
			}
			back = true
			if !strings.Contains(p, "`web --no-tui`") {
				t.Errorf("the hooks-back line must name `web --no-tui` too:\n%s", p)
			}
		}
		if !back {
			t.Error("guide must say a yes once given puts the Claude hooks back on start")
		}
	})
}
