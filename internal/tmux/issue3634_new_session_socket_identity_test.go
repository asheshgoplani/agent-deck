package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #3634, guarded new-session retry: when Start's `-N new-session` fails,
// it may retry a plain new-session (which can start a server) only when the
// socket THAT SPAWN uses is missing. A socket-less session started inside a
// pane on a [tmux.binaries] socket is pinned to `-L default` in its argv,
// while $TMUX names the outer pane's socket. The retry decision has to look at
// the default socket the argv names, not at the outer one $TMUX names:
//
//   - outer socket present, default socket missing: the first default server
//     must still start (the retry must not be suppressed);
//   - outer socket missing, default socket present but refusing (a busy
//     server): the retry must not run, or it unlinks the busy server's socket.
//
// These tests use only APIs that also exist before the fix, so they build
// (and fail) on the base.

// configuredPaneDefaultSocket sets up a private TMUX_TMPDIR, a configured
// socket "deck36" whose pane this process runs in ($TMUX names it), and a
// socket-less session. It returns the outer ($TMUX) socket path and the
// default socket path the session's argv selects.
func configuredPaneDefaultSocket(t *testing.T) (outer, def string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	if v := socketTmuxVersionString(""); v == "" {
		t.Skip("tmux version unknown")
	} else if major, minor, _, ok := splitTmuxVersion(v); !ok || major < 3 || (major == 3 && minor < 2) {
		t.Skipf("tmux %s has no -N (needs 3.2+)", v)
	}
	tmp, err := os.MkdirTemp("", "ad3634d")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", tmp)
	t.Setenv("TMUX_PANE", "")
	outer = filepath.Join(dir, "deck36")
	def = filepath.Join(dir, defaultTmuxSocketName)
	t.Setenv("TMUX", outer+",4242,0")
	// The configured binary is only a marker here: it is never run, a
	// socket-less session uses the host tmux.
	SetSocketBinaries(map[string]string{"deck36": "/opt/tmux-3634/bin/tmux"})
	ResetSocketSessionCacheForTest()
	resetSocketMismatchCacheForTest()
	t.Cleanup(func() {
		SetSocketBinaries(nil)
		ResetSocketSessionCacheForTest()
		resetSocketMismatchCacheForTest()
		_ = os.RemoveAll(tmp)
	})
	// Publish a successful default listing through the shared cache, then
	// restore the real client for the guarded spawn.
	previous := os.Getenv("PATH")
	t.Setenv("PATH", filepath.Dir(writeTmuxStub(t, "echo 'other|1|0|@0|work'")))
	RefreshSessionCache()
	t.Setenv("PATH", previous)
	t.Cleanup(invalidateSessionAndPaneCaches)
	if found, fresh := defaultSocketListingFromCache("other"); !found || !fresh {
		t.Fatal("default server listing was not published")
	}
	return outer, def
}

// endPrivateDefaultSession ends a session that Start may have created on
// the private default server; with its last session gone that server exits.
func endPrivateDefaultSession(t *testing.T, s *Session) {
	t.Helper()
	t.Cleanup(func() { _ = tmuxExec("", "kill-session", "-t", s.Name).Run() })
}

// The spawn argv and $TMUX name two different sockets in this setup, which
// is what makes the retry decision socket-sensitive.
func TestIssue3634_ConfiguredPaneSpawnSelectsDefaultSocket(t *testing.T) {
	outer, def := configuredPaneDefaultSocket(t)
	s := &Session{Name: "issue3634-argv"}
	_, args := s.startCommandSpec(t.TempDir(), "")
	fromArgv := resolveTmuxSocketPath(os.Getenv, os.Getuid(), "", args)
	fromEnv := resolveTmuxSocketPath(os.Getenv, os.Getuid(), s.SocketName, nil)
	if fromArgv != def {
		t.Fatalf("spawn argv %q resolves to %q, want the default socket %q", args, fromArgv, def)
	}
	if fromEnv != outer {
		t.Fatalf("socket name + env resolves to %q, want the outer socket %q", fromEnv, outer)
	}
}

// Outer socket present, default socket missing: the guarded new-session
// fails with "error connecting to <default> (No such file or directory)".
// Nothing can be unlinked, so Start must retry without -N and start the
// default server. Checking the outer socket instead finds it present and
// fails the start.
func TestIssue3634_NewSessionRetryUsesSpawnSocketNotOuterTMUX_LiveOuter(t *testing.T) {
	outer, def := configuredPaneDefaultSocket(t)
	// A plain file stands for the outer server's socket: the retry check is
	// an Lstat, and the package's test isolation guard refuses any
	// socket-less spawn while $TMUX names an existing socket (it treats the
	// pane's server as the user's live one).
	if err := os.WriteFile(outer, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	calls := logTmuxCalls(t)
	s := NewSession("issue3634-outer-live", t.TempDir())
	endPrivateDefaultSession(t, s)
	defer func() { assertGuardedThenPlainStart(t, calls) }()
	if err := s.Start(""); err != nil {
		t.Fatalf("Start of a default-server session with its socket missing (outer $TMUX socket present): %v; "+
			"the first-server retry was suppressed by the outer socket (#3634)", err)
	}
	if _, err := os.Lstat(def); err != nil {
		t.Fatalf("no default server socket after Start: %v", err)
	}
}

// Outer socket missing, default socket present but refusing (a busy server):
// the guarded new-session fails with "no server running on <default>". Start
// must not retry plainly, which would unlink the busy server's socket.
// Checking the outer socket instead finds it missing and retries.
func TestIssue3634_NewSessionRetryUsesSpawnSocketNotOuterTMUX_MissingOuter(t *testing.T) {
	outer, def := configuredPaneDefaultSocket(t)
	refusingSocketFile(t, def)
	before, err := os.Lstat(def)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(outer); err == nil {
		t.Fatal("outer socket unexpectedly present")
	}

	s := NewSession("issue3634-outer-gone", t.TempDir())
	endPrivateDefaultSession(t, s)
	startErr := s.Start("")
	assertSocketFileKept(t, def, before, "Session.Start's new-session (outer $TMUX socket missing)")
	if startErr == nil {
		t.Fatal("Start reported success through a default socket that refuses every connection")
	}
}

// logTmuxCalls puts a tmux first on PATH that logs its arguments and runs the
// real one, and returns the log's path.
func logTmuxCalls(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	log := filepath.Join(t.TempDir(), "calls")
	exe := writeTmuxStub(t, "echo \"$@\" >>'"+log+"'\nexec '"+bin+"' \"$@\"")
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// assertGuardedThenPlainStart: the first new-session carried -N and only the
// retry did not. A plain start alone would create the session just as well.
func assertGuardedThenPlainStart(t *testing.T, log string) {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var guarded []bool
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, " new-session ") {
			guarded = append(guarded, strings.Contains(line, "-N new-session"))
		}
	}
	if len(guarded) != 2 || !guarded[0] || guarded[1] {
		t.Errorf("want one new-session with -N, then one without; got %v in:\n%s", guarded, raw)
	}
}
