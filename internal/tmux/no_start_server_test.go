package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// These tests pin #3634's argv rule: every attach to an existing server
// carries tmux's -N (do not start a server) on tmux 3.2+, and exactly today's
// argv on an older tmux. The tmux version comes from the real version probe,
// pointed at a fake [tmux.binaries] binary that only answers -V. They use only
// APIs that also exist before the fix, so they build (and fail) on the base.

// fakeTmuxVersion configures socket's [tmux.binaries] entry as a stub whose
// `-V` prints "tmux <version>", so the version probe sees that tmux.
func fakeTmuxVersion(t *testing.T, socket, version string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "tmux")
	script := fmt.Sprintf("#!/bin/sh\necho 'tmux %s'\n", version)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	SetSocketBinaries(map[string]string{socket: bin})
	t.Cleanup(func() { SetSocketBinaries(nil) })
	return bin
}

// TestTmuxArgs_AttachNoStartServerFollowsTmuxVersion: the -N gate reads the
// socket's tmux version. tmux added -N in 3.2; an older (or unknown) tmux
// would reject the flag, so it keeps today's argv.
func TestTmuxArgs_AttachNoStartServerFollowsTmuxVersion(t *testing.T) {
	for i, tc := range []struct {
		version string
		want    bool
	}{
		{"3.2", true}, {"3.2a", true}, {"3.3a", true}, {"3.6a", true}, {"3.8", true},
		{"3.10", true}, {"4.0", true}, {"master", true}, {"next-3.9", true},
		{"3.1c", false}, {"3.1", false}, {"3.0a", false}, {"2.9a", false},
		{"garbage", false},
	} {
		socket := fmt.Sprintf("ver%d", i)
		fakeTmuxVersion(t, socket, tc.version)
		got := tmuxArgs(socket, "-u", "-C", "attach-session", "-t", "s")
		want := []string{"-u", "-L", socket, "-C", "attach-session", "-t", "s"}
		if tc.want {
			want = []string{"-u", "-L", socket, "-C", "-N", "attach-session", "-t", "s"}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("tmux %s: attach argv\n got:  %q\n want: %q", tc.version, got, want)
		}
	}
}

// TestTmuxArgs_OnlyAttachGetsNoStartServer: on a tmux with -N, only an
// attach gains it; a command that may start the first server, or any other
// command, is unchanged.
func TestTmuxArgs_OnlyAttachGetsNoStartServer(t *testing.T) {
	const socket = "nsnew"
	fakeTmuxVersion(t, socket, "3.6a")
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"control client", []string{"-u", "-C", "attach-session", "-t", "s"},
			[]string{"-u", "-L", socket, "-C", "-N", "attach-session", "-t", "s"}},
		{"interactive attach", []string{"-u", "attach-session", "-r", "-t", "s"},
			[]string{"-u", "-L", socket, "-N", "attach-session", "-r", "-t", "s"}},
		{"alias", []string{"attach", "-t", "s"},
			[]string{"-u", "-L", socket, "-N", "attach", "-t", "s"}},
		{"prefix", []string{"a", "-t", "s"},
			[]string{"-u", "-L", socket, "-N", "a", "-t", "s"}},
		{"global flags with values", []string{"-f", "/dev/null", "attach-session", "-t", "s"},
			[]string{"-u", "-L", socket, "-f", "/dev/null", "-N", "attach-session", "-t", "s"}},
		{"already -N", []string{"-N", "attach-session", "-t", "s"},
			[]string{"-u", "-L", socket, "-N", "attach-session", "-t", "s"}},
		{"chained new-session must still start a server", []string{"attach-session", "-t", "s", ";", "new-session", "-d"},
			[]string{"-u", "-L", socket, "attach-session", "-t", "s", ";", "new-session", "-d"}},
		{"chained after an escaped separator", []string{"attach-session", "-t", "s", "\\;", "start-server"},
			[]string{"-u", "-L", socket, "attach-session", "-t", "s", "\\;", "start-server"}},
		{"attach to a session named new", []string{"attach-session", "-t", "new"},
			[]string{"-u", "-L", socket, "-N", "attach-session", "-t", "new"}},
		{"new-session", []string{"new-session", "-d", "-s", "s"},
			[]string{"-u", "-L", socket, "new-session", "-d", "-s", "s"}},
		{"has-session on a session named attach", []string{"has-session", "-t", "=attach"},
			[]string{"-u", "-L", socket, "has-session", "-t", "=attach"}},
		{"send-keys typing a", []string{"send-keys", "-t", "s", "a"},
			[]string{"-u", "-L", socket, "send-keys", "-t", "s", "a"}},
	} {
		in := slices.Clone(tc.args)
		if got := tmuxArgs(socket, tc.args...); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got:  %q\n want: %q", tc.name, got, tc.want)
		}
		if !reflect.DeepEqual(tc.args, in) {
			t.Errorf("%s: tmuxArgs changed its input to %q", tc.name, tc.args)
		}
	}
}

// TestAttachCallSites_CarryNoStartServer pins the production builders the
// report names: controlpipe.go and keysender.go spawn through tmuxExec,
// pty.go through attachCmd / attachReadOnlyCmd.
func TestAttachCallSites_CarryNoStartServer(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    bool
	}{{"3.6a", true}, {"3.1c", false}} {
		socket := "cs" + strings.ReplaceAll(tc.version, ".", "")
		fakeTmuxVersion(t, socket, tc.version)
		s := &Session{Name: "agentdeck_x", SocketName: socket}
		for name, argv := range map[string][]string{
			"attachCmd":         s.attachCmd(context.Background()).Args,
			"attachReadOnlyCmd": s.attachReadOnlyCmd(context.Background()).Args,
			"control client":    tmuxExec(socket, "-u", "-C", "attach-session", "-t", s.Name).Args,
		} {
			if got := slices.Contains(argv, "-N"); got != tc.want {
				t.Errorf("tmux %s, %s argv %q: has -N = %v, want %v", tc.version, name, argv, got, tc.want)
			}
		}
	}
}

// hostAttachGlobals returns the global flags an attach to socket gets before
// "attach-session" on the tmux these tests run with: ["-N"] on tmux 3.2+,
// none before. For exact-argv tests that do not pin a tmux version.
func hostAttachGlobals(socket string) []string {
	major, minor, _, ok := splitTmuxVersion(socketTmuxVersionString(socket))
	if ok && (major > 3 || (major == 3 && minor >= 2)) {
		return []string{"-N"}
	}
	return nil
}
