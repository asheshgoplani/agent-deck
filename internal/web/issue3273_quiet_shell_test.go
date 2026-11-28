package web

import (
	"os/exec"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3273 for sessions with no hook record: a shell, or a tool without
// hooks, gets its verdict from the pane alone, so a quiet pane must not be
// probed again on every reload either.

// quietShellFleet seeds n sessions of tools without hooks on live panes and
// waits until the panes have been quiet for longer than quietPaneAge.
func quietShellFleet(t *testing.T, n int, tools []string) (*SessionDataService, map[string]string) {
	t.Helper()
	profile := seedMenuStatusPassFleetOf(t, n, tools, []string{"idle", "waiting"})
	time.Sleep(3 * time.Second) // older than the quiet-pane threshold
	svc := NewSessionDataService(profile)
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return map[string]*session.HookStatus{} }
	first, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	want := menuSessionStatuses(first)
	if len(want) != n {
		t.Fatalf("sessions %d, want %d", len(want), n)
	}
	return svc, want
}

// reloadCharged runs one reload and returns the tmux processes it started.
func reloadCharged(t *testing.T, svc *SessionDataService) (int64, map[string]string) {
	t.Helper()
	before := tmux.SnapshotStarts()
	snap, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	return before.Charged(), menuSessionStatuses(snap)
}

// TestLoadMenuSnapshot_QuietShellSessionsAreNotRecaptured: sessions with no
// hook record (shells, tools without hooks) are not probed again while their
// pane has not moved, and they keep the verdict of the first load.
func TestLoadMenuSnapshot_QuietShellSessionsAreNotRecaptured(t *testing.T) {
	const n, reloads = 20, 4
	svc, want := quietShellFleet(t, n, []string{"shell", "codex"})
	var charged int64
	for r := 0; r < reloads; r++ {
		c, got := reloadCharged(t, svc)
		charged += c
		for id, w := range want {
			if got[id] != w {
				t.Errorf("reload %d: session %s status %q, first load %q", r, id, got[id], w)
			}
		}
	}
	perSession := float64(charged) / float64(n*reloads)
	t.Logf("%d sessions, %d reloads: %d tmux processes, %.2f per session per reload; statuses %v",
		n, reloads, charged, perSession, want)
	// Each reload still re-lists sessions and panes once (shared by the
	// fleet). Anything per session means quiet panes were re-probed.
	if perSession > 0.25 {
		t.Fatalf("quiet sessions without hooks re-probed on every reload: %.2f tmux processes per session per reload, want <= 0.25", perSession)
	}
}

// TestLoadMenuSnapshot_QuietShellReuseYieldsToPaneChange: for a shell with no
// hook record the pane is the only evidence, so an unchanged pane reuses the
// verdict, and a new pane title or a new foreground command (neither moves the
// pane's activity time) forces a real check on the next reload.
func TestLoadMenuSnapshot_QuietShellReuseYieldsToPaneChange(t *testing.T) {
	const n = 3
	svc, _ := quietShellFleet(t, n, []string{"shell"})
	socket := tmux.DefaultSocketName()
	tmuxCmd := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
	}

	quiet, _ := reloadCharged(t, svc)
	t.Logf("unchanged panes: %d tmux processes for %d shells", quiet, n)
	// The shared session and pane listings are the only processes left.
	if quiet > n {
		t.Fatalf("unchanged shell panes re-probed: %d tmux processes for %d sessions, want <= %d", quiet, n, n)
	}
	if again, _ := reloadCharged(t, svc); again > quiet+1 {
		t.Fatalf("second unchanged reload: %d tmux processes, first %d", again, quiet)
	}

	tmuxCmd("select-pane", "-t", "agentdeck_mp-0001", "-T", "new title")
	titled, _ := reloadCharged(t, svc)
	t.Logf("after a pane title change: %d tmux processes (unchanged %d)", titled, quiet)
	if titled <= quiet {
		t.Fatalf("a pane title change did not force a status check: %d tmux processes, unchanged reload %d", titled, quiet)
	}

	// The settled reload after the title change is quiet again.
	if settled, _ := reloadCharged(t, svc); settled > quiet+1 {
		t.Fatalf("reload after the title check: %d tmux processes, unchanged %d", settled, quiet)
	}

	// respawn-pane -k with a silent command changes pane_current_command
	// without new output.
	tmuxCmd("respawn-pane", "-k", "-t", "agentdeck_mp-0002", "sleep 300")
	time.Sleep(500 * time.Millisecond) // let the new process become the foreground command
	commanded, _ := reloadCharged(t, svc)
	t.Logf("after a foreground command change: %d tmux processes (unchanged %d)", commanded, quiet)
	if commanded <= quiet {
		t.Fatalf("a foreground command change did not force a status check: %d tmux processes, unchanged reload %d", commanded, quiet)
	}
}
