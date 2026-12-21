package statedb

import (
	"database/sql"
	"encoding/json"
	"math/rand"
	"os"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// walWriteMeter holds a read snapshot open on a separate connection so SQLite
// cannot reuse frame 0 of state.db-wal during measurement: every committed
// transaction that dirties a page must append its WAL frame(s) to state.db-wal.
// A separate observer connection also tracks PRAGMA data_version increments.
type walWriteMeter struct {
	t          *testing.T
	walPath    string
	pinDB      *sql.DB
	pinTx      *sql.Tx
	obsDB      *sql.DB
	lastVer    int64
	startBytes int64
}

func newWALWriteMeter(t *testing.T, db *StateDB) *walWriteMeter {
	t.Helper()
	if _, err := db.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	pinDB, err := sql.Open("sqlite", sqliteuri.File(db.Path())+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open pinDB: %v", err)
	}
	pinDB.SetMaxOpenConns(1)
	pinTx, err := pinDB.Begin()
	if err != nil {
		_ = pinDB.Close()
		t.Fatalf("begin pinTx: %v", err)
	}
	var dummy int
	_ = pinTx.QueryRow("SELECT count(*) FROM instances").Scan(&dummy)

	obsDB, err := sql.Open("sqlite", sqliteuri.File(db.Path())+"?_pragma=busy_timeout(5000)")
	if err != nil {
		_ = pinTx.Rollback()
		_ = pinDB.Close()
		t.Fatalf("open obsDB: %v", err)
	}
	obsDB.SetMaxOpenConns(1)
	var ver int64
	if err := obsDB.QueryRow("PRAGMA data_version").Scan(&ver); err != nil {
		t.Fatalf("initial data_version: %v", err)
	}
	m := &walWriteMeter{
		t:          t,
		walPath:    db.Path() + "-wal",
		pinDB:      pinDB,
		pinTx:      pinTx,
		obsDB:      obsDB,
		lastVer:    ver,
		startBytes: statFileSize(db.Path() + "-wal"),
	}
	t.Cleanup(func() {
		_ = m.pinTx.Rollback()
		_ = m.pinDB.Close()
		_ = m.obsDB.Close()
	})
	return m
}

func statFileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// sample returns WAL bytes appended since the meter started and whether
// PRAGMA data_version changed since the previous sample.
func (m *walWriteMeter) sample() (walBytes int64, committed bool) {
	m.t.Helper()
	walBytes = statFileSize(m.walPath) - m.startBytes
	var ver int64
	if err := m.obsDB.QueryRow("PRAGMA data_version").Scan(&ver); err != nil {
		m.t.Fatalf("data_version: %v", err)
	}
	if ver != m.lastVer {
		committed = true
		m.lastVer = ver
	}
	return walBytes, committed
}

// TestIssue3414_UpsertSessionLink_NoOpWithinThrottleWritesZeroWALBytes proves
// that repeating an identical UpsertSessionLink across advancing timestamps
// within the throttle window produces zero SQLite WAL writes and zero commits,
// while genuine link mutations and timestamps >= 60s later still persist.
func TestIssue3414_UpsertSessionLink_NoOpWithinThrottleWritesZeroWALBytes(t *testing.T) {
	db := openTestDB(t)
	seedInstance(t, db, "inst-1", json.RawMessage(`{"claude_session_id":"conv-1"}`))

	t0 := time.Unix(1_796_274_400, 0).UTC()
	// Initial write establishes the authoritative link at t0.
	if err := upsertSessionLink(db.DB(), "inst-1", "claude", "conv-1", "", true, t0); err != nil {
		t.Fatalf("initial upsertSessionLink: %v", err)
	}

	meter := newWALWriteMeter(t, db)
	// Simulate 29 unchanged 2-second poll ticks within the 60s throttle window (t0+2s..t0+58s).
	const repeats = 29
	commits := 0
	for i := 1; i <= repeats; i++ {
		seen := t0.Add(time.Duration(i*2) * time.Second)
		if err := upsertSessionLink(db.DB(), "inst-1", "claude", "conv-1", "", true, seen); err != nil {
			t.Fatalf("repeat %d upsertSessionLink: %v", i, err)
		}
		if _, c := meter.sample(); c {
			commits++
		}
	}
	walBytes, _ := meter.sample()
	t.Logf("upsertSessionLink x%d unchanged (2s ticks over 58s): WAL bytes = %d (%.1f bytes/call, %.2f KB/hr single session), commits = %d",
		repeats, walBytes, float64(walBytes)/float64(repeats), float64(walBytes*60)/1024.0, commits)
	if walBytes != 0 || commits != 0 {
		t.Fatalf("unchanged upsertSessionLink x%d wrote %d WAL bytes across %d commits; want 0 bytes, 0 commits",
			repeats, walBytes, commits)
	}

	// Once >= 60s has elapsed, last_seen MUST advance.
	if err := upsertSessionLink(db.DB(), "inst-1", "claude", "conv-1", "", true, t0.Add(60*time.Second)); err != nil {
		t.Fatalf("post-throttle upsertSessionLink: %v", err)
	}
	links, err := db.ListSessionLinks("inst-1")
	if err != nil || len(links) != 1 || links[0].LastSeen != t0.Add(60*time.Second).Unix() {
		t.Fatalf("post-throttle last_seen did not advance: links=%+v err=%v", links, err)
	}

	// Genuine mutations must still persist immediately even within 60s.
	if err := upsertSessionLink(db.DB(), "inst-1", "claude", "conv-1", "remote-a", true, t0.Add(62*time.Second)); err != nil {
		t.Fatalf("host update upsertSessionLink: %v", err)
	}
	links, err = db.ListSessionLinks("inst-1")
	if err != nil || len(links) != 1 || links[0].Host != "remote-a" {
		t.Fatalf("host update did not persist: links=%+v err=%v", links, err)
	}

	// Rebinding to a new native id demotes the old link and inserts the new one.
	if err := db.UpsertSessionLink("inst-1", "claude", "conv-2", "", true); err != nil {
		t.Fatalf("rebind UpsertSessionLink: %v", err)
	}
	owner, err := db.AuthoritativeLinkOwner("claude", "conv-2")
	if err != nil || owner != "inst-1" {
		t.Fatalf("new link owner = %q (%v); want inst-1", owner, err)
	}
	if oldOwner, _ := db.AuthoritativeLinkOwner("claude", "conv-1"); oldOwner != "" {
		t.Fatalf("old link still authoritative: %q", oldOwner)
	}
}

// TestIssue3414_MergeRegistrySnapshots_IdenticalRowsWriteZeroWALBytes proves
// that saving unchanged instances and groups writes zero WAL bytes, while a
// real edit still commits.
func TestIssue3414_MergeRegistrySnapshots_IdenticalRowsWriteZeroWALBytes(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)

	rows := make([]*InstanceRow, 10)
	updates := make([]InstanceSnapshot, 10)
	for i := range rows {
		tool := "claude"
		td := json.RawMessage(`{"claude_session_id":"sess-` + string(rune('a'+i)) + `"}`)
		if i >= 7 {
			tool = "codex"
			td = json.RawMessage(`{"codex_session_id":"codex-` + string(rune('a'+i)) + `","codex_detected_at":1796274474}`)
		}
		rows[i] = &InstanceRow{
			ID:           "inst-" + string(rune('0'+i)),
			Title:        "session-" + string(rune('0'+i)),
			ProjectPath:  "/tmp/proj",
			GroupPath:    "default",
			Order:        i,
			Tool:         tool,
			Status:       "waiting",
			CreatedAt:    now,
			LastAccessed: now,
			ToolData:     td,
		}
		updates[i] = InstanceSnapshot{Desired: CloneInstanceRow(rows[i])}
	}
	groups := []GroupSnapshot{
		{Desired: &GroupRow{Path: "default", Name: "Default", Expanded: true, Order: 0}},
		{Desired: &GroupRow{Path: "work", Name: "Work", Expanded: false, Order: 1}},
	}

	committed, err := db.MergeRegistrySnapshots(updates, groups)
	if err != nil {
		t.Fatalf("initial MergeRegistrySnapshots: %v", err)
	}

	noopUpdates := make([]InstanceSnapshot, len(committed.Instances))
	for i, r := range committed.Instances {
		noopUpdates[i] = InstanceSnapshot{
			Original: CloneInstanceRow(r),
			Stored:   CloneInstanceRow(r),
			Desired:  CloneInstanceRow(r),
		}
	}
	noopGroups := make([]GroupSnapshot, len(committed.Groups))
	for i, g := range committed.Groups {
		c1, c2, c3 := *g, *g, *g
		noopGroups[i] = GroupSnapshot{Original: &c1, Stored: &c2, Desired: &c3}
	}

	meter := newWALWriteMeter(t, db)
	const passes = 30
	commits := 0
	for i := 0; i < passes; i++ {
		if _, err := db.MergeRegistrySnapshots(noopUpdates, noopGroups); err != nil {
			t.Fatalf("noop pass %d: %v", i, err)
		}
		if _, c := meter.sample(); c {
			commits++
		}
	}
	walBytes, _ := meter.sample()
	t.Logf("MergeRegistrySnapshots x%d unchanged (10 instances, 2 groups): WAL bytes = %d, commits = %d",
		passes, walBytes, commits)
	if walBytes != 0 || commits != 0 {
		t.Fatalf("unchanged MergeRegistrySnapshots x%d wrote %d WAL bytes across %d commits; want 0 bytes, 0 commits",
			passes, walBytes, commits)
	}

	// A real mutation must still commit.
	mutated := CloneInstanceRow(committed.Instances[0])
	mutated.Title = "renamed"
	noopUpdates[0].Desired = mutated
	if _, err := db.MergeRegistrySnapshots(noopUpdates, noopGroups); err != nil {
		t.Fatalf("mutated MergeRegistrySnapshots: %v", err)
	}
	got, err := db.LoadInstanceByID(mutated.ID)
	if err != nil || got == nil || got.Title != "renamed" {
		t.Fatalf("mutated title did not persist: got=%+v err=%v", got, err)
	}
}

// TestIssue3414_Property_TargetedWritersIdempotentZeroWAL is a property-style
// test checking that randomized schedules of unchanged writes across the
// targeted StateDB writers produce zero WAL bytes and zero commits, while
// every changed write persists accurately.
func TestIssue3414_Property_TargetedWritersIdempotentZeroWAL(t *testing.T) {
	db := openTestDB(t)
	now := time.Unix(1_796_274_400, 0).UTC()
	seedInstance(t, db, "prop-1", json.RawMessage(`{}`))

	if err := db.WriteStatus("prop-1", "waiting", "claude"); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteLastActivityAt("prop-1", now); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteLastAccessed("prop-1", now); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteAutoNameDescription("prop-1", "initial-task"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSessionLink("prop-1", "claude", "conv-prop", "", true); err != nil {
		t.Fatal(err)
	}

	meter := newWALWriteMeter(t, db)
	rng := rand.New(rand.NewSource(3414))
	curStatus := "waiting"
	curAct := now
	curAcc := now
	curDesc := "initial-task"
	curLink := "conv-prop"

	for step := 0; step < 60; step++ {
		mutate := rng.Intn(4) == 0 // 75% unchanged no-ops, 25% genuine mutations
		op := rng.Intn(5)
		beforeBytes, _ := meter.sample()

		switch op {
		case 0:
			if mutate {
				if curStatus == "waiting" {
					curStatus = "idle"
				} else {
					curStatus = "waiting"
				}
			}
			if err := db.WriteStatus("prop-1", curStatus, "claude"); err != nil {
				t.Fatalf("step %d WriteStatus: %v", step, err)
			}
		case 1:
			if mutate {
				curAct = curAct.Add(time.Duration(rng.Intn(10)+1) * time.Second)
			}
			if err := db.WriteLastActivityAt("prop-1", curAct); err != nil {
				t.Fatalf("step %d WriteLastActivityAt: %v", step, err)
			}
		case 2:
			if mutate {
				curAcc = curAcc.Add(time.Duration(rng.Intn(10)+1) * time.Second)
			}
			if err := db.WriteLastAccessed("prop-1", curAcc); err != nil {
				t.Fatalf("step %d WriteLastAccessed: %v", step, err)
			}
		case 3:
			if mutate {
				curDesc = "task-" + string(rune('a'+(step%26)))
			}
			if err := db.WriteAutoNameDescription("prop-1", curDesc); err != nil {
				t.Fatalf("step %d WriteAutoNameDescription: %v", step, err)
			}
		case 4:
			if mutate {
				curLink = "conv-" + string(rune('a'+(step%26)))
			}
			if err := db.UpsertSessionLink("prop-1", "claude", curLink, "", true); err != nil {
				t.Fatalf("step %d UpsertSessionLink: %v", step, err)
			}
		}

		afterBytes, committed := meter.sample()
		if !mutate && (afterBytes != beforeBytes || committed) {
			t.Fatalf("step %d op=%d unchanged write dirtied WAL: delta=%d bytes, committed=%v",
				step, op, afterBytes-beforeBytes, committed)
		}
	}

	row, err := db.LoadInstanceByID("prop-1")
	if err != nil || row == nil {
		t.Fatalf("LoadInstanceByID: %v", err)
	}
	if row.Status != curStatus {
		t.Errorf("Status = %q, want %q", row.Status, curStatus)
	}
	if row.LastAccessed.Unix() != curAcc.Unix() {
		t.Errorf("LastAccessed = %d, want %d", row.LastAccessed.Unix(), curAcc.Unix())
	}
	if row.AutoNameDescription != curDesc {
		t.Errorf("AutoNameDescription = %q, want %q", row.AutoNameDescription, curDesc)
	}
	owner, err := db.AuthoritativeLinkOwner("claude", curLink)
	if err != nil || owner != "prop-1" {
		t.Errorf("AuthoritativeLinkOwner(%q) = %q (%v), want prop-1", curLink, owner, err)
	}
}
