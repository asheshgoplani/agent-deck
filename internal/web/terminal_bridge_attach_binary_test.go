//go:build !windows

package web

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func writeWebTmuxStub(t *testing.T, version string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'tmux "+version+"'\n"), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	return bin
}

// TestTmuxAttachCommand_NoSelectorProbesLaunchedBinary: a web attach with no
// socket selector (no per-session socket, no $TMUX) launches the "tmux" PATH
// resolves. When PATH's head is a configured [tmux.binaries] directory, the
// -N gate must read THAT executable's version (#3634), not the host binary
// (which skips configured directories): a 3.1c launch must not get -N, a
// 3.8a launch must.
func TestTmuxAttachCommand_NoSelectorProbesLaunchedBinary(t *testing.T) {
	for _, tc := range []struct {
		head, rest string
		wantN      bool
	}{
		{head: "3.1c", rest: "3.8a", wantN: false},
		{head: "3.8a", rest: "3.1c", wantN: true},
	} {
		headBin := writeWebTmuxStub(t, tc.head)
		restBin := writeWebTmuxStub(t, tc.rest)
		t.Setenv("PATH", filepath.Dir(headBin)+string(os.PathListSeparator)+filepath.Dir(restBin))
		t.Setenv("TMUX", "")
		tmux.SetSocketBinaries(map[string]string{"other3634": headBin})
		t.Cleanup(func() { tmux.SetSocketBinaries(nil) })

		cmd := tmuxAttachCommand("my-session", "")
		if cmd.Path != headBin {
			t.Errorf("head %s: launched %q, want %q", tc.head, cmd.Path, headBin)
		}
		if got := slices.Contains(cmd.Args, "-N"); got != tc.wantN {
			t.Errorf("head %s (launched) / %s: -N = %v, want %v; argv %q", tc.head, tc.rest, got, tc.wantN, cmd.Args)
		}
	}
}

// TestTmuxAttachCommand_SelectorProbesLaunchedBinary: with an explicit
// socket, the launched binary is the socket's configured one and the gate
// follows it, whichever tmux is first on PATH.
func TestTmuxAttachCommand_SelectorProbesLaunchedBinary(t *testing.T) {
	for _, tc := range []struct {
		path, configured string
		wantN            bool
	}{
		{path: "3.1c", configured: "3.8a", wantN: true},
		{path: "3.8a", configured: "3.1c", wantN: false},
	} {
		pathBin := writeWebTmuxStub(t, tc.path)
		confBin := writeWebTmuxStub(t, tc.configured)
		t.Setenv("PATH", filepath.Dir(pathBin))
		t.Setenv("TMUX", "")
		tmux.SetSocketBinaries(map[string]string{"web3634b": confBin})
		t.Cleanup(func() { tmux.SetSocketBinaries(nil) })

		cmd := tmuxAttachCommand("my-session", "web3634b")
		if cmd.Path != confBin {
			t.Errorf("configured %s: launched %q, want %q", tc.configured, cmd.Path, confBin)
		}
		if got := slices.Contains(cmd.Args, "-N"); got != tc.wantN {
			t.Errorf("PATH %s / configured %s (launched): -N = %v, want %v; argv %q", tc.path, tc.configured, got, tc.wantN, cmd.Args)
		}
	}
}
