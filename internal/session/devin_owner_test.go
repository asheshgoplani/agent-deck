package session

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Ownership by lock file: Devin's session_locks/<id>.lock holds the PID of
// the devin process holding that session. A live instance binds only the
// session a process in its own pane holds.

// withDevinPaneTrees replaces the pane process-tree lookup: trees maps an
// instance ID to its pane's live PIDs; an instance not in it has no pane.
// Every fake PID is a live in-process devin agent unless a test replaces
// devinProcesses afterwards (withDevinProcessArgs, withDevinProcesses).
func withDevinPaneTrees(t *testing.T, trees map[string][]int) {
	t.Helper()
	old, oldProcs := devinPaneProcessTree, devinProcesses
	devinPaneProcessTree = func(i *Instance) ([]int, error) {
		if pids, ok := trees[i.ID]; ok {
			return pids, nil
		}
		return nil, errors.New("no live pane")
	}
	devinProcesses = func(pids []int) map[int]devinProcess {
		out := make(map[int]devinProcess, len(pids))
		for _, pid := range pids {
			out[pid] = devinProcess{comm: "devin", args: "/opt/devin/bin/devin acp --process-model=in-process"}
		}
		return out
	}
	t.Cleanup(func() { devinPaneProcessTree, devinProcesses = old, oldProcs })
}

// withDevinProcessArgs fakes the process table from command lines: args maps
// a live PID to its command line, whose first field's basename stands in
// for the executable name; a PID not in it is dead.
func withDevinProcessArgs(t *testing.T, args map[int]string) {
	t.Helper()
	procs := make(map[int]devinProcess, len(args))
	for pid, a := range args {
		comm := ""
		if f := strings.Fields(a); len(f) > 0 {
			comm = filepath.Base(f[0])
		}
		procs[pid] = devinProcess{comm: comm, args: a}
	}
	withDevinProcesses(t, procs)
}

// withDevinProcesses fakes the process table: procs maps a live PID to its
// executable name and command line; a PID not in it is dead.
func withDevinProcesses(t *testing.T, procs map[int]devinProcess) {
	t.Helper()
	old := devinProcesses
	devinProcesses = func(pids []int) map[int]devinProcess {
		out := map[int]devinProcess{}
		for _, pid := range pids {
			if p, ok := procs[pid]; ok {
				out[pid] = p
			}
		}
		return out
	}
	t.Cleanup(func() { devinProcesses = old })
}

// writeDevinLock writes session_locks/<id>.lock next to the fixture store.
func writeDevinLock(t *testing.T, dbPath, id string, pid int) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(dbPath), "session_locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir locks: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".lock"), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatalf("write lock: %v", err)
	}
}

// Two live instances in one directory, neither bound, both rows present and
// both newer than either launch: each binds the session its own pane holds,
// whatever the row order. A stale lock (dead PID) binds nobody.
func TestDevinOwnedSession_EachPaneBindsItsOwnSession(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "a-conversation", ws, launch.Add(10*time.Second), time.Now(), "")
	writeDevinFixtureSession(t, dbPath, "b-conversation", ws, launch.Add(20*time.Second), time.Now(), "")
	writeDevinFixtureSession(t, dbPath, "stale-conversation", ws, launch.Add(30*time.Second), time.Now(), "")
	writeDevinLock(t, dbPath, "a-conversation", 101)
	writeDevinLock(t, dbPath, "b-conversation", 202)
	writeDevinLock(t, dbPath, "stale-conversation", 999)
	// pane PID, then the devin child that holds the lock (as in pstree)
	withDevinPaneTrees(t, map[string][]int{"devin-a": {100, 101}, "devin-b": {200, 201, 202}})

	a := &Instance{ID: "devin-a", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	b := &Instance{ID: "devin-b", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	a.UpdateDevinSession() // the newest row is stale-conversation, then b's
	b.UpdateDevinSession()
	if got := a.devinBindingID(); got != "a-conversation" {
		t.Errorf("instance a bound %q, want a-conversation (its pane's lock)", got)
	}
	if got := b.devinBindingID(); got != "b-conversation" {
		t.Errorf("instance b bound %q, want b-conversation (its pane's lock)", got)
	}
}

// Ownership ignores time: a live instance resumed into an older conversation
// still binds it. And a pane that holds a session with no row yet (no
// prompt sent) is "not yet", never a fallback to the newest unowned row.
func TestDevinOwnedSession_IgnoresTimeAndNeverFallsBackWhenCheckable(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now()
	writeDevinFixtureSession(t, dbPath, "someone-elses-new-row", ws, launch, launch, "")
	writeDevinLock(t, dbPath, "no-row-yet", 301)
	withDevinPaneTrees(t, map[string][]int{"devin-pending": {300, 301}})

	inst := &Instance{ID: "devin-pending", Tool: "devin", ProjectPath: ws, LastStartedAt: launch.Add(-time.Second)}
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "" {
		t.Fatalf("bound %q, a row its pane does not hold", got)
	}

	// The pane's devin writes its row on the first prompt; it predates the
	// launch here (a resumed conversation) and still binds.
	writeDevinFixtureSession(t, dbPath, "no-row-yet", ws, launch.Add(-time.Hour), launch, "")
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "no-row-yet" {
		t.Fatalf("bound %q, want the pane's own no-row-yet", got)
	}
}

// When ownership cannot be checked (no live pane, or a store without a lock
// directory) and for remote instances, discovery falls back to the
// directory and time bound.
func TestDevinOwnedSession_FallsBackWhenUncheckable(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "newest-in-dir", ws, time.Now(), time.Now(), "")
	withDevinPaneTrees(t, map[string][]int{"devin-remote": {400}})

	// No lock directory at all (Devin changed its layout).
	noLocks := &Instance{ID: "devin-no-locks", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	if _, checked := noLocks.devinOwnedSession(); checked {
		t.Fatal("ownership reported checkable with no lock directory")
	}
	if got := noLocks.discoverDevinSession(launch); got != "newest-in-dir" {
		t.Fatalf("fallback discover = %q, want newest-in-dir", got)
	}

	// Lock directory present, pane gone (restart rediscovery after a reboot).
	writeDevinLock(t, dbPath, "unrelated", 12345)
	noPane := &Instance{ID: "devin-no-pane", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	if _, checked := noPane.devinOwnedSession(); checked {
		t.Fatal("ownership reported checkable with no live pane")
	}
	if got := noPane.devinResumeTarget(); got != "newest-in-dir" {
		t.Fatalf("restart rediscovery = %q, want the time-bounded fallback newest-in-dir", got)
	}

	// Remote instances keep the old behaviour even with a pane tree known.
	remote := &Instance{ID: "devin-remote", Tool: "devin", ProjectPath: ws, SSHHost: "build-box", LastStartedAt: launch}
	if _, checked := remote.devinOwnedSession(); checked {
		t.Fatal("ownership checked for a remote instance")
	}
}
