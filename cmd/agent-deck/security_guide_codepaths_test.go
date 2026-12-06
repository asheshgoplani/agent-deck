package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// These tests hold two of the guide's claims to the code paths behind them:
// what the older-install chmod steps touch, and which update switch stops
// which automatic check or install.

const securityGuideOlderChmodMarker = "chmod 700 ~/.agent-deck"

// An older install keeps config and data in one folder, ~/.agent-deck. Its
// data side holds scripts agent-deck writes 0755 (the conductor bridge), so
// the guide's older-install steps must tighten the folder and name the
// secret files one by one, never chmod 600 everything in it.
func TestSecurityGuide_OlderInstallChmodKeepsScriptsRunnable(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	md := securityGuideRepoFile(t, securityGuideRel)
	for _, p := range securityGuideParagraphs(md) {
		if strings.Contains(p, "~/.agent-deck") && strings.Contains(p, "files in") {
			t.Errorf("guide must not tell older installs to chmod the files in ~/.agent-deck (it holds 0755 scripts): %q", p)
		}
	}

	body, _ := securityGuideShellBlock(t, md, securityGuideOlderChmodMarker)
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	for _, f := range []string{"~/.agent-deck/config.toml", "~/.agent-deck/web-token"} {
		if !strings.Contains(body, "chmod 600") || !strings.Contains(body, f) {
			t.Errorf("older-install block must chmod 600 %s by name, got:\n%s", f, body)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "install -d") {
			t.Errorf("older-install block must not create ~/.agent-deck (that would make a legacy folder on a new install): %q", l)
		}
	}

	home := t.TempDir()
	legacy := filepath.Join(home, ".agent-deck")
	script := filepath.Join(legacy, "conductor", "bridge.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	writeModeFixture(t, filepath.Join(legacy, "config.toml"), "[updates]\n", 0o644)
	writeModeFixture(t, filepath.Join(legacy, "web-token"), "abc\n", 0o644)
	writeModeFixture(t, filepath.Join(legacy, "state.db"), "", 0o644)
	writeModeFixture(t, script, "#!/bin/sh\n", 0o755)
	for _, l := range lines {
		if out, err := runGuideShellLine(t, home, t.TempDir(), l); err != nil {
			t.Errorf("%q fails on an older install: %v\n%s", l, err, out)
		}
	}
	assertMode(t, legacy, 0o700)
	assertMode(t, filepath.Join(legacy, "config.toml"), 0o600)
	assertMode(t, filepath.Join(legacy, "web-token"), 0o600)
	assertMode(t, script, 0o755)
	assertMode(t, filepath.Join(legacy, "conductor"), 0o755)
}

// callersOf returns "file:func" (method as Recv.func) for every non-test
// function in dir whose body calls a selector or identifier named name.
func callersOf(t *testing.T, dir, name string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		fn := e.Name()
		if !strings.HasSuffix(fn, ".go") || strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, fn), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				rt := fd.Recv.List[0].Type
				if st, ok := rt.(*ast.StarExpr); ok {
					rt = st.X
				}
				if id, ok := rt.(*ast.Ident); ok {
					key = id.Name + "." + key
				}
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := c.Fun.(type) {
				case *ast.SelectorExpr:
					if f.Sel.Name == name {
						out[key] = true
					}
				case *ast.Ident:
					if f.Name == name {
						out[key] = true
					}
				}
				return true
			})
		}
	}
	return out
}

// funcRefs returns the non-test functions in dir (method as Recv.func) whose
// body mentions an identifier named name, called or not (a function value
// stored in a struct field counts).
func funcRefs(t *testing.T, dir, name string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		fn := e.Name()
		if !strings.HasSuffix(fn, ".go") || strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, fn), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				rt := fd.Recv.List[0].Type
				if st, ok := rt.(*ast.StarExpr); ok {
					rt = st.X
				}
				if id, ok := rt.(*ast.Ident); ok {
					key = id.Name + "." + key
				}
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == name {
					out[key] = true
				}
				return true
			})
		}
	}
	return out
}

// updateSwitchHome points HOME and XDG at a fresh folder, writes cfg as the
// user's config.toml and returns once the config cache sees it.
func updateSwitchHome(t *testing.T, cfg string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	path, err := session.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, home) {
		t.Fatalf("config path %s is outside the throwaway HOME %s", path, home)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
}

// timerInstalls runs the daily timer's decision (runUnattendedUpdate) with
// the gate and auto_install values the real timer wiring reads from config,
// a release available and fakes for every side effect; it reports whether
// it checked and whether it installed.
func timerInstalls(t *testing.T) (checked, installed bool) {
	t.Helper()
	wired, closeLog := realUnattendedDeps("timer")
	closeLog()
	h := newUnattendedHarness(t, availableInfo())
	h.deps.autoInstall = wired.autoInstall
	h.deps.off = wired.off
	runUnattendedUpdate(h.deps)
	for _, c := range h.calls {
		checked = checked || c == "check"
		installed = installed || strings.HasPrefix(c, "install ")
	}
	return checked, installed
}

// webInstalls runs `web --no-tui`'s installer, built the way
// startHeadlessAutoInstall builds it (notify-daemon runs the same one),
// with a release available and stubbed check and install, and reports
// whether it checked and whether it installed.
func webInstalls(t *testing.T) (checked, installed bool) {
	t.Helper()
	stubHeadlessSuppression(t, "")
	inst := newHeadlessAutoInstaller("/bin/agent-deck", func() bool { return false })
	if inst == nil {
		t.Fatal("an unsuppressed, non-Homebrew web --no-tui must build an installer")
	}
	// Wait for one check when the gate is open; with it closed there is
	// none to wait for, so give the loop a few ticks to prove it.
	var want int32
	if session.AutomaticUpdatesOff() == "" {
		want = 1
	}
	checks, installs := runHeadlessInstaller(t, inst, map[bool]time.Duration{true: 5 * time.Second, false: 300 * time.Millisecond}[want == 1], want)
	return checks > 0, installs > 0
}

// The guide's update switches must say what each one really covers:
// check_enabled = false turns off every automatic check and install (each
// automatic path asks the shared gate, AutomaticUpdatesOff), while
// auto_install = false (the guide's own turn-off block) plus removing the
// timer stops installs but leaves the checks.
func TestSecurityGuide_UpdateSwitchesMatchCodePaths(t *testing.T) {
	dirs := map[string]string{
		"agent-deck": ".",
		"ui":         filepath.Join("..", "..", "internal", "ui"),
		"session":    filepath.Join("..", "..", "internal", "session"),
		"update":     filepath.Join("..", "..", "internal", "update"),
	}
	// gateAskers finds every function that asks the gate, called or
	// passed as a value (the headless installer stores it in a field).
	gateAskers := func(t *testing.T) (map[string]bool, []string) {
		askers := map[string]bool{}
		for label, dir := range dirs {
			for k := range funcRefs(t, dir, "AutomaticUpdatesOff") {
				askers[label+":"+k] = true
			}
		}
		var got []string
		for k := range askers {
			got = append(got, k)
		}
		sort.Strings(got)
		return askers, got
	}

	t.Run("code paths", func(t *testing.T) {
		askers, got := gateAskers(t)
		for want, what := range map[string]string{
			"ui:Home.periodicUpdateCheck":         "the TUI's periodic check",
			"ui:Home.requestUpdateCheck":          "the TUI's checks",
			"agent-deck:printUpdateNotice":        "the CLI's update notice",
			"agent-deck:realUnattendedDeps":       "the daily timer (update --unattended)",
			"agent-deck:newHeadlessAutoInstaller": "web --no-tui and notify-daemon",
			"session:ShouldAutoUpdateRemotes":     "the update of older remotes",
		} {
			if !askers[want] {
				t.Errorf("guide says check_enabled = false stops %s; %s no longer asks AutomaticUpdatesOff (askers: %v)", what, want, got)
			}
		}
		if !callersOf(t, dirs["update"], "Off")["Installer.tick"] {
			t.Error("the headless installer (update.Installer.tick) no longer asks its Off gate before a check; the guide says check_enabled = false stops web --no-tui and notify-daemon")
		}
		if !callersOf(t, dirs["session"], "AutomaticUpdatesOff")["UpdateSettings.AutomaticUpdatesOff"] {
			t.Error("session.AutomaticUpdatesOff no longer reads the settings' gate; the guide's check_enabled claims rest on it")
		}
		if !callersOf(t, dirs["update"], "GetCheckEnabled")["UpdateSettings.AutomaticUpdatesOff"] && !callersOf(t, dirs["session"], "GetCheckEnabled")["UpdateSettings.AutomaticUpdatesOff"] {
			t.Error("the update gate no longer reads check_enabled")
		}
		if !callersOf(t, ".", "GetAutoInstall")["realUnattendedDeps"] || !callersOf(t, ".", "GetAutoInstall")["newHeadlessAutoInstaller"] {
			t.Error("the timer and web --no-tui must take their install switch from auto_install, as the guide says")
		}
		if !callersOf(t, ".", "newHeadlessAutoInstaller")["startHeadlessAutoInstall"] {
			t.Error("startHeadlessAutoInstall no longer builds newHeadlessAutoInstaller; the guide's notify-daemon and web --no-tui claims rest on it")
		}
	})

	// notify-daemon (the conductor's notifier service, which conductor setup
	// installs) runs the same headless installer as web --no-tui, so the
	// guide names it wherever it names web --no-tui.
	t.Run("notify-daemon runs the headless installer", func(t *testing.T) {
		if !funcRefs(t, ".", "realNotifyDaemonStart")["handleNotifyDaemon"] {
			t.Error("agent-deck notify-daemon (handleNotifyDaemon) no longer starts realNotifyDaemonStart")
		}
		if !funcRefs(t, ".", "startHeadlessAutoInstall")["realNotifyDaemonStart"] {
			t.Error("realNotifyDaemonStart no longer wires startHeadlessAutoInstall; update the guide's notify-daemon lines")
		}
		if !callersOf(t, ".", "headlessAutoInstall")["notifyDaemonStart.begin"] {
			t.Error("notifyDaemonStart.begin no longer calls headlessAutoInstall; update the guide's notify-daemon lines")
		}
		if !callersOf(t, ".", "InstallTransitionNotifierDaemon")["handleConductorSetup"] {
			t.Error("conductor setup no longer installs the notifier service; the guide says it does")
		}
		if s := realNotifyDaemonStart(); s.headlessAutoInstall == nil {
			t.Error("realNotifyDaemonStart has no headless installer")
		}
		for _, unit := range []string{"<string>notify-daemon</string>", "\" notify-daemon"} {
			src, err := os.ReadFile(filepath.Join("..", "..", "internal", "session", "conductor.go"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(src), unit) {
				t.Errorf("the notifier service unit no longer runs notify-daemon (%q missing)", unit)
			}
		}
	})

	// The control: with the defaults both paths check and install, so the
	// "off" cases below are not passing by accident.
	t.Run("defaults check and install from timer and web", func(t *testing.T) {
		updateSwitchHome(t, "[updates]\n")
		if checked, installed := timerInstalls(t); !checked || !installed {
			t.Errorf("with the defaults the timer checked=%v installed=%v; want both", checked, installed)
		}
		if checked, installed := webInstalls(t); !checked || !installed {
			t.Errorf("with the defaults web --no-tui checked=%v installed=%v; want both", checked, installed)
		}
	})

	for name, cfg := range map[string]string{
		"check_enabled false":   "[updates]\ncheck_enabled = false\n",
		"config does not parse": "[updates]\ncheck_enabled = true\n\n[ui]\nbroken = = 1\n",
	} {
		t.Run(name+" stops timer and web", func(t *testing.T) {
			updateSwitchHome(t, cfg)
			if session.AutomaticUpdatesOff() == "" {
				t.Fatal("fixture: the update gate is open")
			}
			if checked, installed := timerInstalls(t); checked || installed {
				t.Errorf("%s: the timer checked=%v installed=%v; the guide says it checks and installs nothing", name, checked, installed)
			}
			if checked, installed := webInstalls(t); checked || installed {
				t.Errorf("%s: web --no-tui and notify-daemon checked=%v installed=%v; the guide says they check and install nothing", name, checked, installed)
			}
		})
	}

	t.Run("guide turn-off block stops timer and web installs", func(t *testing.T) {
		blocks, _ := splitMarkdown(securityGuideRepoFile(t, securityGuideRel))
		var cfg string
		for _, b := range blocks {
			if b.lang == "toml" && strings.Contains(b.body, "auto_install = false") {
				cfg = b.body
				break
			}
		}
		if cfg == "" {
			t.Fatal("guide has no toml block with auto_install = false")
		}
		updateSwitchHome(t, cfg)
		if s := session.GetUpdateSettings(); s.GetAutoInstall() || s.GetManageTimer() {
			t.Fatalf("guide turn-off block leaves auto_install=%v manage_timer=%v", s.GetAutoInstall(), s.GetManageTimer())
		}
		if checked, installed := timerInstalls(t); !checked || installed {
			t.Errorf("with the guide's turn-off block a leftover timer run checked=%v installed=%v; want it to check but not install", checked, installed)
		}
		if checked, installed := webInstalls(t); !checked || installed {
			t.Errorf("with the guide's turn-off block web --no-tui checked=%v installed=%v; the guide says it still checks but does not install", checked, installed)
		}
	})

	t.Run("guide text", func(t *testing.T) {
		md := securityGuideRepoFile(t, securityGuideRel)
		rows := map[string]string{}
		for _, row := range securityGuideTableRows(md, "| Setting | Default |") {
			if len(row) >= 3 {
				rows[strings.Trim(row[0], "`")] = row[2]
			}
		}
		ce := rows["[updates] check_enabled"]
		for _, w := range []string{"every automatic", "TUI", "CLI", "daily timer", "web --no-tui", "notify-daemon"} {
			if !strings.Contains(ce, w) {
				t.Errorf("check_enabled row must say it covers every automatic check and install, the TUI, CLI notice, daily timer, web --no-tui and notify-daemon (missing %q): %q", w, ce)
			}
		}
		if strings.Contains(ce, "not ") {
			t.Errorf("check_enabled row must not exclude any automatic path; every one asks the gate: %q", ce)
		}
		ai := rows["[updates] auto_install"]
		for _, w := range []string{"TUI", "daily timer", "web --no-tui", "notify-daemon"} {
			if !strings.Contains(ai, w) {
				t.Errorf("auto_install row must name every unattended installer (missing %q): %q", w, ai)
			}
		}
		found, off, named := false, false, false
		for _, p := range securityGuideParagraphs(md) {
			if strings.Contains(p, "check_enabled") && (strings.Contains(p, "not enough") || strings.Contains(p, "do not read it") || strings.Contains(p, "stops only")) {
				t.Errorf("guide still says check_enabled = false misses some paths; every automatic path asks the gate: %q", p)
			}
			if strings.Contains(p, "auto_install = false") && strings.Contains(p, "timer") && strings.Contains(p, "web --no-tui") && strings.Contains(p, "notify-daemon") && strings.Contains(p, "stops unattended installs") {
				found = true
			}
			if strings.Contains(p, "check_enabled = false") && strings.Contains(p, "every automatic") {
				off = true
				for _, w := range []string{"TUI", "daily timer", "web --no-tui", "notify-daemon", "remotes", "does not parse", "`agent-deck update`"} {
					if !strings.Contains(p, w) {
						t.Errorf("the check_enabled = false paragraph must name %q: %q", w, p)
					}
				}
			}
			if strings.Contains(p, "notify-daemon") && strings.Contains(p, "conductor setup") {
				named = true
			}
		}
		if !found {
			t.Error("guide must say auto_install = false plus removing the timer stops unattended installs, web --no-tui and notify-daemon included")
		}
		if !off {
			t.Error("guide must say check_enabled = false turns off every automatic check and install")
		}
		if !named {
			t.Error("guide must say what notify-daemon is: the conductor's notifier service that agent-deck conductor setup installs")
		}
	})
}

// guideBlockLines returns the non-empty lines of the guide's bash block that
// contains marker.
func guideBlockLines(t *testing.T, md, marker string) []string {
	t.Helper()
	body, _ := securityGuideShellBlock(t, md, marker)
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// runGuideLinesClean runs each line in home and fails on any non-zero exit
// or "No such file" message: pasted as written, no line may complain about a
// file or folder that is simply not there yet.
func runGuideLinesClean(t *testing.T, home string, lines []string) {
	t.Helper()
	for _, l := range lines {
		out, err := runGuideShellLine(t, home, t.TempDir(), l)
		if err != nil || strings.Contains(out, "No such file") {
			t.Errorf("%q: %v\n%s", l, err, out)
		}
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s must not be created by the guide's steps (stat err %v)", path, err)
	}
}

// Both "Check and fix modes" blocks must work on a machine that does not have
// every file yet: no data folder on a brand-new install, no web-token when the
// user never made one. Each guarded line skips what is not there, creates
// nothing it should not, and still tightens what is.
func TestSecurityGuide_ChmodBlocksSkipMissingFiles(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	md := securityGuideRepoFile(t, securityGuideRel)
	newLines := guideBlockLines(t, md, securityGuideChmodMarker)
	oldLines := guideBlockLines(t, md, securityGuideOlderChmodMarker)

	t.Run("new layout, nothing there yet", func(t *testing.T) {
		home := t.TempDir()
		runGuideLinesClean(t, home, newLines)
		cfg := filepath.Join(home, ".config", "agent-deck")
		assertMode(t, cfg, 0o700)
		assertMissing(t, filepath.Join(home, ".local", "share", "agent-deck"))
		assertMissing(t, filepath.Join(cfg, "config.toml"))
		assertMissing(t, filepath.Join(cfg, "web-token"))
		assertMissing(t, filepath.Join(home, ".agent-deck"))
	})

	for _, withToken := range []bool{true, false} {
		name := map[bool]string{true: "with", false: "without"}[withToken] + " web-token"

		t.Run("new layout "+name, func(t *testing.T) {
			home := t.TempDir()
			cfg := filepath.Join(home, ".config", "agent-deck")
			data := filepath.Join(home, ".local", "share", "agent-deck")
			for _, d := range []string{cfg, data} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			writeModeFixture(t, filepath.Join(cfg, "config.toml"), "[updates]\n", 0o644)
			if withToken {
				writeModeFixture(t, filepath.Join(cfg, "web-token"), "abc\n", 0o644)
			}
			runGuideLinesClean(t, home, newLines)
			assertMode(t, cfg, 0o700)
			assertMode(t, data, 0o700)
			assertMode(t, filepath.Join(cfg, "config.toml"), 0o600)
			if withToken {
				assertMode(t, filepath.Join(cfg, "web-token"), 0o600)
			} else {
				assertMissing(t, filepath.Join(cfg, "web-token"))
			}
		})

		t.Run("older install "+name, func(t *testing.T) {
			home := t.TempDir()
			legacy := filepath.Join(home, ".agent-deck")
			if err := os.MkdirAll(legacy, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(legacy, 0o755); err != nil {
				t.Fatal(err)
			}
			writeModeFixture(t, filepath.Join(legacy, "config.toml"), "[updates]\n", 0o644)
			if withToken {
				writeModeFixture(t, filepath.Join(legacy, "web-token"), "abc\n", 0o644)
			}
			runGuideLinesClean(t, home, oldLines)
			assertMode(t, legacy, 0o700)
			assertMode(t, filepath.Join(legacy, "config.toml"), 0o600)
			if withToken {
				assertMode(t, filepath.Join(legacy, "web-token"), 0o600)
			} else {
				assertMissing(t, filepath.Join(legacy, "web-token"))
			}
			assertMissing(t, filepath.Join(home, ".config", "agent-deck"))
		})
	}
}
