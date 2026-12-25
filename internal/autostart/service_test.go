package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
	reply func(argv []string) (string, error)
}

func (f *fakeRunner) Run(argv ...string) (string, error) {
	cp := append([]string(nil), argv...)
	f.calls = append(f.calls, cp)
	if f.reply != nil {
		return f.reply(cp)
	}
	return "", nil
}

func TestSystemdUnitAndInstallUninstallPlan(t *testing.T) {
	tmp := t.TempDir()
	cfg := ServiceConfig{
		GOOS:            "linux",
		Exe:             "/home/alice/.local/bin/agent-deck",
		UID:             1000,
		Username:        "alice",
		Home:            "/home/alice",
		Path:            "/home/alice/.local/bin:/usr/bin:/bin",
		Term:            "xterm-256color",
		SystemdUserDir:  filepath.Join(tmp, "systemd"),
		ConfigHome:      "/home/alice/.config",
		DataHome:        "/home/alice/.local/share",
		TmuxTmpDir:      "/run/user/1000/tmux",
		ClaudeConfigDir: "/home/alice/.claude-work",
	}

	unit, err := cfg.SystemdUnit()
	if err != nil {
		t.Fatalf("SystemdUnit failed: %v", err)
	}
	text := string(unit)
	for _, want := range []string{
		"Description=Agent Deck opt-in session autostart",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"KillMode=process",
		`Environment="PATH=/home/alice/.local/bin:/usr/bin:/bin"`,
		`Environment="TERM=xterm-256color"`,
		`Environment="XDG_CONFIG_HOME=/home/alice/.config"`,
		`Environment="XDG_DATA_HOME=/home/alice/.local/share"`,
		`Environment="TMUX_TMPDIR=/run/user/1000/tmux"`,
		`Environment="CLAUDE_CONFIG_DIR=/home/alice/.claude-work"`,
		"ExecStart=/home/alice/.local/bin/agent-deck autostart run --all-profiles",
		"WantedBy=default.target",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("unit missing %q:\n%s", want, text)
		}
	}
	// Must NOT force UMask=0077 onto spawned agent sessions.
	if strings.Contains(text, "UMask=") {
		t.Errorf("unit should not set UMask:\n%s", text)
	}

	// Without EnableLinger, install plan must NOT call loginctl enable-linger.
	plan, err := InstallPlan(cfg)
	if err != nil {
		t.Fatalf("InstallPlan failed: %v", err)
	}
	desc := plan.Describe()
	if !strings.Contains(desc, "systemctl --user enable "+SystemdServiceName) {
		t.Fatalf("unexpected dry-run describe:\n%s", desc)
	}
	if strings.Contains(desc, "enable-linger") {
		t.Fatalf("default InstallPlan must not mutate lingering:\n%s", desc)
	}

	// With EnableLinger=true, loginctl enable-linger appears explicitly in the plan.
	cfgLinger := cfg
	cfgLinger.EnableLinger = true
	planLinger, err := InstallPlan(cfgLinger)
	if err != nil {
		t.Fatalf("InstallPlan(EnableLinger) failed: %v", err)
	}
	if !strings.Contains(planLinger.Describe(), "loginctl enable-linger alice") {
		t.Fatalf("expected explicit enable-linger step in plan:\n%s", planLinger.Describe())
	}

	runner := &fakeRunner{
		reply: func(argv []string) (string, error) {
			if len(argv) >= 4 && argv[2] == "is-enabled" {
				return "enabled\n", nil
			}
			if len(argv) >= 4 && argv[2] == "is-active" {
				return "active\n", nil
			}
			if len(argv) >= 2 && argv[0] == "loginctl" && argv[1] == "show-user" {
				return "yes\n", nil
			}
			return "", nil
		},
	}
	if err := plan.Execute(runner, nil); err != nil {
		t.Fatalf("InstallPlan.Execute failed: %v", err)
	}
	if _, err := os.Stat(cfg.UnitPath()); err != nil {
		t.Fatalf("unit file not written: %v", err)
	}

	st := QueryServiceStatus(cfg, runner)
	if !st.Installed || !st.Enabled || !st.Active || st.Kind != ServiceKindSystemd || st.Linger != "yes" {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Uninstall must fail before deleting the unit file if systemd is unreachable
	// (including D-Bus "No such file or directory" errors).
	uplan, err := UninstallPlan(cfg)
	if err != nil {
		t.Fatalf("UninstallPlan failed: %v", err)
	}
	for _, busMsg := range []string{
		"Failed to connect to bus: No such file or directory",
		"Failed to connect to user scope bus via local transport",
	} {
		down := &fakeRunner{
			reply: func([]string) (string, error) {
				return busMsg, errors.New("exit status 1")
			},
		}
		if err := uplan.Execute(down, nil); err == nil {
			t.Fatalf("expected uninstall error for %q", busMsg)
		}
		if _, err := os.Stat(cfg.UnitPath()); err != nil {
			t.Fatalf("unit file must stay on disk when stop/disable fails (%q): %v", busMsg, err)
		}
	}

	// Confirmed absent-unit error is tolerated and removes the unit file.
	unitAbsent := &fakeRunner{
		reply: func(argv []string) (string, error) {
			if len(argv) >= 3 && argv[2] == "disable" {
				return "Unit agent-deck-autostart.service not loaded.", errors.New("exit status 5")
			}
			return "", nil
		},
	}
	if err := uplan.Execute(unitAbsent, nil); err != nil {
		t.Fatalf("UninstallPlan.Execute(unitAbsent) failed: %v", err)
	}
	if _, err := os.Stat(cfg.UnitPath()); !os.IsNotExist(err) {
		t.Fatalf("expected unit file removed, stat err = %v", err)
	}
}

func TestSystemdExecStartEscapesPercentAndDollar(t *testing.T) {
	cfg := ServiceConfig{
		GOOS:    "linux",
		Exe:     "/opt/bin/100%$home/agent deck",
		Profile: "team%$1",
	}
	unit, err := cfg.SystemdUnit()
	if err != nil {
		t.Fatalf("SystemdUnit failed: %v", err)
	}
	// systemd expands % on argv[0] but does NOT perform $ substitution on the
	// executable path itself; argv[1:] expands both % and $.
	want := `ExecStart="/opt/bin/100%%$home/agent deck" -p team%%$$1 autostart run`
	if !strings.Contains(string(unit), want) {
		t.Fatalf("expected escaped ExecStart %q in:\n%s", want, string(unit))
	}
}

func TestLaunchdPlistAndInstallUninstallPlan(t *testing.T) {
	tmp := t.TempDir()
	cfg := ServiceConfig{
		GOOS:            "darwin",
		Exe:             "/opt/homebrew/bin/agent-deck",
		UID:             501,
		Home:            "/Users/alice",
		Path:            "/opt/homebrew/bin:/usr/bin:/bin",
		Term:            "xterm-256color",
		LogDir:          filepath.Join(tmp, "logs"),
		LaunchAgentsDir: filepath.Join(tmp, "LaunchAgents"),
		ConfigHome:      "/Users/alice/.config",
		TmuxTmpDir:      "/tmp/tmux-501",
		ClaudeConfigDir: "/Users/alice/.claude-alt",
		Profile:         "work",
	}

	plist, err := cfg.LaunchdPlist()
	if err != nil {
		t.Fatalf("LaunchdPlist failed: %v", err)
	}
	text := string(plist)
	for _, want := range []string{
		"<string>" + LaunchdLabel + "</string>",
		"<string>/bin/sh</string>",
		`<string>exec "$0" -p "$1" autostart run</string>`,
		"<string>/opt/homebrew/bin/agent-deck</string>",
		"<string>work</string>",
		"<key>RunAtLoad</key>",
		"<true/>",
		"<key>XDG_CONFIG_HOME</key>",
		"<key>TMUX_TMPDIR</key>",
		"<string>/tmp/tmux-501</string>",
		"<key>CLAUDE_CONFIG_DIR</key>",
		"<string>/Users/alice/.claude-alt</string>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("plist missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "<key>KeepAlive</key>") {
		t.Errorf("once-per-boot launchd plist must not set KeepAlive:\n%s", text)
	}

	plan, err := InstallPlan(cfg)
	if err != nil {
		t.Fatalf("InstallPlan failed: %v", err)
	}
	runner := &fakeRunner{
		reply: func(argv []string) (string, error) {
			if len(argv) >= 2 && argv[1] == "bootout" {
				return "Could not find service", errors.New("exit status 3")
			}
			return "", nil
		},
	}
	if err := plan.Execute(runner, nil); err != nil {
		t.Fatalf("InstallPlan.Execute failed: %v", err)
	}
	st := QueryServiceStatus(cfg, runner)
	if !st.Installed || !st.Enabled || !st.Active || st.Kind != ServiceKindLaunchd {
		t.Fatalf("unexpected darwin status: %+v", st)
	}

	uplan, err := UninstallPlan(cfg)
	if err != nil {
		t.Fatalf("UninstallPlan failed: %v", err)
	}
	if err := uplan.Execute(runner, nil); err != nil {
		t.Fatalf("UninstallPlan.Execute failed: %v", err)
	}
	if _, err := os.Stat(cfg.PlistPath()); !os.IsNotExist(err) {
		t.Fatalf("expected plist removed, stat err = %v", err)
	}
}

func TestServiceRejectsControlCharsInEnv(t *testing.T) {
	cfg := ServiceConfig{
		GOOS:       "linux",
		Exe:        "/usr/local/bin/agent-deck",
		ConfigHome: "/tmp/bad\nExecStart=/bin/evil",
	}
	if _, err := cfg.SystemdUnit(); err == nil {
		t.Fatal("expected error for newline in ConfigHome")
	}
	cfg.GOOS = "darwin"
	if _, err := cfg.LaunchdPlist(); err == nil {
		t.Fatal("expected error for newline in ConfigHome on darwin")
	}
}

func TestQueryLinger(t *testing.T) {
	yesRunner := &fakeRunner{
		reply: func(argv []string) (string, error) { return "yes\n", nil },
	}
	if got := QueryLinger(yesRunner, "alice"); got != "yes" {
		t.Fatalf("QueryLinger = %q, want yes", got)
	}
	noRunner := &fakeRunner{
		reply: func(argv []string) (string, error) { return "no\n", nil },
	}
	if got := QueryLinger(noRunner, "alice"); got != "no" {
		t.Fatalf("QueryLinger = %q, want no", got)
	}
}

func TestWorkerScratchClaudeConfigDirOmittedFromUnitAndPlist(t *testing.T) {
	cases := []string{
		"/home/alice/.agent-deck/worker-scratch/x",
		"/home/alice/.local/share/agent-deck/worker-scratch/abc",
		"/srv/data/agent-deck/worker-scratch",
	}
	for _, scratch := range cases {
		if !IsWorkerScratchPath(scratch) {
			t.Errorf("IsWorkerScratchPath(%q) = false, want true", scratch)
		}
		cfg := ServiceConfig{
			GOOS:            "linux",
			Exe:             "/usr/local/bin/agent-deck",
			Home:            "/home/alice",
			ClaudeConfigDir: scratch,
		}
		unit, err := cfg.SystemdUnit()
		if err != nil {
			t.Fatalf("SystemdUnit(%q): %v", scratch, err)
		}
		if strings.Contains(string(unit), "CLAUDE_CONFIG_DIR") {
			t.Errorf("worker-scratch path %q leaked into systemd unit:\n%s", scratch, string(unit))
		}
		cfg.GOOS = "darwin"
		cfg.LogDir = "/tmp/logs"
		plist, err := cfg.LaunchdPlist()
		if err != nil {
			t.Fatalf("LaunchdPlist(%q): %v", scratch, err)
		}
		if strings.Contains(string(plist), "CLAUDE_CONFIG_DIR") {
			t.Errorf("worker-scratch path %q leaked into launchd plist:\n%s", scratch, string(plist))
		}
	}
	if IsWorkerScratchPath("/home/alice/.claude-work") {
		t.Error("normal claude dir should not match IsWorkerScratchPath")
	}
}

func TestExecuteUninstallLinuxBusUnavailableFallbackAndRealError(t *testing.T) {
	tmp := t.TempDir()
	cfg := ServiceConfig{
		GOOS:           "linux",
		Exe:            "/usr/local/bin/agent-deck",
		Home:           tmp,
		SystemdUserDir: filepath.Join(tmp, "systemd-user"),
	}
	writeUnitAndLink := func() {
		t.Helper()
		if err := writeFileAtomic(cfg.UnitPath(), []byte("[Unit]\n"), 0o644); err != nil {
			t.Fatalf("write unit: %v", err)
		}
		linkDir := filepath.Dir(cfg.SystemdWantsLinkPath())
		if err := os.MkdirAll(linkDir, 0o755); err != nil {
			t.Fatalf("mkdir wants: %v", err)
		}
		_ = os.Remove(cfg.SystemdWantsLinkPath())
		if err := os.Symlink(cfg.UnitPath(), cfg.SystemdWantsLinkPath()); err != nil {
			t.Fatalf("symlink wants: %v", err)
		}
	}

	// Real non-bus error (e.g. Access denied) must still fail closed and keep unit on disk.
	writeUnitAndLink()
	denied := &fakeRunner{
		reply: func([]string) (string, error) {
			return "Access denied", errors.New("exit status 1")
		},
	}
	if _, err := ExecuteUninstall(cfg, denied, nil); err == nil {
		t.Fatal("expected ExecuteUninstall to fail on non-bus error")
	}
	if _, err := os.Stat(cfg.UnitPath()); err != nil {
		t.Fatalf("unit file must stay on disk after non-bus error: %v", err)
	}

	// Unreachable user bus falls back to removing both unit file and wants symlink directly.
	for _, busMsg := range []string{
		"Failed to connect to bus: No such file or directory",
		"Failed to connect to user scope bus via local transport",
		"System has not been booted with systemd as init system",
	} {
		writeUnitAndLink()
		down := &fakeRunner{
			reply: func([]string) (string, error) {
				return busMsg, errors.New("exit status 1")
			},
		}
		res, err := ExecuteUninstall(cfg, down, nil)
		if err != nil {
			t.Fatalf("ExecuteUninstall(%q) unexpected error: %v", busMsg, err)
		}
		if !res.Removed || !strings.Contains(res.Note, "unreachable") {
			t.Fatalf("ExecuteUninstall(%q) = %+v, expected Removed=true with fallback note", busMsg, res)
		}
		if _, err := os.Stat(cfg.UnitPath()); !os.IsNotExist(err) {
			t.Fatalf("unit file still present after direct fallback (%q): %v", busMsg, err)
		}
		if _, err := os.Lstat(cfg.SystemdWantsLinkPath()); !os.IsNotExist(err) {
			t.Fatalf("wants symlink still present after direct fallback (%q): %v", busMsg, err)
		}
	}
}

func TestDefaultUninstallServiceConfigIgnoresBrokenLogDir(t *testing.T) {
	// Point XDG_DATA_HOME at a relative path (invalid for EffectiveDataPath) to
	// verify uninstall config resolution still succeeds.
	t.Setenv("XDG_DATA_HOME", "relative/broken")
	cfg, err := DefaultUninstallServiceConfig()
	if err != nil {
		t.Fatalf("DefaultUninstallServiceConfig failed: %v", err)
	}
	if cfg.Home == "" || cfg.SystemdUserDir == "" || cfg.LaunchAgentsDir == "" {
		t.Fatalf("unexpected uninstall cfg: %+v", cfg)
	}
}
