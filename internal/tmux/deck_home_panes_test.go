package tmux

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// fakeSocketTmux installs, for socketName, a [tmux.binaries] tmux that
// reports version and records every other call's argv (one token per line,
// calls separated by "---") in the returned log. Every call succeeds and
// prints nothing, so no tmux server is involved.
func fakeSocketTmux(t *testing.T, socketName, version string) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "tmux")
	logPath = filepath.Join(dir, "argv.log")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-V\" ]; then echo 'tmux " + version + "'; exit 0; fi\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\" >> '" + logPath + "'; done\n" +
		"printf -- '---\\n' >> '" + logPath + "'\n" +
		"exit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake tmux: %v", err)
	}
	SetSocketBinaries(map[string]string{socketName: bin})
	t.Cleanup(func() { SetSocketBinaries(nil) })
	return logPath
}

// recordedCalls splits a fakeSocketTmux log into per-call argv.
func recordedCalls(t *testing.T, logPath string) [][]string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read argv log: %v", err)
	}
	var calls [][]string
	var cur []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "---" {
			calls = append(calls, cur)
			cur = nil
			continue
		}
		cur = append(cur, line)
	}
	return calls
}

// callWith returns the first recorded call whose argv holds cmd.
func callWith(calls [][]string, cmd string) []string {
	for _, c := range calls {
		if slices.Contains(c, cmd) {
			return c
		}
	}
	return nil
}

// envValueAfterE returns the value of name in the argv's -e pairs.
func envValueAfterE(args []string, name string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-e" {
			if v, ok := strings.CutPrefix(args[i+1], name+"="); ok {
				return v, true
			}
		}
	}
	return "", false
}

func dedicatedSocket(t *testing.T) string {
	t.Helper()
	name, ok := agentpaths.HomeSocketName()
	if !ok {
		t.Fatal("HomeSocketName: no override active")
	}
	return name
}

// Codex review finding 3: the new-session -e gate read the HOST tmux while
// the spawn runs the socket's [tmux.binaries] binary. A 3.1 socket binary
// rejects new-session -e, so no -e may be emitted there, and since the pane
// cannot get the home on a shared socket the launch must be refused.
func TestDeckHome_NewSessionGateUsesSocketBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	const socket = "adh-shared-31"
	fakeSocketTmux(t, socket, "3.1")

	s := &Session{Name: "agentdeck_adh_31", SocketName: socket, LaunchAs: "direct"}
	_, args := s.startCommandSpec(home, "")
	if slices.Contains(args, "-e") {
		t.Errorf("new-session argv for a tmux 3.1 socket binary carries -e (host tmux gate): %q", args)
	}
	if SupportsLaunchEnvOn(socket) {
		t.Errorf("SupportsLaunchEnvOn(%q) = true for a tmux 3.1 socket binary", socket)
	}
	err := deckHomeNewSessionCheck(socket)
	if err == nil || !strings.Contains(err.Error(), "AGENT_DECK_HOME") {
		t.Errorf("deckHomeNewSessionCheck(shared 3.1 socket) = %v, want a refusal naming AGENT_DECK_HOME", err)
	}
}

// On the deck's own derived socket an old tmux is fine: every client that
// starts that server is this deck, so the server environment carries the home.
func TestDeckHome_NewSessionOldTmuxAllowedOnDedicatedSocket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	socket := dedicatedSocket(t)
	fakeSocketTmux(t, socket, "3.1")
	if err := deckHomeNewSessionCheck(socket); err != nil {
		t.Errorf("deckHomeNewSessionCheck(dedicated socket) = %v, want nil", err)
	}
}

// A socket binary with new-session -e gets the home as one -e token.
func TestDeckHome_NewSessionCarriesHomeOnNewTmux(t *testing.T) {
	home := filepath.Join(t.TempDir(), "my deck")
	t.Setenv("AGENT_DECK_HOME", home)
	const socket = "adh-shared-34"
	fakeSocketTmux(t, socket, "3.4")
	s := &Session{Name: "agentdeck_adh_34", SocketName: socket, LaunchAs: "direct"}
	_, args := s.startCommandSpec(t.TempDir(), "")
	if v, ok := envValueAfterE(args, "AGENT_DECK_HOME"); !ok || v != home {
		t.Errorf("new-session argv = %q, want -e AGENT_DECK_HOME=%s", args, home)
	}
	if err := deckHomeNewSessionCheck(socket); err != nil {
		t.Errorf("deckHomeNewSessionCheck(3.4) = %v, want nil", err)
	}
}

// Unset (or relative) AGENT_DECK_HOME: new-session argv is today's, in every
// launch mode, and nothing is refused.
func TestDeckHome_UnsetNewSessionArgvUnchanged(t *testing.T) {
	for _, value := range []string{"", "relative/deck"} {
		t.Setenv("AGENT_DECK_HOME", value)
		const socket = "adh-unset"
		fakeSocketTmux(t, socket, "2.9")
		for _, mode := range []string{"direct", "scope", "service"} {
			s := &Session{Name: "agentdeck_unset", SocketName: socket, LaunchAs: mode}
			_, args := s.startCommandSpec("/tmp", "")
			joined := strings.Join(args, "\x00")
			for _, bad := range []string{"AGENT_DECK_HOME", "--expand-environment", "--setenv"} {
				if strings.Contains(joined, bad) {
					t.Errorf("value %q mode %s: argv carries %q: %q", value, mode, bad, args)
				}
			}
			bin := BinaryFor(socket)
			want := append([]string{"-u", "-L", socket, "new-session", "-d", "-s", "agentdeck_unset", "-c", FormatLiteral("/tmp")}, "-x")
			inner := stripSystemdRunPrefix(args, bin)
			if mode == "direct" {
				inner = args
			}
			if len(inner) < len(want) || !slices.Equal(inner[:len(want)], want) {
				t.Errorf("value %q mode %s: inner tmux argv = %q, want prefix %q", value, mode, inner, want)
			}
		}
		if err := deckHomeNewSessionCheck(socket); err != nil {
			t.Errorf("value %q: deckHomeNewSessionCheck = %v, want nil", value, err)
		}
		if got := systemdRunLiteralTmuxArgs([]string{"-e", "X=$$"}); !slices.Equal(got, []string{"-e", "X=$$"}) {
			t.Errorf("value %q: systemdRunLiteralTmuxArgs changed argv: %q", value, got)
		}
	}
}

// Codex review finding 3: respawn-pane must hand the pane the home itself
// (tmux >= 3.0 has respawn-pane -e); inheriting the session environment
// cannot repair a session that never got it.
func TestDeckHome_RespawnPanePassesHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "deck;")
	t.Setenv("AGENT_DECK_HOME", home)
	const socket = "adh-respawn-31"
	logPath := fakeSocketTmux(t, socket, "3.1")
	s := &Session{Name: "agentdeck_respawn", SocketName: socket}
	if err := s.RespawnPane("echo hi"); err != nil {
		t.Fatalf("RespawnPane: %v", err)
	}
	call := callWith(recordedCalls(t, logPath), "respawn-pane")
	if call == nil {
		t.Fatal("no respawn-pane call recorded")
	}
	v, ok := envValueAfterE(call, "AGENT_DECK_HOME")
	if !ok {
		t.Fatalf("respawn-pane argv = %q, want -e AGENT_DECK_HOME", call)
	}
	// tmux drops a trailing ';' unless escaped (launchEnvToken).
	if v != filepath.Dir(home)+`/deck\;` {
		t.Errorf("respawn-pane AGENT_DECK_HOME token value = %q, want the launchEnvToken form of %q", v, home)
	}
	// -e must come before the pane command.
	if eIdx, bashIdx := slices.Index(call, "-e"), slices.Index(call, "-lc"); eIdx < 0 || bashIdx < 0 || eIdx > bashIdx {
		t.Errorf("respawn-pane argv = %q: -e must precede the command", call)
	}
}

func TestDeckHome_RespawnPaneRefusedOnSharedSocketWithoutE(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	const socket = "adh-respawn-29"
	logPath := fakeSocketTmux(t, socket, "2.9")
	s := &Session{Name: "agentdeck_respawn29", SocketName: socket}
	err := s.RespawnPane("echo hi")
	if err == nil || !strings.Contains(err.Error(), "AGENT_DECK_HOME") {
		t.Errorf("RespawnPane on a shared tmux 2.9 socket = %v, want a refusal naming AGENT_DECK_HOME", err)
	}
	if callWith(recordedCalls(t, logPath), "respawn-pane") != nil {
		t.Error("refused respawn still ran respawn-pane")
	}
}

func TestDeckHome_RespawnPaneOldTmuxDedicatedSocket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	socket := dedicatedSocket(t)
	logPath := fakeSocketTmux(t, socket, "2.9")
	s := &Session{Name: "agentdeck_respawnded", SocketName: socket}
	if err := s.RespawnPane("echo hi"); err != nil {
		t.Fatalf("RespawnPane on the dedicated socket: %v", err)
	}
	call := callWith(recordedCalls(t, logPath), "respawn-pane")
	if call == nil || slices.Contains(call, "-e") {
		t.Errorf("respawn-pane argv on tmux 2.9 = %q, want it run without -e", call)
	}
}

func TestDeckHome_UnsetRespawnAndWindowArgvUnchanged(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", "")
	const socket = "adh-unset-rw"
	logPath := fakeSocketTmux(t, socket, "2.9")
	s := &Session{Name: "agentdeck_unsetrw", SocketName: socket}
	if err := s.RespawnPane("echo hi"); err != nil {
		t.Fatalf("RespawnPane: %v", err)
	}
	if err := s.NewShellWindow(""); err != nil {
		t.Fatalf("NewShellWindow: %v", err)
	}
	if err := s.SplitShellPane(""); err != nil {
		t.Fatalf("SplitShellPane: %v", err)
	}
	calls := recordedCalls(t, logPath)
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	for cmd, want := range map[string][]string{
		"respawn-pane": {"-u", "-L", socket, "respawn-pane", "-k", "-t", "agentdeck_unsetrw:", bash, "-lc", "echo hi"},
		"new-window":   {"-u", "-L", socket, "new-window", "-P", "-F", "#{window_id}", "-t", "agentdeck_unsetrw", shell},
		"split-window": {"-u", "-L", socket, "split-window", "-h", "-t", "agentdeck_unsetrw", shell},
	} {
		if got := callWith(calls, cmd); !slices.Equal(got, want) {
			t.Errorf("%s argv = %q, want %q", cmd, got, want)
		}
	}
}

// Codex review finding 3: a new tab (new-window) and a split must get the
// home too.
func TestDeckHome_NewWindowAndSplitPassHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_DECK_HOME", home)
	const socket = "adh-window-31"
	logPath := fakeSocketTmux(t, socket, "3.1")
	s := &Session{Name: "agentdeck_window", SocketName: socket}
	if err := s.NewShellWindow(t.TempDir()); err != nil {
		t.Fatalf("NewShellWindow: %v", err)
	}
	if err := s.SplitShellPane(""); err != nil {
		t.Fatalf("SplitShellPane: %v", err)
	}
	calls := recordedCalls(t, logPath)
	for _, cmd := range []string{"new-window", "split-window"} {
		call := callWith(calls, cmd)
		if v, ok := envValueAfterE(call, "AGENT_DECK_HOME"); !ok || v != home {
			t.Errorf("%s argv = %q, want -e AGENT_DECK_HOME=%s", cmd, call, home)
		}
	}
}

func TestDeckHome_NewWindowRefusedOnSharedSocketWithoutE(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", t.TempDir())
	const socket = "adh-window-29"
	fakeSocketTmux(t, socket, "2.9")
	s := &Session{Name: "agentdeck_window29", SocketName: socket}
	if err := s.NewShellWindow(""); err == nil || !strings.Contains(err.Error(), "AGENT_DECK_HOME") {
		t.Errorf("NewShellWindow on a shared tmux 2.9 socket = %v, want a refusal naming AGENT_DECK_HOME", err)
	}
	if err := s.SplitShellPane(""); err == nil || !strings.Contains(err.Error(), "AGENT_DECK_HOME") {
		t.Errorf("SplitShellPane on a shared tmux 2.9 socket = %v, want a refusal naming AGENT_DECK_HOME", err)
	}
}

// fakeSystemdRun points the systemd-run version probe at a script printing
// "systemd <version>".
func fakeSystemdRun(t *testing.T, version string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "systemd-run")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'systemd " + version + " (" + version + ".1-1)'; echo '+PAM'; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake systemd-run: %v", err)
	}
	orig := systemdRunBinary
	systemdRunBinary = bin
	resetSystemdRunVersionCache()
	t.Cleanup(func() {
		systemdRunBinary = orig
		resetSystemdRunVersionCache()
	})
}

// Codex review finding 5: the service manager expands $VAR in a transient
// service's command line, so a '$' in the home must reach tmux literally.
// '%' specifiers are not expanded in a transient ExecStart and stay as is.
func TestDeckHome_SystemdRunServiceKeepsLiteralHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "d$HOME%n${X}")
	t.Setenv("AGENT_DECK_HOME", home)
	fakeSystemdRun(t, "255")
	// The home's own socket: only there does the unit carry the home
	// (TestDeckHome_SystemdRunServiceSharedSocketNoSetenv).
	socket := dedicatedSocket(t)
	fakeSocketTmux(t, socket, "3.4")
	s := &Session{Name: "agentdeck_svc", SocketName: socket, LaunchAs: "service"}
	launcher, args := s.startCommandSpec("/tmp", "")
	if launcher != "systemd-run" {
		t.Fatalf("launcher = %q, want systemd-run", launcher)
	}
	escaped := strings.ReplaceAll(home, "$", "$$")
	if v, ok := envValueAfterE(args, "AGENT_DECK_HOME"); !ok || v != escaped {
		t.Errorf("service argv AGENT_DECK_HOME token = %q (found %v), want %q so the manager's expansion gives back %q", v, ok, escaped, home)
	}
	if !slices.Contains(args, "--setenv=AGENT_DECK_HOME="+home) {
		t.Errorf("service argv = %q, want --setenv=AGENT_DECK_HOME=<home> so the server the unit starts carries it", args)
	}
	// The service -> scope -> direct fallback re-uses the tmux argv: it must
	// get the literal value back.
	inner := systemdRunLiteralTmuxArgs(stripSystemdRunPrefix(args, BinaryFor(socket)))
	if v, ok := envValueAfterE(inner, "AGENT_DECK_HOME"); !ok || v != home {
		t.Errorf("fallback tmux argv AGENT_DECK_HOME = %q, want %q", v, home)
	}
}

// systemd >= 254 can expand $VAR under --scope too (off by default, to be
// switched on in a future release): say no explicitly. Older systemd-run has
// no such flag and never expands under --scope.
func TestDeckHome_SystemdRunScopeVersionAware(t *testing.T) {
	home := filepath.Join(t.TempDir(), "d$HOME%n")
	t.Setenv("AGENT_DECK_HOME", home)
	const socket = "adh-scope"
	fakeSocketTmux(t, socket, "3.4")
	for _, tc := range []struct {
		version  string
		wantFlag bool
	}{{"255", true}, {"254", true}, {"249", false}} {
		fakeSystemdRun(t, tc.version)
		s := &Session{Name: "agentdeck_scope", SocketName: socket, LaunchAs: "scope"}
		_, args := s.startCommandSpec("/tmp", "")
		bin := BinaryFor(socket)
		flagIdx, binIdx := slices.Index(args, "--expand-environment=no"), slices.Index(args, bin)
		if got := flagIdx >= 0; got != tc.wantFlag {
			t.Errorf("systemd %s scope argv = %q: --expand-environment=no present = %v, want %v", tc.version, args, got, tc.wantFlag)
		}
		if flagIdx > binIdx {
			t.Errorf("systemd %s: --expand-environment=no after the command: %q", tc.version, args)
		}
		if v, ok := envValueAfterE(args, "AGENT_DECK_HOME"); !ok || v != home {
			t.Errorf("systemd %s scope AGENT_DECK_HOME token = %q, want literal %q", tc.version, v, home)
		}
		retry := buildScopeArgsFromTmuxArgs(s.Name, bin, []string{"new-session"})
		if got := slices.Contains(retry, "--expand-environment=no"); got != tc.wantFlag {
			t.Errorf("systemd %s scope retry argv = %q: flag present = %v, want %v", tc.version, retry, got, tc.wantFlag)
		}
	}
}

// Real tmux on a private -L socket: a server started WITHOUT the home (as by
// another deck) still gives respawned panes, new windows and splits the
// home of the deck that made them.
func TestDeckHome_RealTmuxRespawnAndNewWindowGetHome(t *testing.T) {
	requireTmux(t)
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("needs /proc to read pane environments")
	}
	socket, target := makeIsolatedServer(t) // started without AGENT_DECK_HOME
	home := filepath.Join(t.TempDir(), "my deck 'q'")
	t.Setenv("AGENT_DECK_HOME", home)

	s := &Session{Name: target, SocketName: socket}
	if err := s.RespawnPane("exec sleep 300"); err != nil {
		t.Fatalf("RespawnPane: %v", err)
	}
	if err := s.NewShellWindow(t.TempDir()); err != nil {
		t.Fatalf("NewShellWindow: %v", err)
	}
	if err := s.SplitShellPane(""); err != nil {
		t.Fatalf("SplitShellPane: %v", err)
	}
	out, err := exec.Command("tmux", "-L", socket, "list-panes", "-s", "-t", target, "-F", "#{window_index}.#{pane_index} #{pane_pid}").CombinedOutput()
	if err != nil {
		t.Fatalf("list-panes: %v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		t.Fatalf("panes = %q, want 3 (respawned, new window, split)", lines)
	}
	want := []byte("AGENT_DECK_HOME=" + home + "\x00")
	for _, line := range lines {
		pane, pid, _ := strings.Cut(line, " ")
		var env []byte
		deadline := time.Now().Add(5 * time.Second)
		for {
			env, err = os.ReadFile("/proc/" + pid + "/environ")
			if err == nil && bytes.Contains(env, want) {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("pane %s (pid %s) env lacks AGENT_DECK_HOME=%q (read err %v)", pane, pid, home, err)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}
