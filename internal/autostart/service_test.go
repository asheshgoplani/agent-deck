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

	// The unit can disappear between checking its fragment and disabling it.
	unitAbsent := &fakeRunner{
		reply: func(argv []string) (string, error) {
			if argv[2] == "show" {
				return "FragmentPath=" + cfg.UnitPath() + "\n", nil
			}
			if argv[2] == "disable" {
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
		unit, err := cfg.SystemdUnit()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(cfg.UnitPath(), unit, 0o600); err != nil {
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

// (c) Exercise the same Installed gate used by full application uninstall.
func TestFullUninstallFindsOrphanedWantsLink(t *testing.T) {
	cfg := ServiceConfig{GOOS: "linux", SystemdUserDir: t.TempDir()}
	link := cfg.SystemdWantsLinkPath()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", SystemdServiceName), link); err != nil {
		t.Fatal(err)
	}
	if !QueryServiceStatus(cfg, nil).Installed {
		t.Fatal("full uninstall would skip the dangling wants link")
	}
	runner := &fakeRunner{}
	result, err := ExecuteUninstall(cfg, runner, nil)
	if err != nil || !result.Removed {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("orphaned wants link remains: %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("orphan cleanup invoked service manager: %v", runner.calls)
	}
}

// (d) Simulate both an unavailable manager and one disappearing after preflight.
func TestAutostartUserBusFailures(t *testing.T) {
	cfg := ServiceConfig{
		GOOS:           "linux",
		Exe:            "/usr/bin/agent-deck",
		SystemdUserDir: t.TempDir(),
	}
	for _, failAt := range []string{"show", "daemon-reload", "enable"} {
		t.Run(failAt, func(t *testing.T) {
			plan, err := InstallPlan(cfg)
			if err != nil {
				t.Fatal(err)
			}
			runner := &fakeRunner{
				reply: func(argv []string) (string, error) {
					if argv[2] == failAt {
						if failAt == "enable" {
							link := cfg.SystemdWantsLinkPath()
							if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
								t.Fatal(err)
							}
							if err := os.Symlink(cfg.UnitPath(), link); err != nil {
								t.Fatal(err)
							}
						}
						return "Failed to connect to bus: No medium found", errors.New("exit status 1")
					}
					return "", nil
				},
			}
			err = plan.Execute(runner, nil)
			if err == nil || !strings.Contains(err.Error(), "user manager unavailable") {
				t.Fatalf("unexpected installation result: %v", err)
			}
			for _, path := range []string{cfg.UnitPath(), cfg.SystemdWantsLinkPath()} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("partial installation at %s: %v", path, err)
				}
			}
		})
	}

	unit, err := cfg.SystemdUnit()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(cfg.UnitPath(), unit, 0o600); err != nil {
		t.Fatal(err)
	}
	down := &fakeRunner{
		reply: func(argv []string) (string, error) {
			if argv[2] == "is-enabled" {
				return "enabled\n", nil
			}
			return "Failed to get D-Bus connection: No such file or directory", errors.New("exit status 1")
		},
	}
	st := QueryServiceStatus(cfg, down)
	if !st.Enabled || !strings.Contains(st.Note, "unavailable") {
		t.Fatalf("missing bus diagnostic: %+v", st)
	}

	for _, msg := range []string{
		"Failed to connect to bus: Permission denied",
		"Failed to connect to user scope bus: Access denied",
		"Failed to get D-Bus connection: Operation not permitted",
	} {
		denied := &fakeRunner{
			reply: func([]string) (string, error) {
				return msg, errors.New("exit status 1")
			},
		}
		if _, err := ExecuteUninstall(cfg, denied, nil); err == nil {
			t.Fatalf("permission error tolerated: %s", msg)
		}
		if !fileExists(cfg.UnitPath()) {
			t.Fatalf("permission error removed unit: %s", msg)
		}
	}

	t.Setenv("LC_ALL", "de_DE.UTF-8")
	out, err := (ExecRunner{}).Run("/bin/sh", "-c", `printf '%s' "$LC_ALL"`)
	if err != nil || out != "C" {
		t.Fatalf("locale=%q err=%v", out, err)
	}
}

type testManagerExit int

func (e testManagerExit) Error() string { return "manager command failed" }
func (e testManagerExit) ExitCode() int { return int(e) }

// (e) Only an actual exit 5 triggers the absence verification.
func TestLaunchctlExactExitCodeAndConfirmedAbsence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		absent    bool
		wantProbe bool
		wantGone  bool
	}{
		{"five_absent", testManagerExit(5), true, true, true},
		{"five_loaded", testManagerExit(5), false, true, false},
		{"fifty", testManagerExit(50), true, false, false},
		{"thirty", testManagerExit(30), true, false, false},
		{"text_only", errors.New("exit status 5"), true, false, false},
		{"text_fifty", errors.New("exit status 50"), true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ServiceConfig{
				GOOS:            "darwin",
				Exe:             "/usr/bin/agent-deck",
				LogDir:          t.TempDir(),
				LaunchAgentsDir: t.TempDir(),
			}
			plist, err := cfg.LaunchdPlist()
			if err != nil {
				t.Fatal(err)
			}
			if err := writeFileAtomic(cfg.PlistPath(), plist, 0o600); err != nil {
				t.Fatal(err)
			}
			runner := &fakeRunner{
				reply: func(argv []string) (string, error) {
					switch argv[1] {
					case "bootout":
						return "Input/output error", tc.err
					case "print":
						if tc.absent {
							return "Could not find service", testManagerExit(113)
						}
					}
					return "", nil
				},
			}
			_, err = ExecuteUninstall(cfg, runner, nil)
			if (err == nil) != tc.wantGone {
				t.Fatalf("unexpected result: %v", err)
			}
			if (len(runner.calls) == 2) != tc.wantProbe {
				t.Fatalf("unexpected verification calls: %v", runner.calls)
			}
			if fileExists(cfg.PlistPath()) == tc.wantGone {
				t.Fatalf("unexpected plist state, wantGone=%v", tc.wantGone)
			}
		})
	}
}

// (f) Unmarked files, symlinks and foreign link destinations are conflicts.
func TestAutostartPreservesForeignServiceFiles(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		t.Run(platform, func(t *testing.T) {
			dir := t.TempDir()
			cfg := ServiceConfig{
				GOOS:            platform,
				Exe:             "/usr/bin/agent-deck",
				SystemdUserDir:  dir,
				LaunchAgentsDir: dir,
				LogDir:          filepath.Join(dir, "logs"),
			}
			path := cfg.UnitPath()
			if platform == "darwin" {
				path = cfg.PlistPath()
			}
			plan, err := InstallPlan(cfg)
			if err != nil {
				t.Fatal(err)
			}
			foreign := "[Unit]\n[Install]\nAlso=another.service\n"
			if err := os.WriteFile(path, []byte(foreign), 0o644); err != nil {
				t.Fatal(err)
			}
			runner := &fakeRunner{}
			st := QueryServiceStatus(cfg, runner)
			if st.Installed || st.Enabled || st.Active || !strings.Contains(st.Note, "foreign") {
				t.Fatalf("full uninstall would claim foreign service: %+v", st)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("queried foreign service: %v", runner.calls)
			}
			if err := plan.Execute(runner, nil); err == nil {
				t.Fatal("stale plan overwrote foreign file")
			}
			if _, err := InstallPlan(cfg); err == nil {
				t.Fatal("installation accepted foreign file")
			}
			if _, err := ExecuteUninstall(cfg, runner, nil); err == nil {
				t.Fatal("uninstall accepted foreign file")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != foreign || len(runner.calls) != 0 {
				t.Fatalf("foreign file changed: data=%q calls=%v err=%v", data, runner.calls, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "missing"), path); err != nil {
				t.Fatal(err)
			}
			if _, err := InstallPlan(cfg); err == nil {
				t.Fatal("accepted dangling service symlink")
			}
			if _, err := UninstallPlan(cfg); err == nil {
				t.Fatal("accepted dangling service symlink for removal")
			}
		})
	}

	cfg := ServiceConfig{GOOS: "linux", Exe: "/usr/bin/agent-deck", SystemdUserDir: t.TempDir()}
	link := cfg.SystemdWantsLinkPath()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteUninstall(cfg, &fakeRunner{}, nil); err == nil {
		t.Fatal("regular file at wants path accepted")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../another.service", link); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPlan(cfg); err == nil {
		t.Fatal("foreign wants link accepted during install")
	}
	if _, err := ExecuteUninstall(cfg, &fakeRunner{}, nil); err == nil {
		t.Fatal("foreign wants link accepted during removal")
	}
	if target, err := os.Readlink(link); err != nil || target != "../another.service" {
		t.Fatalf("foreign link changed: target=%q err=%v", target, err)
	}
}

// (g) Installation, status and removal must resolve the same custom root.
func TestAutostartSystemdXDGConfigHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	cfg, err := DefaultServiceConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.GOOS = "linux"
	want := filepath.Join(root, "systemd", "user", SystemdServiceName)
	if cfg.UnitPath() != want {
		t.Fatalf("install path=%q want=%q", cfg.UnitPath(), want)
	}
	plan, err := InstallPlan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	if err := plan.Execute(runner, nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(want)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unit permissions: info=%v err=%v", info, err)
	}
	removeCfg, err := DefaultUninstallServiceConfig()
	if err != nil {
		t.Fatal(err)
	}
	removeCfg.GOOS = "linux"
	st := QueryServiceStatus(removeCfg, nil)
	if !st.Installed || st.Path != want {
		t.Fatalf("status=%+v", st)
	}
	if _, err := ExecuteUninstall(removeCfg, runner, nil); err != nil {
		t.Fatal(err)
	}
	if fileExists(want) {
		t.Fatal("unit remains under XDG_CONFIG_HOME")
	}
	t.Setenv("XDG_CONFIG_HOME", "relative")
	fallback, err := DefaultUninstallServiceConfig()
	if err != nil {
		t.Fatal(err)
	}
	if fallback.SystemdUserDir != filepath.Join(fallback.Home, ".config", "systemd", "user") {
		t.Fatalf("relative XDG_CONFIG_HOME used: %q", fallback.SystemdUserDir)
	}
}

func TestSystemdResolvedServicePaths(t *testing.T) {
	for _, mode := range []string{"home", "config"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			realDir := filepath.Join(root, "real")
			if err := os.Mkdir(realDir, 0o700); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(root, "alias")
			if err := os.Symlink(realDir, alias); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", root)
			t.Setenv("XDG_CONFIG_HOME", "")
			if mode == "home" {
				t.Setenv("HOME", alias)
			} else {
				t.Setenv("XDG_CONFIG_HOME", alias)
			}
			cfg, err := DefaultUninstallServiceConfig()
			if err != nil {
				t.Fatal(err)
			}
			cfg.GOOS = "linux"
			cfg.Exe = "/usr/bin/agent-deck"
			plan, err := InstallPlan(cfg)
			if err != nil {
				t.Fatal(err)
			}
			link := cfg.SystemdWantsLinkPath()
			var canonical string
			disabled := false
			runner := &fakeRunner{
				reply: func(argv []string) (string, error) {
					switch argv[2] {
					case "enable":
						canonical, err = filepath.EvalSymlinks(cfg.UnitPath())
						if err != nil {
							t.Fatal(err)
						}
						if canonical == cfg.UnitPath() {
							t.Fatal("fixture did not traverse a symlink")
						}
						if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
							t.Fatal(err)
						}
						return "", os.Symlink(canonical, link)
					case "show":
						if len(argv) == 6 && argv[4] == "FragmentPath" {
							return "FragmentPath=" + canonical + "\n", nil
						}
					case "disable":
						disabled = true
					}
					return "", nil
				},
			}
			if err := plan.Execute(runner, nil); err != nil {
				t.Fatal(err)
			}
			if !QueryServiceStatus(cfg, nil).Installed {
				t.Fatal("canonical wants target rejected")
			}
			if _, err := ExecuteUninstall(cfg, runner, nil); err != nil {
				t.Fatal(err)
			}
			if !disabled || pathExistsLstat(link) || fileExists(cfg.UnitPath()) {
				t.Fatalf("incomplete uninstall: disabled=%v calls=%v", disabled, runner.calls)
			}
		})
	}
}

func TestSystemdChecksManagerFragmentBeforeDisable(t *testing.T) {
	for _, mode := range []string{"managed", "foreign", "absent", "empty", "denied", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			cfg := ServiceConfig{GOOS: "linux", SystemdUserDir: t.TempDir()}
			if err := writeFileAtomic(cfg.UnitPath(), []byte(unitMarker), 0o600); err != nil {
				t.Fatal(err)
			}
			link := cfg.SystemdWantsLinkPath()
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(cfg.UnitPath(), link); err != nil {
				t.Fatal(err)
			}
			foreign := filepath.Join(t.TempDir(), SystemdServiceName)
			if err := os.WriteFile(foreign, []byte("foreign"), 0o600); err != nil {
				t.Fatal(err)
			}
			checked := false
			disabled := false
			runner := &fakeRunner{
				reply: func(argv []string) (string, error) {
					switch argv[2] {
					case "show":
						want := "systemctl --user show -p FragmentPath " + SystemdServiceName
						if strings.Join(argv, " ") != want {
							t.Fatalf("unexpected manager query: %q", argv)
						}
						checked = true
						switch mode {
						case "foreign":
							return "FragmentPath=" + foreign + "\n", nil
						case "absent":
							return "Unit " + SystemdServiceName + " not loaded.", testManagerExit(4)
						case "empty":
							return "FragmentPath=\n", nil
						case "denied":
							return "Access denied", testManagerExit(1)
						case "malformed":
							return "unexpected response", nil
						}
						return "FragmentPath=" + cfg.UnitPath() + "\n", nil
					case "disable", "stop":
						if !checked || mode != "managed" {
							t.Fatalf("unsafe manager mutation: %q", argv)
						}
						disabled = true
					}
					return "", nil
				},
			}

			result, err := ExecuteUninstall(cfg, runner, nil)
			wantRemoved := mode == "managed" || mode == "absent" || mode == "empty"
			if !checked || (err == nil) != wantRemoved || result.Removed != wantRemoved {
				t.Fatalf("checked=%v result=%+v err=%v", checked, result, err)
			}
			if disabled != (mode == "managed") {
				t.Fatalf("disabled=%v calls=%v", disabled, runner.calls)
			}
			if fileExists(cfg.UnitPath()) == wantRemoved || pathExistsLstat(link) == wantRemoved {
				t.Fatalf("unexpected local files after %s", mode)
			}
			if mode != "managed" && len(runner.calls) != 1 {
				t.Fatalf("unexpected manager operations: %v", runner.calls)
			}
			if data, err := os.ReadFile(foreign); err != nil || string(data) != "foreign" {
				t.Fatalf("foreign file changed: data=%q err=%v", data, err)
			}
		})
	}
}

func TestSystemdRollbackReloadsRestoredFiles(t *testing.T) {
	for _, hadUnit := range []bool{false, true} {
		name := "remove"
		if hadUnit {
			name = "restore"
		}
		t.Run(name, func(t *testing.T) {
			cfg := ServiceConfig{
				GOOS:           "linux",
				Exe:            "/usr/bin/agent-deck",
				SystemdUserDir: t.TempDir(),
			}
			previous := []byte(unitMarker + "# previous\n")
			if hadUnit {
				if err := writeFileAtomic(cfg.UnitPath(), previous, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := InstallPlan(cfg)
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("verification failed")
			reloads := 0
			runner := &fakeRunner{
				reply: func(argv []string) (string, error) {
					switch argv[2] {
					case "enable":
						link := cfg.SystemdWantsLinkPath()
						if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
							t.Fatal(err)
						}
						return "", os.Symlink(cfg.UnitPath(), link)
					case "is-enabled":
						return "", failure
					case "daemon-reload":
						reloads++
						if reloads == 2 {
							data, err := os.ReadFile(cfg.UnitPath())
							if hadUnit {
								if err != nil || string(data) != string(previous) {
									t.Fatalf("reload before restoration: data=%q err=%v", data, err)
								}
							} else if !os.IsNotExist(err) {
								t.Fatalf("reload before removal: %v", err)
							}
							if pathExistsLstat(cfg.SystemdWantsLinkPath()) {
								t.Fatal("reload before wants-link rollback")
							}
							return "", errors.New("best-effort reload failed")
						}
					}
					return "", nil
				},
			}
			err = plan.Execute(runner, nil)
			if !errors.Is(err, failure) || reloads != 2 {
				t.Fatalf("reloads=%d err=%v calls=%v", reloads, err, runner.calls)
			}
		})
	}
}

// (h) Verify complete argument boundaries in the generated ExecStart line.
func TestAutostartSystemdSpecialProfileArguments(t *testing.T) {
	for _, tc := range []struct {
		profile string
		want    string
	}{
		{"team one", `"team one"`},
		{"$HOME", `$$HOME`},
		{"%n", `%%n`},
		{";", `\;`},
		{"a;b", `a;b`},
		{`a "b" $x %i`, `"a \"b\" $$x %%i"`},
		{`x ; /bin/false`, `"x ; /bin/false"`},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			cfg := ServiceConfig{
				GOOS:    "linux",
				Exe:     "/opt/agent deck",
				Profile: tc.profile,
			}
			unit, err := cfg.SystemdUnit()
			if err != nil {
				t.Fatal(err)
			}
			want := `ExecStart="/opt/agent deck" -p ` + tc.want + ` autostart run`
			if !strings.Contains(string(unit), "\n"+want+"\n") || strings.Count(string(unit), "ExecStart=") != 1 {
				t.Fatalf("want %q in:\n%s", want, unit)
			}
		})
	}

	cfg := ServiceConfig{
		GOOS:    "darwin",
		Exe:     "/opt/agent-deck",
		LogDir:  t.TempDir(),
		Profile: `"; $(touch /tmp/unwanted) <&>`,
	}
	plist, err := cfg.LaunchdPlist()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plist), `<string>exec "$0" -p "$1" autostart run</string>`) ||
		strings.Contains(string(plist), `<&>`) {
		t.Fatalf("profile escaped its positional argument:\n%s", plist)
	}
	cfg.Profile = "work\nExecStart=/bin/false"
	if _, err := cfg.SystemdUnit(); err == nil {
		t.Fatal("newline in profile accepted")
	}
}

// (j) Installing a RunAtLoad agent must leave execution to the next login.
func TestLaunchdInstallDefersExecutionUntilLogin(t *testing.T) {
	dir := t.TempDir()
	cfg := ServiceConfig{
		GOOS:            "darwin",
		Exe:             "/opt/agent-deck",
		LaunchAgentsDir: filepath.Join(dir, "LaunchAgents"),
		LogDir:          filepath.Join(dir, "logs"),
	}
	plan, err := InstallPlan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	if err := plan.Execute(runner, nil); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("install contacted launchctl: %v", runner.calls)
	}
	data, err := os.ReadFile(cfg.PlistPath())
	if err != nil || !strings.Contains(string(data), "<key>RunAtLoad</key>\n    <true/>") {
		t.Fatalf("missing login activation: %s err=%v", data, err)
	}
	info, err := os.Stat(cfg.PlistPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("plist permissions: info=%v err=%v", info, err)
	}
	info, err = os.Stat(cfg.LogDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("log directory: info=%v err=%v", info, err)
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
