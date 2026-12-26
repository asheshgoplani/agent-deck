package web

import (
	"reflect"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// withAttachGlobals is head (the binary and global flags) plus, on a tmux
// with -N (3.2+, #3634), "-N", then rest. -N and `attach-session -f` both
// arrived in tmux 3.2, so the existing -f capability check says which
// argv the tmux under test gets. versionSocket names the socket whose tmux
// runs the command ("" for the host's).
func withAttachGlobals(head []string, versionSocket string, rest ...string) []string {
	out := append([]string{}, head...)
	if tmux.SupportsAttachIgnoreSize(versionSocket) {
		out = append(out, "-N")
	}
	return append(out, rest...)
}

// TestTmuxAttachCommand_NoIgnoreSize: the web's tmux attach must NOT pass
// `-f ignore-size`. Earlier the bridge combined ignore-size with a manual
// `tmux resize-window` call (since reverted) which had the side effect of
// flipping the session option to `window-size=manual`, dragging the window
// for ALL attached clients (Ghostty, iTerm) — the dots-in-window bug.
// With ignore-size removed and resize-window dropped, the web client
// participates in tmux's `window-size=latest` arbitration (internal/tmux
// sharedview.go): the window follows the client that is using it. Phone
// terminals (`?ignore-size=1`) are the exception, see
// TestBridgeAttachCommand_PhoneIgnoreSizeNeedsTmux32.
func TestTmuxAttachCommand_NoIgnoreSize(t *testing.T) {
	t.Setenv("TMUX", "")

	cmd := tmuxAttachCommand("sess-1", "")

	wantArgs := withAttachGlobals([]string{"tmux", "-u"}, "", "attach-session", "-t", "sess-1")
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("unexpected args: got %v want %v", cmd.Args, wantArgs)
	}
}

func TestTmuxAttachCommandUsesSocketFromTMUXEnv(t *testing.T) {
	t.Setenv("TMUX", "/tmp/tmux-test.sock,12345,0")

	cmd := tmuxAttachCommand("sess-2", "")

	wantArgs := withAttachGlobals([]string{"tmux", "-u", "-S", "/tmp/tmux-test.sock"}, "tmux-test.sock", "attach-session", "-t", "sess-2")
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("unexpected args with TMUX env: got %v want %v", cmd.Args, wantArgs)
	}

	for _, env := range cmd.Env {
		if strings.HasPrefix(env, "TMUX=") {
			t.Fatalf("TMUX variable should be removed from command env, got %q", env)
		}
	}
}

// TestTmuxAttachCommand_SocketNameOverridesEnv: when the per-session socket
// name is explicit (MenuSession.TmuxSocketName, threaded through from
// Instance at v1.7.50), the legacy $TMUX env path is ignored and the web
// bridge targets the isolated agent-deck socket instead. This is the
// phase-1 guarantee for issue #687 users running `agent-deck web` inside
// their own tmux pane.
func TestTmuxAttachCommand_SocketNameOverridesEnv(t *testing.T) {
	// $TMUX is set to the user's default tmux — must be ignored because the
	// caller supplied an explicit socket name.
	t.Setenv("TMUX", "/tmp/tmux-1000/default,12345,0")

	cmd := tmuxAttachCommand("agentdeck-foo", "agent-deck")

	wantArgs := withAttachGlobals([]string{"tmux", "-u", "-L", "agent-deck"}, "agent-deck", "attach-session", "-t", "agentdeck-foo")
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("socket name must take precedence over $TMUX env\n got:  %v\n want: %v", cmd.Args, wantArgs)
	}

	// TMUX must be stripped so tmux-in-tmux refuse-to-nest guards don't trip.
	for _, env := range cmd.Env {
		if strings.HasPrefix(env, "TMUX=") {
			t.Fatalf("TMUX variable should be removed when socket name is set, got %q", env)
		}
	}
}

// TestResize_RejectsNonsensicalDimensions: the web bridge must reject resize
// requests with dimensions too small to be a real terminal. When xterm.js
// calls fitAddon.fit() on a display:none container, it computes cols≈2 rows≈1
// which, if forwarded to the PTY, would make this 2x1 client the latest
// viewer, shrink the tmux window to it and corrupt all session output until
// someone else types.
func TestResize_RejectsNonsensicalDimensions(t *testing.T) {
	bridge := &tmuxPTYBridge{}

	cases := []struct {
		name string
		cols int
		rows int
	}{
		{"cols=2 rows=1 (hidden container)", 2, 1},
		{"cols=5 rows=2 (still too small)", 5, 2},
		{"cols=9 rows=10 (just below col minimum)", 9, 10},
		{"cols=80 rows=2 (just below row minimum)", 80, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := bridge.Resize(tc.cols, tc.rows)
			if err == nil {
				t.Fatalf("Resize(%d, %d) should reject nonsensical dimensions", tc.cols, tc.rows)
			}
			if !strings.Contains(err.Error(), "too small") {
				t.Fatalf("expected 'too small' error, got: %v", err)
			}
		})
	}
}

func TestResize_AcceptsReasonableDimensions(t *testing.T) {
	bridge := &tmuxPTYBridge{}

	cases := []struct {
		name string
		cols int
		rows int
	}{
		{"minimum acceptable", 10, 3},
		{"typical terminal", 120, 40},
		{"wide monitor", 300, 80},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := bridge.Resize(tc.cols, tc.rows)
			if err == nil {
				return
			}
			if strings.Contains(err.Error(), "too small") || strings.Contains(err.Error(), "too large") {
				t.Fatalf("Resize(%d, %d) should not reject reasonable dimensions: %v", tc.cols, tc.rows, err)
			}
		})
	}
}

func TestResize_RejectsOversizedDimensions(t *testing.T) {
	bridge := &tmuxPTYBridge{}

	cases := []struct {
		name string
		cols int
		rows int
	}{
		{"cols above max", maxTerminalCols + 1, 24},
		{"rows above max", 80, maxTerminalRows + 1},
		{"cols uint16 wrap", 65536, 24},
		{"rows uint16 wrap", 80, 65536},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := bridge.Resize(tc.cols, tc.rows)
			if err == nil {
				t.Fatalf("Resize(%d, %d) should reject oversized dimensions", tc.cols, tc.rows)
			}
			if !strings.Contains(err.Error(), "too large") {
				t.Fatalf("expected 'too large' error, got: %v", err)
			}
		})
	}
}

// TestEnsureTERM exercises the launchd/systemd failure mode directly: a web
// daemon spawned by a supervisor inherits an environment with no TERM, and a
// tmux attach client with an unset/empty TERM aborts with "open terminal
// failed: terminal does not support clear". ensureTERM must guarantee a usable
// TERM describing the browser, not the daemon's launching terminal.
func TestEnsureTERM(t *testing.T) {
	const fallback = "TERM=xterm-256color"

	countTERM := func(env []string) (n int, last string) {
		for _, kv := range env {
			if strings.HasPrefix(kv, "TERM=") {
				n++
				last = kv
			}
		}
		return n, last
	}

	t.Run("unset TERM gets the fallback appended", func(t *testing.T) {
		env := []string{"PATH=/usr/bin", "HOME=/home/x"}
		got := ensureTERM(env)
		n, last := countTERM(got)
		if n != 1 || last != fallback {
			t.Fatalf("want exactly one %q, got n=%d last=%q (env=%v)", fallback, n, last, got)
		}
	})

	t.Run("empty TERM is replaced in place, not duplicated", func(t *testing.T) {
		env := []string{"TERM=", "PATH=/usr/bin"}
		got := ensureTERM(env)
		n, last := countTERM(got)
		if n != 1 {
			t.Fatalf("empty TERM must be replaced, not shadowed: got %d TERM entries (env=%v)", n, got)
		}
		if last != fallback {
			t.Fatalf("want TERM replaced with %q, got %q", fallback, last)
		}
	})

	t.Run("whitespace-only TERM is treated as empty and replaced", func(t *testing.T) {
		env := []string{"TERM=   ", "PATH=/usr/bin"}
		got := ensureTERM(env)
		n, last := countTERM(got)
		if n != 1 || last != fallback {
			t.Fatalf("whitespace TERM must be replaced: got n=%d last=%q (env=%v)", n, last, got)
		}
	})

	t.Run("inherited terminal types are replaced with the browser's type", func(t *testing.T) {
		for _, term := range []string{"xterm-ghostty", "screen-256color", "dumb"} {
			got := ensureTERM([]string{"TERM=" + term, "PATH=/usr/bin"})
			n, last := countTERM(got)
			if n != 1 || last != fallback {
				t.Fatalf("browser must not inherit %s: got n=%d last=%q", term, n, last)
			}
		}
	})

	t.Run("truecolor is advertised without duplicate environment keys", func(t *testing.T) {
		got := ensureTERM([]string{"TERM=xterm-ghostty", "TERM=dumb", "COLORTERM=", "COLORTERM=24bit", "PATH=/usr/bin"})
		n, last := countTERM(got)
		if n != 1 || last != fallback {
			t.Fatalf("want exactly one browser TERM, got %v", got)
		}
		colors := 0
		for _, kv := range got {
			if strings.HasPrefix(kv, "COLORTERM=") {
				colors++
				if kv != "COLORTERM=truecolor" {
					t.Fatalf("browser supports RGB, got %q", kv)
				}
			}
		}
		if colors != 1 || !strings.Contains(strings.Join(got, "\n"), "PATH=/usr/bin") {
			t.Fatalf("want truecolor and preserved PATH, got %v", got)
		}
	})

	t.Run("nil env is materialized and gets a TERM", func(t *testing.T) {
		got := ensureTERM(nil)
		if got == nil {
			t.Fatal("nil env must be materialized, got nil")
		}
		if n, _ := countTERM(got); n == 0 {
			t.Fatalf("materialized env must contain a TERM, got none (len=%d)", len(got))
		}
	})
}

// TestTmuxAttachCommand_InjectsTERM guards the wiring: the attach command's
// environment must always carry a non-empty TERM regardless of socket path, so
// the bridge renders under a TERM-less supervisor.
func TestTmuxAttachCommand_InjectsTERM(t *testing.T) {
	t.Setenv("TERM", "xterm-ghostty") // launcher differs from the browser
	t.Setenv("COLORTERM", "")

	for _, tc := range []struct {
		name       string
		socketName string
		tmuxEnv    string
	}{
		{"default server", "", ""},
		{"socket from TMUX env", "", "/tmp/tmux-test.sock,1,0"},
		{"explicit socket name", "agent-deck", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TMUX", tc.tmuxEnv)
			cmd := tmuxAttachCommand("sess", tc.socketName)
			found := false
			for _, kv := range cmd.Env {
				if kv == "TERM=xterm-256color" {
					found = true
				}
			}
			if !found {
				t.Fatal("attach command env must carry TERM=xterm-256color")
			}
		})
	}
}

// TestTmuxAttachCommand_WhitespaceSocketNameFallsBackToEnv: the same
// defensive trim we use elsewhere. A typo like `socket_name = "   "` in
// config must not send the web bridge to a phantom server named "   " —
// treat as empty and use the legacy env path.
func TestTmuxAttachCommand_WhitespaceSocketNameFallsBackToEnv(t *testing.T) {
	t.Setenv("TMUX", "/tmp/tmux-test.sock,12345,0")

	cmd := tmuxAttachCommand("sess-3", "   \t")

	wantArgs := withAttachGlobals([]string{"tmux", "-u", "-S", "/tmp/tmux-test.sock"}, "tmux-test.sock", "attach-session", "-t", "sess-3")
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("whitespace-only socket name must fall through to legacy TMUX env\n got:  %v\n want: %v", cmd.Args, wantArgs)
	}
}

// A phone terminal adds `-f ignore-size` only when the socket's tmux has
// attach-session -f (3.2+). An older or unknown tmux rejects the flag, so the
// phone attaches as before; desktop terminals never get it.
func TestBridgeAttachCommand_PhoneIgnoreSizeNeedsTmux32(t *testing.T) {
	t.Setenv("TMUX", "")
	plain := withAttachGlobals([]string{"tmux", "-u"}, "", "attach-session", "-t", "sess-1")
	flagged := append(append([]string{}, plain...), "-f", "ignore-size")
	for _, tc := range []struct {
		name       string
		supported  bool
		ignoreSize bool
		want       []string
	}{
		{"phone on tmux 3.2+", true, true, flagged},
		{"phone on older or unknown tmux", false, true, plain},
		{"desktop on tmux 3.2+", true, false, plain},
		{"desktop on older tmux", false, false, plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := socketSupportsAttachIgnoreSize
			t.Cleanup(func() { socketSupportsAttachIgnoreSize = orig })
			socketSupportsAttachIgnoreSize = func(string) bool { return tc.supported }
			if got := bridgeAttachCommand("sess-1", "", tc.ignoreSize).Args; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("args = %v, want %v", got, tc.want)
			}
		})
	}
}
