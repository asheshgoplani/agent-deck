package web

import (
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3273: `agent-deck web` reloads its menu snapshot from storage about
// once a second while any client is connected, and every reload rebuilt each
// session and re-captured its pane, even for sessions whose hook said
// "waiting" and whose pane had not changed since the last reload: ~1.25
// processes per live session per second.

// quietHookFleet seeds n Claude sessions on live panes, every one with a
// "waiting" hook record (half fresh, half past the hook freshness window), and
// waits until the panes have been quiet for a few seconds.
func quietHookFleet(t *testing.T, n int) (string, map[string]*session.HookStatus) {
	t.Helper()
	profile := seedMenuStatusPassFleetOf(t, n, []string{"claude"}, []string{"waiting"})
	hooks := map[string]*session.HookStatus{}
	for i := 0; i < n; i++ {
		at := time.Now().Add(-5 * time.Second)
		if i%2 == 1 {
			at = time.Now().Add(-10 * time.Minute)
		}
		hooks[fmt.Sprintf("mp-%04d", i)] = &session.HookStatus{
			Status: "waiting", SessionID: fmt.Sprintf("claude-%d", i), Event: "Stop", UpdatedAt: at,
		}
	}
	time.Sleep(3 * time.Second) // older than the quiet-pane threshold
	return profile, hooks
}

// TestLoadMenuSnapshot_QuietHookSessionsAreNotRecaptured is the regression for
// #3273: once a reload has settled a session whose hook reports waiting, later
// reloads with the same hook record and no new pane activity reuse that verdict
// instead of probing tmux again for every session.
func TestLoadMenuSnapshot_QuietHookSessionsAreNotRecaptured(t *testing.T) {
	const n, reloads = 20, 5
	profile, hooks := quietHookFleet(t, n)
	svc := NewSessionDataService(profile)
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }

	first, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	want := menuSessionStatuses(first)
	if len(want) != n {
		t.Fatalf("sessions %d, want %d", len(want), n)
	}

	before := tmux.SnapshotStarts()
	for r := 0; r < reloads; r++ {
		snap, err := svc.LoadMenuSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		got := menuSessionStatuses(snap)
		for id, w := range want {
			if got[id] != w {
				t.Errorf("reload %d: session %s status %q, first load %q", r, id, got[id], w)
			}
		}
	}
	perSession := float64(before.Charged()) / float64(n*reloads)
	t.Logf("%d sessions, %d reloads: %d tmux processes, %.2f per session per reload; statuses %v",
		n, reloads, before.Charged(), perSession, want)
	// Each reload still re-lists sessions and panes once (2 processes, shared
	// by the fleet). Anything per session means quiet panes were re-probed.
	if perSession > 0.25 {
		t.Fatalf("quiet hook sessions re-probed on every reload: %.2f tmux processes per session per reload, want <= 0.25", perSession)
	}
}

// TestLoadMenuSnapshot_QuietReuseYieldsToNewEvidence pins that the reuse never
// hides a change: a new hook record and new pane output each force a real
// status check on the next reload.
func TestLoadMenuSnapshot_QuietReuseYieldsToNewEvidence(t *testing.T) {
	const n = 4
	profile, hooks := quietHookFleet(t, n)
	svc := NewSessionDataService(profile)
	svc.loadHookStatuses = func() map[string]*session.HookStatus { return hooks }
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}

	// A new hook event (the user sent a prompt) shows on the next reload.
	hooks["mp-0000"] = &session.HookStatus{
		Status: "running", SessionID: "claude-0", Event: "UserPromptSubmit", UpdatedAt: time.Now(),
	}
	snap, err := svc.LoadMenuSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := menuSessionStatuses(snap)["mp-0000"]; got != string(session.StatusRunning)+"/" {
		t.Fatalf("after a running hook event: status %q, want running", got)
	}

	// Quiet reload: no per-session probes.
	before := tmux.SnapshotStarts()
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	quiet := before.Charged()

	// New output on one pane: that session is checked again.
	socket := tmux.DefaultSocketName()
	if out, err := exec.Command("tmux", "-L", socket, "send-keys", "-t", "agentdeck_mp-0001", "echo hi", "Enter").CombinedOutput(); err != nil {
		t.Fatalf("send-keys: %v %s", err, out)
	}
	time.Sleep(1100 * time.Millisecond) // pane activity has one-second resolution
	before = tmux.SnapshotStarts()
	if _, err := svc.LoadMenuSnapshot(); err != nil {
		t.Fatal(err)
	}
	active := before.Charged()
	t.Logf("tmux processes: quiet reload %d, reload after pane output %d", quiet, active)
	if active <= quiet {
		t.Fatalf("pane output did not force a status check: %d tmux processes, quiet reload %d", active, quiet)
	}
}
