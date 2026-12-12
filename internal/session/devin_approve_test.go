package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Follow-ups from the maintainer's approval of #3346.

// The fallback's shared-folder check sees one folder through either
// spelling (a symlink and its target) and counts every unarchived unbound
// devin peer, a stopped one included: by time alone a new row could still
// be the peer's.
func TestDevinFallback_SharedFolderSeenThroughSymlinkAndAnyStatus(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	link := filepath.Join(t.TempDir(), "proj-link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	storage, err := NewStorageWithProfile("_devin_peer_spelling")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	start := time.Now().Add(-time.Minute)
	peer := NewInstanceWithTool("devin-peer-via-link", link, "devin") // same folder, other spelling
	peer.Status = StatusStopped
	self := NewInstanceWithTool("devin-self-real-path", ws, "devin")
	instances := []*Instance{peer, self}
	for _, inst := range instances {
		inst.GroupPath, inst.LastStartedAt, inst.tmuxSession = DefaultGroupPath, start, nil
	}
	if err := storage.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
		t.Fatalf("save: %v", err)
	}
	writeDevinFixtureSession(t, dbPath, "whose-row", ws, time.Now(), time.Now(), "")

	self.UpdateDevinSession()
	if got := self.devinBindingID(); got != "" {
		t.Fatalf("bound %q while a stopped unbound peer shares the folder through a symlink", got)
	}
}

// A stale lock keeps its dead PID. If the OS reuses that PID for a process
// in this pane that is not devin (a shell, a build), the old conversation
// must not be adopted: only a lock held by a devin process counts.
func TestDevinOwnedSession_StaleLockWithReusedPIDIsNotOwned(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "own-conversation", ws, launch.Add(10*time.Second), time.Now(), "")
	writeDevinFixtureSession(t, dbPath, "stale-old-conversation", ws, launch.Add(20*time.Second), time.Now(), "")
	writeDevinLock(t, dbPath, "own-conversation", 702)
	writeDevinLock(t, dbPath, "stale-old-conversation", 701) // dead PID, now reused below
	withDevinPaneTrees(t, map[string][]int{"devin-reused-pid": {700, 701, 702}})
	withDevinProcessArgs(t, map[int]string{
		700: "-bash",
		701: "-bash", // the stale lock's PID, reused by a shell in this pane
		702: "/opt/devin/bin/devin acp --process-model=in-process",
	})

	inst := &Instance{ID: "devin-reused-pid", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "own-conversation" {
		t.Fatalf("bound %q, want own-conversation (the stale lock's PID is not a devin process)", got)
	}
}

// With process_model = daemon, Devin CLI 3000.15.14 keeps every daemon-mode
// session in one shared "devin daemon run --for-client" process, and that
// process holds their locks. It is a child of whichever pane's devin started
// it first. Its locks therefore say nothing about which pane a session
// belongs to: the pane that started the daemon must not adopt them, and
// another daemon-mode pane must not wait forever for a lock of its own.
// Both fall back to the time-bound scan.
func TestDevinOwnedSession_DaemonHeldLocksAreNotAttributable(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "other-panes-conversation", ws, time.Now(), time.Now(), "")
	writeDevinLock(t, dbPath, "other-panes-conversation", 801)
	const daemon = "/opt/devin/bin/devin daemon run --for-client"

	// The pane that started the daemon: the daemon is in its process tree.
	starter := &Instance{ID: "devin-daemon-starter", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	withDevinPaneTrees(t, map[string][]int{starter.ID: {800, 801}, "devin-daemon-client": {900}})
	withDevinProcessArgs(t, map[int]string{800: "devin --process-model=daemon", 801: daemon, 900: "devin"})
	if sid, checked := starter.devinOwnedSession(); checked {
		t.Fatalf("devinOwnedSession = %q, checked; want unchecked (a daemon-held lock is not this pane's)", sid)
	}

	// Another daemon-mode pane: its devin holds no lock of its own.
	client := &Instance{ID: "devin-daemon-client", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	if sid, checked := client.devinOwnedSession(); checked {
		t.Fatalf("devinOwnedSession = %q, checked; want unchecked so the fallback can bind", sid)
	}
}

// A pane whose own devin runs in-process (its tree has the "devin acp
// --process-model=in-process" child) holds no lock before its first prompt.
// A daemon-mode devin elsewhere, in the same folder, must not make it fall
// back to the time-bound scan and bind that devin's conversation: the pane
// stays "not yet" until it holds a lock of its own.
func TestDevinOwnedSession_InProcessPaneIgnoresUnrelatedDaemon(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "daemon-mode-conversation", ws, time.Now(), time.Now(), "")
	writeDevinLock(t, dbPath, "daemon-mode-conversation", 1100)

	inst := &Instance{ID: "devin-in-process-pane", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	withDevinPaneTrees(t, map[string][]int{inst.ID: {1000, 1001}})
	withDevinProcessArgs(t, map[int]string{
		1000: "devin",
		1001: "/opt/devin/bin/devin acp --process-model=in-process", // no lock yet
		1100: "/opt/devin/bin/devin daemon run --for-client",        // outside agent-deck
	})
	if sid, checked := inst.devinOwnedSession(); !checked || sid != "" {
		t.Fatalf("devinOwnedSession = %q, checked %v; want a checked \"not yet\"", sid, checked)
	}
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "" {
		t.Fatalf("bound %q, the daemon-mode devin's conversation", got)
	}
}

// A daemon installed under a directory named "devin tools" reads two ways
// ("/opt/devin" running "tools/bin/devin daemon run", or the real daemon).
// Ownership is then uncheckable for both panes of the daemon-held fixture:
// the starter must not adopt the other pane's conversation, and the client
// must not skip the fallback.
func TestDevinOwnedSession_AmbiguousDaemonPathIsUncheckable(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "other-panes-conversation", ws, time.Now(), time.Now(), "")
	writeDevinLock(t, dbPath, "other-panes-conversation", 801)
	withDevinPaneTrees(t, map[string][]int{"devin-daemon-starter": {800, 801}, "devin-daemon-client": {900}})
	withDevinProcesses(t, map[int]devinProcess{
		800: {comm: "devin", args: "/opt/devin tools/bin/devin --process-model=daemon"},
		801: {comm: "devin", args: "/opt/devin tools/bin/devin daemon run --for-client"},
		900: {comm: "devin", args: "/opt/devin tools/bin/devin"},
	})
	for _, id := range []string{"devin-daemon-starter", "devin-daemon-client"} {
		inst := &Instance{ID: id, Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
		if sid, checked := inst.devinOwnedSession(); sid != "" || checked {
			t.Errorf("%s: devinOwnedSession = %q, checked %v; want \"\", unchecked", id, sid, checked)
		}
	}
}

func TestDevinProcessRoleAmbiguous(t *testing.T) {
	for args, want := range map[string]devinRole{
		"/opt/devin tools/bin/devin daemon run --for-client":                                    devinAmbiguous,
		"devin --message see /opt/devin/bin/devin acp --process-model=in-process":               devinAmbiguous,
		"/opt/devin tools/bin/devin":                                                            devinPlain,
		"/Users/me/My Apps/devin daemon run --for-client":                                       devinDaemon,
		"/home/u/.local/share/devin/cli/_versions/3000.15.14/bin/devin daemon run --for-client": devinDaemon,
	} {
		if got := devinProcessRole(devinProcess{comm: "devin", args: args}); got != want {
			t.Errorf("devinProcessRole(%q) = %v, want %v", args, got, want)
		}
	}
}

// A command line with thousands of "/devin " words (about 42 KiB) costs
// the same few allocations as a short one: each candidate reads only the
// next fields, and past devinMaxCandidates the process is ambiguous.
func TestDevinProcessRoleLongCommandLineStaysFlat(t *testing.T) {
	// Every candidate reads as a plain devin, so none disagrees early.
	long := devinProcess{comm: "devin", args: "/opt/devin/bin/devin --message" + strings.Repeat(" /devin", 6000)}
	short := devinProcess{comm: "devin", args: "/opt/devin/bin/devin --message hi"}
	shortAllocs := testing.AllocsPerRun(20, func() { devinProcessRole(short) })
	longAllocs := testing.AllocsPerRun(20, func() { devinProcessRole(long) })
	if longAllocs > shortAllocs+float64(devinMaxCandidates) {
		t.Fatalf("allocations: %v for %d bytes of args, %v for a short command line", longAllocs, len(long.args), shortAllocs)
	}
	if got := devinProcessRole(long); got != devinAmbiguous {
		t.Fatalf("role of the long command line = %v, want ambiguous", got)
	}
}

// A daemon-mode client whose prompt mentions the in-process subcommand is
// still a daemon client: the words in its --message are not its subcommand,
// so the pane is not taken for an in-process one and the fallback binds.
func TestDevinOwnedSession_DaemonClientPromptNamesSubcommand(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "other-panes-conversation", ws, time.Now(), time.Now(), "")
	writeDevinLock(t, dbPath, "other-panes-conversation", 801)
	withDevinPaneTrees(t, map[string][]int{"devin-daemon-starter": {800, 801}, "devin-daemon-client": {900}})
	withDevinProcessArgs(t, map[int]string{
		800: "devin --process-model=daemon",
		801: "/opt/devin/bin/devin daemon run --for-client",
		900: "devin --message explain devin acp --process-model=in-process please",
	})
	client := &Instance{ID: "devin-daemon-client", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	if sid, checked := client.devinOwnedSession(); checked {
		t.Fatalf("devinOwnedSession = %q, checked; want unchecked so the fallback can bind", sid)
	}
}

// An in-process agent installed under a directory named "my daemon run tools" is
// still an in-process agent, not the shared daemon: the lock it holds is
// its pane's own.
func TestDevinOwnedSession_InProcessUnderDaemonRunPath(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	writeDevinFixtureSession(t, dbPath, "own-conversation", ws, time.Now(), time.Now(), "")
	writeDevinLock(t, dbPath, "own-conversation", 1301)
	inst := &Instance{ID: "devin-daemon-run-path", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now().Add(-time.Minute)}
	withDevinPaneTrees(t, map[string][]int{inst.ID: {1300, 1301}})
	withDevinProcesses(t, map[int]devinProcess{
		1300: {comm: "devin", args: "/home/me/my daemon run tools/devin"},
		1301: {comm: "devin", args: "/home/me/my daemon run tools/devin acp --process-model=in-process"},
	})
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "own-conversation" {
		t.Fatalf("bound %q, want own-conversation held by the pane's in-process agent", got)
	}
}

// A pane with a clear in-process child binds its own lock or nothing, even
// when an ambiguous process is around: an external daemon whose install
// path reads two ways, or a launcher whose prompt names a devin path. The
// external conversation is the newest row in the folder, so a fallback
// would bind it. Checked before the child takes its lock and while it holds
// it.
func TestDevinOwnedSession_InProcessPaneIgnoresAmbiguousProcesses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher string
		daemon   string
	}{
		{name: "ambiguous external daemon", launcher: "devin", daemon: "/opt/devin tools/bin/devin daemon run --for-client"},
		{name: "launcher prompt names a devin path", launcher: "devin --message see /opt/devin/bin/devin acp --process-model=in-process", daemon: "/opt/devin/bin/devin daemon run --for-client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFastDevinDetection(t)
			dbPath := withDevinFixtureDB(t)
			ws := devinDetectWorkspace(t)
			launch := time.Now().Add(-time.Minute)
			writeDevinFixtureSession(t, dbPath, "own-conversation", ws, time.Now().Add(-10*time.Second), time.Now().Add(-10*time.Second), "")
			writeDevinFixtureSession(t, dbPath, "external-conversation", ws, time.Now(), time.Now(), "")
			writeDevinLock(t, dbPath, "external-conversation", 1100)

			inst := &Instance{ID: "devin-in-process-pane", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
			withDevinPaneTrees(t, map[string][]int{inst.ID: {1000, 1001}})
			withDevinProcesses(t, map[int]devinProcess{
				1000: {comm: "devin", args: tc.launcher},
				1001: {comm: "devin", args: "/opt/devin/bin/devin acp --process-model=in-process"},
				1100: {comm: "devin", args: tc.daemon},
			})
			inst.UpdateDevinSession()
			if got := inst.devinBindingID(); got != "" {
				t.Fatalf("before the child's lock: bound %q, want nothing yet", got)
			}
			writeDevinLock(t, dbPath, "own-conversation", 1001)
			inst.UpdateDevinSession()
			if got := inst.devinBindingID(); got != "own-conversation" {
				t.Fatalf("with the child's lock: bound %q, want own-conversation", got)
			}
		})
	}
}

// The devin check reads the executable name (ps ucomm), not the first argv
// field, so devin installed under a path with a space still counts.
func TestDevinOwnedSession_DevinUnderPathWithSpace(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	writeDevinFixtureSession(t, dbPath, "spaced-install", ws, time.Now(), time.Now(), "")
	writeDevinLock(t, dbPath, "spaced-install", 1201)
	inst := &Instance{ID: "devin-spaced-path", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now().Add(-time.Minute)}
	withDevinPaneTrees(t, map[string][]int{inst.ID: {1200, 1201}})
	withDevinProcesses(t, map[int]devinProcess{
		1200: {comm: "devin", args: "/Users/me/My Apps/devin"},
		1201: {comm: "devin", args: "/Users/me/My Apps/devin acp --process-model=in-process"},
	})
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "spaced-install" {
		t.Fatalf("bound %q, want spaced-install held by devin under a path with a space", got)
	}
}

func TestIsDevinProcess(t *testing.T) {
	for _, tc := range []struct {
		p    devinProcess
		want bool
	}{
		{devinProcess{"devin", "/home/u/.local/share/devin/cli/_versions/3000.15.14/bin/devin acp --process-model=in-process"}, true},
		{devinProcess{"devin", "devin --resume luminous-macaroni --permission-mode dangerous"}, true},
		{devinProcess{"devin", "/Users/me/My Apps/devin acp --process-model=in-process"}, true},
		{devinProcess{"bash", "-bash"}, false},
		{devinProcess{"python3", "/usr/bin/python3 devin.py"}, false},
		{devinProcess{"go", "go test ./internal/devin/..."}, false},
		{devinProcess{}, false},
	} {
		if got := isDevinProcess(tc.p); got != tc.want {
			t.Errorf("isDevinProcess(%+v) = %v, want %v", tc.p, got, tc.want)
		}
	}
}

// After devinStatusScanCap scans, capture slows down instead of stopping, so
// someone who types the first prompt late still gets bound. The test sets the
// slow cadence to zero so the next status pass is due at once.
func TestUpdateDevinSession_KeepsScanningSlowlyAfterCap(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	oldCap, oldCapped := devinStatusScanCap, devinStatusScanCapped
	devinStatusScanCap, devinStatusScanCapped = 2, 0
	t.Cleanup(func() { devinStatusScanCap, devinStatusScanCapped = oldCap, oldCapped })
	ws := devinDetectWorkspace(t)
	inst := &Instance{ID: "devin-late-typist", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now().Add(-time.Hour)}
	for k := 0; k < 2; k++ {
		inst.UpdateDevinSession() // the budget is spent with no row yet
	}
	writeDevinFixtureSession(t, dbPath, "typed-an-hour-later", ws, time.Now(), time.Now(), "")
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "typed-an-hour-later" {
		t.Fatalf("bound %q after the scan budget was spent, want the late row on the slow cadence", got)
	}
}

// When the fresh-restart clear cannot be saved, RestartFresh fails and the
// old process keeps running. The in-memory binding must then still name the
// conversation the store still holds, and discovery must not stay blocked
// waiting for a spawn that will not come.
func TestClearDevinBinding_FailedSaveKeepsBinding(t *testing.T) {
	inst := &Instance{ID: "devin-clear-unsaved", Tool: "devin", DevinSessionID: "still-stored", DevinDetectedAt: time.Unix(1796000000, 0)}
	storage, err := NewStorageWithProfile("_devin_clear_unsaved")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	db := storage.GetDB()
	statedb.SetGlobal(db)
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	if err := db.Close(); err != nil {
		t.Fatalf("close state db: %v", err)
	}

	if err := inst.clearSessionBindingForFreshStart(); err == nil {
		t.Fatal("the clear reported success although the empty binding was not stored")
	}
	if sid, at := inst.devinBinding(); sid != "still-stored" || !at.Equal(time.Unix(1796000000, 0)) {
		t.Fatalf("binding after a failed clear = %q at %v, want still-stored kept", sid, at)
	}
	inst.devinMu.Lock()
	awaiting := inst.devinAwaitingSpawn
	inst.devinMu.Unlock()
	if awaiting {
		t.Fatal("a failed clear left discovery blocked waiting for a new spawn")
	}
}

func TestIsDevinDaemonAndInProcessAgent(t *testing.T) {
	for _, tc := range []struct {
		p                 devinProcess
		daemon, inProcess bool
	}{
		{devinProcess{"devin", "/home/u/.local/share/devin/cli/_versions/3000.15.14/bin/devin daemon run --for-client"}, true, false},
		{devinProcess{"devin", "/Users/me/My Apps/devin daemon run --for-client"}, true, false},
		{devinProcess{"devin", "devin --process-model=daemon"}, false, false},
		{devinProcess{"devin", "devin daemon status"}, false, false},
		{devinProcess{"devin", "/opt/devin/bin/devin acp --process-model=in-process"}, false, true},
		{devinProcess{"devin", "/Users/me/My Apps/devin acp --process-model=in-process"}, false, true},
		{devinProcess{"bash", "-bash daemon run"}, false, false},
		{devinProcess{"bash", "bash acp --process-model=in-process"}, false, false},
		// Subcommand words in a prompt or a directory name are not the
		// subcommand: only the arguments right after the executable count.
		{devinProcess{"devin", "devin --message explain devin acp --process-model=in-process please"}, false, false},
		{devinProcess{"devin", "/opt/devin/bin/devin --message stop the devin daemon run --for-client"}, false, false},
		{devinProcess{"devin", "/home/u/my daemon run tools/devin acp --process-model=in-process"}, false, true},
		{devinProcess{"devin", "/home/u/acp --process-model=in-process/devin daemon run --for-client"}, true, false},
		// "/opt/devin tools/..." puts a word-ending "devin" inside the
		// install path: the command line reads two ways, so it is neither.
		{devinProcess{"devin", "/opt/devin tools/bin/devin daemon run --for-client"}, false, false},
		{devinProcess{"devin", "/opt/devin tools/bin/devin acp --process-model=in-process"}, false, false},
	} {
		if got := isDevinDaemon(tc.p); got != tc.daemon {
			t.Errorf("isDevinDaemon(%+v) = %v, want %v", tc.p, got, tc.daemon)
		}
		if got := isDevinInProcessAgent(tc.p); got != tc.inProcess {
			t.Errorf("isDevinInProcessAgent(%+v) = %v, want %v", tc.p, got, tc.inProcess)
		}
	}
}
