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
		GOOS:           "linux",
		Exe:            "/home/alice/.local/bin/agent-deck",
		UID:            1000,
		Username:       "alice",
		Home:           "/home/alice",
		Path:           "/home/alice/.local/bin:/usr/bin:/bin",
		Term:           "xterm-256color",
		SystemdUserDir: filepath.Join(tmp, "systemd"),
		ConfigHome:     "/home/alice/.config",
		DataHome:       "/home/alice/.local/share",
	}

	unit, err := cfg.SystemdUnit()
	if err != nil {
		t.Fatalf("SystemdUnit failed: %v", err)
	}
	text := string(unit)
	for _, want := range []string{
		"Description=Agent Deck opt-in session autostart",
		"Type=simple",
		`Environment="PATH=/home/alice/.local/bin:/usr/bin:/bin"`,
		`Environment="TERM=xterm-256color"`,
		`Environment="XDG_CONFIG_HOME=/home/alice/.config"`,
		`Environment="XDG_DATA_HOME=/home/alice/.local/share"`,
		"ExecStart=/home/alice/.local/bin/agent-deck autostart run --all-profiles",
		"UMask=0077",
		"Restart=on-failure",
		"WantedBy=default.target",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("unit missing %q:\n%s", want, text)
		}
	}

	plan, err := InstallPlan(cfg)
	if err != nil {
		t.Fatalf("InstallPlan failed: %v", err)
	}
	if desc := plan.Describe(); !strings.Contains(desc, "systemctl --user enable "+SystemdServiceName) {
		t.Fatalf("unexpected dry-run describe:\n%s", desc)
	}

	runner := &fakeRunner{
		reply: func(argv []string) (string, error) {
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
	if !st.Installed || !st.Active || st.Kind != ServiceKindSystemd || st.Linger != "yes" {
		t.Fatalf("unexpected status: %+v", st)
	}

	uplan, err := UninstallPlan(cfg)
	if err != nil {
		t.Fatalf("UninstallPlan failed: %v", err)
	}
	if err := uplan.Execute(runner, nil); err != nil {
		t.Fatalf("UninstallPlan.Execute failed: %v", err)
	}
	if _, err := os.Stat(cfg.UnitPath()); !os.IsNotExist(err) {
		t.Fatalf("expected unit file removed, stat err = %v", err)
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
		"<key>SuccessfulExit</key>",
		"<false/>",
		"<key>XDG_CONFIG_HOME</key>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("plist missing %q:\n%s", want, text)
		}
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
	if !st.Installed || !st.Active || st.Kind != ServiceKindLaunchd {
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

func TestEnsureLinuxLinger(t *testing.T) {
	already := &fakeRunner{
		reply: func(argv []string) (string, error) {
			return "yes\n", nil
		},
	}
	if ok, note := EnsureLinuxLinger(already, "alice"); !ok || note != "" {
		t.Fatalf("already enabled: ok=%v note=%q", ok, note)
	}

	denied := &fakeRunner{
		reply: func(argv []string) (string, error) {
			if argv[1] == "show-user" {
				return "no\n", nil
			}
			return "Interactive authentication required", errors.New("exit status 1")
		},
	}
	ok, note := EnsureLinuxLinger(denied, "alice")
	if ok || !strings.Contains(note, "sudo loginctl enable-linger alice") {
		t.Fatalf("denied linger: ok=%v note=%q", ok, note)
	}
}
