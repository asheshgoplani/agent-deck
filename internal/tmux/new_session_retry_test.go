package tmux

import (
	"os"
	"path/filepath"
	"testing"
)

// spawnSocketPath follows the spawn's own argv and env, so a socket-less
// session pinned to "-L default" inside a configured pane resolves to the
// default socket, not to the outer socket $TMUX names (#3634).
func TestSpawnSocketPath_FollowsArgvAndEnv(t *testing.T) {
	const uid = 1000
	env := []string{"TMUX=/tmp/tmux-1000/deck36,4242,0", "TMUX_TMPDIR=/run/td"}
	cases := []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{"argv pins -L default over $TMUX", env, []string{"-u", "-L", "default", "-N", "new-session", "-d"}, "/run/td/tmux-1000/default"},
		{"argv -L name", env, []string{"-u", "-L", "work", "new-session"}, "/run/td/tmux-1000/work"},
		{"argv -S path", env, []string{"-u", "-S", "/x/y.sock", "new-session"}, "/x/y.sock"},
		{"no selector follows $TMUX", env, []string{"-u", "new-session"}, "/tmp/tmux-1000/deck36"},
		{"no selector, no $TMUX", []string{"TMUX_TMPDIR=/run/td"}, []string{"-u", "new-session"}, "/run/td/tmux-1000/default"},
		{"last entry wins, as in exec", []string{"TMUX_TMPDIR=/a", "TMUX_TMPDIR=/b"}, []string{"-L", "s", "new-session"}, "/b/tmux-1000/s"},
		{"empty env has no TMUX_TMPDIR", []string{}, []string{"-L", "s", "new-session"}, "/tmp/tmux-1000/s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := spawnSocketPath(tc.env, uid, tc.args); got != tc.want {
				t.Fatalf("spawnSocketPath(%q, %q) = %q, want %q", tc.env, tc.args, got, tc.want)
			}
		})
	}
	// What the guarded retry used to check: socket name + env, which here
	// is the outer socket, a different path from the spawn's.
	lookup := envListLookup(env)
	if got := resolveTmuxSocketPath(lookup, uid, "", nil); got != "/tmp/tmux-1000/deck36" {
		t.Fatalf("socket name + env = %q, want the outer socket", got)
	}
}

func TestSpawnSocketPath_NilEnvInheritsProcessEnv(t *testing.T) {
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", "/run/inherit")
	if got, want := spawnSocketPath(nil, 7, []string{"-L", "s", "new-session"}), "/run/inherit/tmux-7/s"; got != want {
		t.Fatalf("spawnSocketPath(nil env) = %q, want %q", got, want)
	}
}

// A plain retry only after tmux reported THIS spawn's socket missing and it
// still is; any other no-server diagnostic is a retryable failure.
func TestClassifyGuardedNewSessionFailure(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "default")
	present := filepath.Join(dir, "deck36")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		output string
		socket string
		want   guardedNewSessionFailure
	}{
		{"own socket reported missing and absent", "error connecting to " + missing + " (No such file or directory)\n", missing, guardedNewSessionRetryPlain},
		{"another socket reported missing", "error connecting to " + missing + " (No such file or directory)\n", present, guardedNewSessionTryAgain},
		{"own socket reported missing but present now", "error connecting to " + present + " (No such file or directory)\n", present, guardedNewSessionTryAgain},
		{"own socket refused", "no server running on " + missing + "\n", missing, guardedNewSessionTryAgain},
		{"own socket refused, file present", "no server running on " + present + "\n", present, guardedNewSessionTryAgain},
		{"unrelated failure", "duplicate session: x\n", missing, guardedNewSessionOtherFailure},
		{"empty output", "", missing, guardedNewSessionOtherFailure},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyGuardedNewSessionFailure(tc.output, tc.socket); got != tc.want {
				t.Fatalf("classify(%q, %q) = %d, want %d", tc.output, tc.socket, got, tc.want)
			}
		})
	}
}

func TestSameSocketPath(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		a, b string
		want bool
	}{
		{"/tmp/tmux-1/default", "/tmp/tmux-1/default", true},
		{"/private/tmp/tmux-1/default", "/tmp/tmux-1/default", true},
		{filepath.Join(real, "s"), filepath.Join(link, "s"), true},
		{filepath.Join(real, "s"), filepath.Join(link, "t"), false},
		{"/tmp/tmux-1/default", "/tmp/tmux-1/deck36", false},
		{"", "/tmp/tmux-1/default", false},
	}
	for _, tc := range cases {
		if got := sameSocketPath(tc.a, tc.b); got != tc.want {
			t.Errorf("sameSocketPath(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
