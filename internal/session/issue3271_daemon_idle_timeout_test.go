package session

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3271: idle timeouts (#1143) were enforced only inside the TUI's
// status sweep. With no TUI open (notify-daemon alone, or next to
// `web --no-tui`), a session past its idle timeout was never stopped. While
// no TUI runs, the daemon must enforce them; while a TUI runs, it must not.

// issue3271Setup saves one live shell session with a 1s idle timeout in a
// profile and returns a daemon that ticks the watcher on every pass.
func issue3271Setup(t *testing.T, profile string) (*TransitionDaemon, *Storage, *Instance) {
	t.Helper()
	skipIfNoTmuxBinary(t)
	inboxTestHome(t)
	storage, err := NewStorageWithProfile(profile)
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	t.Cleanup(func() { storage.Close() })

	inst := NewInstanceWithTool("idle-3271", t.TempDir(), "shell")
	if err := inst.tmuxSession.Start("exec sleep 3600"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	sess := inst.tmuxSession
	t.Cleanup(func() { _ = sess.Kill() })
	inst.Status = StatusIdle
	inst.IdleTimeoutSecs = 1
	if err := storage.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatalf("save: %v", err)
	}

	d := NewTransitionDaemon()
	d.idleTimeoutEvery = 0 // tick on every pass; production ticks every 60s
	return d, storage, inst
}

// issue3271IdleRows counts the idle-timeout-expired rows for id in
// session-lifecycle.jsonl.
func issue3271IdleRows(t *testing.T, id string) int {
	t.Helper()
	raw, err := os.ReadFile(GetSessionLifecycleLogPath())
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read lifecycle log: %v", err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev SessionLifecycleEvent
		if json.Unmarshal([]byte(line), &ev) == nil && ev.InstanceID == id && ev.Action == ReasonIdleTimeoutExpired {
			n++
		}
	}
	return n
}

func TestIssue3271_DaemonEnforcesIdleTimeoutWithoutTUI(t *testing.T) {
	profile := "_test-3271-no-tui"
	d, storage, inst := issue3271Setup(t, profile)

	d.syncProfile(profile) // baseline: the pane content is recorded
	time.Sleep(1500 * time.Millisecond)
	d.syncProfile(profile) // unchanged for longer than 1s: stop

	if issue3271PaneLive(t, inst) {
		t.Errorf("with no TUI running, a session idle past its 1s timeout still has a live tmux session")
	}
	if got := SavedRowStatus(storage, inst.ID); got != string(StatusStopped) {
		t.Errorf("with no TUI running, row status after the idle timeout = %q, want %q", got, StatusStopped)
	}
	if got := issue3271IdleRows(t, inst.ID); got != 1 {
		t.Errorf("with no TUI running, lifecycle idle-timeout-expired rows = %d, want 1", got)
	}

	d.syncProfile(profile) // stopped stays stopped: no second stop
	if got := issue3271IdleRows(t, inst.ID); got != 1 {
		t.Errorf("after another pass, lifecycle idle-timeout-expired rows = %d, want 1", got)
	}
}

func TestIssue3271_DaemonLeavesIdleTimeoutToLiveTUI(t *testing.T) {
	profile := "_test-3271-tui"
	d, storage, inst := issue3271Setup(t, profile)

	d.syncProfile(profile) // no TUI yet: the daemon records a baseline

	db := storage.GetDB()
	if err := db.RegisterInstance(false); err != nil {
		t.Fatalf("register instance: %v", err)
	}
	if err := db.Heartbeat(); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	time.Sleep(1500 * time.Millisecond)
	d.syncProfile(profile)

	if !issue3271PaneLive(t, inst) {
		t.Fatalf("with a TUI alive the daemon stopped the session; the TUI enforces idle timeouts then")
	}
	if got := issue3271IdleRows(t, inst.ID); got != 0 {
		t.Fatalf("with a TUI alive, lifecycle idle-timeout-expired rows = %d, want 0", got)
	}

	// The TUI closes. The daemon's first no-TUI pass only records a fresh
	// baseline: the one from before the TUI opened is more than 1s old and
	// must not count.
	if err := db.UnregisterInstance(); err != nil {
		t.Fatalf("unregister instance: %v", err)
	}
	d.syncProfile(profile)
	if !issue3271PaneLive(t, inst) {
		t.Fatalf("the first pass after the TUI closed stopped the session from a stale baseline")
	}
	time.Sleep(1500 * time.Millisecond)
	d.syncProfile(profile)
	if issue3271PaneLive(t, inst) {
		t.Errorf("after the TUI closed, the daemon did not stop a session idle past its timeout")
	}
	if got := issue3271IdleRows(t, inst.ID); got != 1 {
		t.Errorf("after the TUI closed, lifecycle idle-timeout-expired rows = %d, want 1", got)
	}
}

// issue3271PaneLive asks tmux directly (no cache) whether inst's session lives.
func issue3271PaneLive(t *testing.T, inst *Instance) bool {
	t.Helper()
	alive, err := tmux.ProbeSessionOnSocket(inst.tmuxSession.SocketName, inst.tmuxSession.TmuxName())
	if err != nil {
		t.Fatalf("probe tmux session: %v", err)
	}
	return alive
}
