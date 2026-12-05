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

// funcsIn lists every function or method declared in one Go file.
func funcsIn(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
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
			out = append(out, key)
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
// the auto_install value the real timer wiring reads from config, a release
// available and fakes for every side effect; it reports whether it checked
// and whether it installed.
func timerInstalls(t *testing.T) (checked, installed bool) {
	t.Helper()
	wired, closeLog := realUnattendedDeps("timer")
	closeLog()
	h := newUnattendedHarness(t, availableInfo())
	h.deps.autoInstall = wired.autoInstall
	runUnattendedUpdate(h.deps)
	for _, c := range h.calls {
		checked = checked || c == "check"
		installed = installed || strings.HasPrefix(c, "install ")
	}
	return checked, installed
}

// webInstalls reports whether `web --no-tui`'s installer, built the way
// startHeadlessAutoInstall builds it, would install with this config.
func webInstalls(t *testing.T) bool {
	t.Helper()
	stubHeadlessSuppression(t, "")
	inst := newHeadlessAutoInstaller("/bin/agent-deck", func() bool { return false })
	if inst == nil {
		t.Fatal("an unsuppressed, non-Homebrew web --no-tui must build an installer")
	}
	return inst.Enabled == nil || inst.Enabled()
}

// The guide's update switches must say what each one really covers:
// check_enabled is read by the TUI and the CLI notice only, so the daily
// timer and `web --no-tui` still check and install with it off;
// auto_install = false (the guide's own turn-off block) plus removing the
// timer is what stops unattended installs everywhere.
func TestSecurityGuide_UpdateSwitchesMatchCodePaths(t *testing.T) {
	t.Run("code paths", func(t *testing.T) {
		readers := map[string]bool{}
		for label, dir := range map[string]string{
			"agent-deck": ".",
			"ui":         filepath.Join("..", "..", "internal", "ui"),
			"update":     filepath.Join("..", "..", "internal", "update"),
		} {
			for k := range callersOf(t, dir, "GetCheckEnabled") {
				readers[label+":"+k] = true
			}
		}
		var got []string
		for k := range readers {
			got = append(got, k)
		}
		sort.Strings(got)
		for _, want := range []string{"ui:Home.periodicUpdateCheck", "agent-deck:printUpdateNotice"} {
			if !readers[want] {
				t.Errorf("guide says check_enabled gates %s; it no longer reads it (readers: %v)", want, got)
			}
		}
		notReaders := []string{"agent-deck:runUnattendedUpdate", "agent-deck:realUnattendedDeps", "agent-deck:newHeadlessAutoInstaller", "agent-deck:startHeadlessAutoInstall",
			"agent-deck:handleNotifyDaemon", "agent-deck:realNotifyDaemonStart", "agent-deck:notifyDaemonStart.begin"}
		for _, fn := range funcsIn(t, filepath.Join("..", "..", "internal", "update", "autoinstall.go")) {
			notReaders = append(notReaders, "update:"+fn)
		}
		for _, k := range notReaders {
			if readers[k] {
				t.Errorf("%s now reads check_enabled; the guide says the timer and web --no-tui ignore it", k)
			}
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

	t.Run("check_enabled false still installs from timer and web", func(t *testing.T) {
		updateSwitchHome(t, "[updates]\ncheck_enabled = false\n")
		if session.GetUpdateSettings().GetCheckEnabled() {
			t.Fatal("fixture: check_enabled = false was not read")
		}
		if checked, installed := timerInstalls(t); !checked || !installed {
			t.Errorf("with check_enabled = false the timer checked=%v installed=%v; the guide says it still does both", checked, installed)
		}
		if !webInstalls(t) {
			t.Error("with check_enabled = false web --no-tui and notify-daemon no longer install; the guide says they still do")
		}
	})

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
		if webInstalls(t) {
			t.Error("with the guide's turn-off block web --no-tui would still install")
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
		for _, w := range []string{"TUI", "CLI", "not", "daily timer", "web --no-tui", "notify-daemon"} {
			if !strings.Contains(ce, w) {
				t.Errorf("check_enabled row must say it covers the TUI and the CLI notice, not the daily timer or web --no-tui (missing %q): %q", w, ce)
			}
		}
		ai := rows["[updates] auto_install"]
		for _, w := range []string{"TUI", "daily timer", "web --no-tui", "notify-daemon"} {
			if !strings.Contains(ai, w) {
				t.Errorf("auto_install row must name every unattended installer (missing %q): %q", w, ai)
			}
		}
		found, notEnough, named := false, false, false
		for _, p := range securityGuideParagraphs(md) {
			if strings.Contains(p, "check_enabled") && strings.Contains(p, "at all") {
				t.Errorf("guide says check_enabled stops checks at all; the timer and web --no-tui ignore it: %q", p)
			}
			if strings.Contains(p, "auto_install = false") && strings.Contains(p, "timer") && strings.Contains(p, "web --no-tui") && strings.Contains(p, "notify-daemon") && strings.Contains(p, "stops unattended installs") {
				found = true
			}
			if strings.Contains(p, "check_enabled = false") && strings.Contains(p, "not enough") {
				notEnough = true
				for _, w := range []string{"daily timer", "web --no-tui", "notify-daemon"} {
					if !strings.Contains(p, w) {
						t.Errorf("the check_enabled paragraph must name %s as something that ignores it: %q", w, p)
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
		if !notEnough {
			t.Error("guide must keep the paragraph saying check_enabled = false is not enough on its own")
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
