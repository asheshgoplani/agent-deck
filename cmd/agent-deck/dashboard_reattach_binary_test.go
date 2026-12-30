package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// dashboardTmuxStub writes an executable "tmux" printing "tmux <version>".
func dashboardTmuxStub(t *testing.T, version string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'tmux "+version+"'\n"), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	return bin
}

// TestDashboardHostAttach_ProbesLaunchedTmux: the hosted dashboard execs the
// tmux PATH resolves. The -N gate must read THAT executable's version
// (#3634), not the agent-deck-ui socket's [tmux.binaries] entry: 3.1c on
// PATH with 3.8a configured must not get -N (3.1c rejects it), and the
// reverse must keep it.
func TestDashboardHostAttach_ProbesLaunchedTmux(t *testing.T) {
	for _, tc := range []struct {
		path, configured string
		wantN            bool
	}{
		{path: "3.1c", configured: "3.8a", wantN: false},
		{path: "3.8a", configured: "3.1c", wantN: true},
	} {
		pathBin := dashboardTmuxStub(t, tc.path)
		t.Setenv("PATH", filepath.Dir(pathBin))
		tmux.SetSocketBinaries(map[string]string{dashboardHostSocket: dashboardTmuxStub(t, tc.configured)})
		t.Cleanup(func() { tmux.SetSocketBinaries(nil) })

		if got := slices.Contains(dashboardHostAttachArgs("deck-work"), "-N"); got != tc.wantN {
			t.Errorf("PATH tmux %s, configured %s: -N = %v, want %v", tc.path, tc.configured, got, tc.wantN)
		}
		if got := slices.Contains(dashboardHostAttachArgsFor(pathBin, "deck-work"), "-N"); got != tc.wantN {
			t.Errorf("launched %s, configured %s: -N = %v, want %v", tc.path, tc.configured, got, tc.wantN)
		}
	}
}

// TestDashboardHostAttachHint: the "attach by hand" line printed when the
// exec fails carries -N when the tmux the user would run supports it, so
// following it on a busy server cannot replace that server's socket.
func TestDashboardHostAttachHint(t *testing.T) {
	for version, want := range map[string]string{
		"3.8a": "tmux -L " + dashboardHostSocket + " -N attach -t deck-work",
		"3.1c": "tmux -L " + dashboardHostSocket + " attach -t deck-work",
	} {
		if got := dashboardHostAttachHint(dashboardTmuxStub(t, version), "deck-work"); got != want {
			t.Errorf("tmux %s: hint = %q, want %q", version, got, want)
		}
	}
}

// TestDashboardHostExecArgv_FollowsExecTarget: the argv exec'd must be
// gated on the executable that is exec'd (tmuxBin), even when it is not the
// tmux PATH resolves now: 3.1c on PATH with a 3.8a tmuxBin keeps -N, and
// the reverse drops it.
func TestDashboardHostExecArgv_FollowsExecTarget(t *testing.T) {
	for _, tc := range []struct {
		path, exec string
		wantN      bool
	}{
		{path: "3.1c", exec: "3.8a", wantN: true},
		{path: "3.8a", exec: "3.1c", wantN: false},
	} {
		t.Setenv("PATH", filepath.Dir(dashboardTmuxStub(t, tc.path)))
		argv := dashboardHostExecArgv(dashboardTmuxStub(t, tc.exec), "deck-work")
		if got := slices.Contains(argv, "-N"); got != tc.wantN {
			t.Errorf("PATH tmux %s, exec'd tmux %s: argv %q, -N = %v, want %v", tc.path, tc.exec, argv, got, tc.wantN)
		}
	}
}
