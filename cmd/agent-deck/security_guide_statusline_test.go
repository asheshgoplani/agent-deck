package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// These tests hold the guide's Claude statusLine and Homebrew lines to the
// code: which paths wrap the statusLine and in which folders, what
// `hooks uninstall` undoes and what puts it back, and that a Homebrew
// install is never updated unattended.

const statusLineFixture = `{"cleanupPeriodDays": 36500, "statusLine": {"type": "command", "command": "echo mine"}}`

// statusLineCommand returns the statusLine command in dir/settings.json.
func guideStatusLineCommand(t *testing.T, dir string) string {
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

func assertWrapped(t *testing.T, step, dir string, want bool) {
	t.Helper()
	cmd := guideStatusLineCommand(t, dir)
	if got := strings.Contains(cmd, "statusline-wrap"); got != want {
		t.Errorf("%s: %s statusLine wrapped=%v, want %v (command %q)", step, dir, got, want, cmd)
	}
	if !want && cmd != "echo mine" {
		t.Errorf("%s: %s statusLine = %q, want the original \"echo mine\"", step, dir, cmd)
	}
}

// pinTestBinary makes this test binary look installed ($HOME/.local/bin is
// an install dir), so the unattended heal runs as it does for a real user.
func pinTestBinary(t *testing.T, home string) {
	t.Helper()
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

// The guide's statusLine lines must match what the code does: `hooks
// install` wraps the default Claude folder and every profile-bound folder;
// `hooks uninstall` restores all of them but takes Claude hooks out of one
// folder only (per profile, with -p); notify-daemon start wraps the profile
// folders again; statusline_feed = false set first makes the restore stick.
func TestSecurityGuide_ClaudeStatusLineWrapAndUninstall(t *testing.T) {
	bin := channelsCLIBinary(t)
	updateSwitchHome(t, "")
	home := os.Getenv("HOME")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	cfgPath, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	defDir := filepath.Join(home, ".claude")
	workDir := filepath.Join(home, "claude-work")
	for _, d := range []string{defDir, workDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "settings.json"), []byte(statusLineFixture), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	profileCfg := "[profiles.work.claude]\nconfig_dir = \"" + workDir + "\"\n"
	writeCfg := func(cfg string) {
		t.Helper()
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		session.ClearUserConfigCache()
	}
	writeCfg(profileCfg)

	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "CLAUDE_CONFIG_DIR" || k == "AGENTDECK_PROFILE" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "AGENTDECK_TELEMETRY=0", "AGENTDECK_SKIP_UPDATE_CHECK=1")
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = env
		cmd.Dir = home
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("agent-deck %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	daemonStart := func() {
		t.Helper()
		session.ClearUserConfigCache()
		healClaudeHooksAtDaemonStart()
	}
	pinTestBinary(t, home)

	run("hooks", "install")
	assertWrapped(t, "hooks install", defDir, true)
	assertWrapped(t, "hooks install", workDir, true)
	if !session.CheckClaudeHooksPresent(defDir) {
		t.Fatal("hooks install did not add Claude hooks to the default folder")
	}

	run("hooks", "uninstall")
	assertWrapped(t, "hooks uninstall", defDir, false)
	assertWrapped(t, "hooks uninstall", workDir, false)

	daemonStart()
	assertWrapped(t, "notify-daemon start after uninstall", workDir, true)
	assertWrapped(t, "notify-daemon start after uninstall", defDir, false)

	// Claude hooks live in one folder per profile: a plain uninstall leaves
	// a profile folder's hooks; -p <name> removes them.
	run("-p", "work", "hooks", "install")
	if !session.CheckClaudeHooksPresent(workDir) {
		t.Fatal("-p work hooks install did not add Claude hooks to the profile folder")
	}
	run("hooks", "uninstall")
	if !session.CheckClaudeHooksPresent(workDir) {
		t.Error("plain hooks uninstall removed the profile folder's hooks; the guide says it needs -p <name>")
	}
	run("-p", "work", "hooks", "uninstall")
	if session.CheckClaudeHooksPresent(workDir) {
		t.Error("-p work hooks uninstall left Claude hooks in the profile folder")
	}

	// The guide's way to keep it off: statusline_feed = false, then uninstall.
	run("hooks", "install")
	assertWrapped(t, "hooks install", workDir, true)
	writeCfg("[claude]\nstatusline_feed = false\n\n" + profileCfg)
	run("hooks", "uninstall")
	daemonStart()
	run("hooks", "install")
	assertWrapped(t, "statusline_feed = false, uninstall, daemon start, install", defDir, false)
	assertWrapped(t, "statusline_feed = false, uninstall, daemon start, install", workDir, false)

	t.Run("guide text", func(t *testing.T) {
		md := securityGuideRepoFile(t, securityGuideRel)
		// The statusLine part runs from the paragraph naming the wrapper to
		// the one naming the opt-out.
		var text []string
		for _, p := range securityGuideParagraphs(md) {
			if len(text) == 0 && !strings.Contains(p, "statusline-wrap") {
				continue
			}
			text = append(text, p)
			if strings.Contains(p, "statusline_feed = false") {
				break
			}
		}
		all := strings.Join(text, "\n")
		for _, w := range []string{
			"`agent-deck hooks install`", "TUI", "`notify-daemon`",
			"`[profiles.<name>.claude] config_dir`", "`agent-deck hooks uninstall`",
			"`[claude] statusline_feed = false`",
		} {
			if !strings.Contains(all, w) {
				t.Errorf("the statusLine lines must name %s:\n%s", w, all)
			}
		}
		if strings.Contains(all, "when it repairs hooks") {
			t.Errorf("the TUI wraps the statusLine on every start while hooks are in place, not only on a repair:\n%s", all)
		}
		again, first := false, false
		for _, p := range text {
			if strings.Contains(p, "hooks uninstall") && strings.Contains(p, "profile") && strings.Contains(p, "again") {
				again = true
			}
			if strings.Contains(p, "statusline_feed = false") && strings.Contains(p, "first") && strings.Contains(p, "hooks uninstall") {
				first = true
			}
		}
		if !again {
			t.Error("guide must say the profile folders are wrapped again after hooks uninstall")
		}
		if !first {
			t.Error("guide must say to set statusline_feed = false first, then run hooks uninstall")
		}
		blocks, prose := splitMarkdown(md)
		perProfile := false
		for _, l := range securityGuideCommandLines(blocks, prose) {
			if l == "agent-deck -p <name> hooks uninstall" {
				perProfile = true
			}
		}
		if !perProfile {
			t.Error("guide must show `agent-deck -p <name> hooks uninstall` for a profile with its own Claude folder")
		}
	})
}

// A Homebrew install is never updated unattended: the daily timer stops at
// the Homebrew check and web --no-tui / notify-daemon build no installer.
// The guide's update section must say so.
func TestSecurityGuide_HomebrewNeverInstallsUnattended(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	h.deps.detectHomebrew = func() (string, string, bool, error) {
		h.calls = append(h.calls, "homebrew")
		return "/opt/homebrew/Cellar/agent-deck/1.0/bin/agent-deck", "brew upgrade asheshgoplani/tap/agent-deck", true, nil
	}
	if code := runUnattendedUpdate(h.deps); code != exitUpdateHomebrew {
		t.Errorf("timer run on a Homebrew install exited %d, want %d", code, exitUpdateHomebrew)
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "install ") {
			t.Errorf("timer run installed on a Homebrew install: %v", h.calls)
		}
	}
	stubHeadlessSuppression(t, "")
	if inst := newHeadlessAutoInstaller("/opt/homebrew/bin/agent-deck", func() bool { return true }); inst != nil {
		t.Error("web --no-tui and notify-daemon built an installer on a Homebrew install")
	}

	md := securityGuideRepoFile(t, securityGuideRel)
	found := false
	for _, p := range securityGuideParagraphs(md) {
		if !strings.Contains(p, "Homebrew") {
			continue
		}
		ok := true
		for _, w := range []string{"TUI", "daily timer", "`web --no-tui`", "`notify-daemon`", "`agent-deck update`", "brew upgrade"} {
			if !strings.Contains(p, w) {
				ok = false
			}
		}
		found = found || ok
	}
	if !found {
		t.Error("guide must say Homebrew installs are never updated unattended (TUI, daily timer, web --no-tui, notify-daemon) and that agent-deck update runs brew upgrade")
	}
	for _, p := range securityGuideParagraphs(md) {
		if strings.Contains(p, "installs it without asking") && !strings.Contains(p, "Homebrew") {
			t.Errorf("the default-install line must name the Homebrew exception: %q", p)
		}
	}
}
