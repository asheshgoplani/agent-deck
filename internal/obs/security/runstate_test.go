package security

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func okProbes() []ProbeStatus {
	var out []ProbeStatus
	for _, n := range []string{probeLogins, probeFailedLogins, probeListenPorts, probeAuthorizedKeys, probeSecretFiles} {
		out = append(out, ProbeStatus{Name: n, Status: ProbeOK})
	}
	return out
}

func runReport(sigs ...Signal) Report {
	return Report{Signals: sigs, Probes: okProbes()}
}

func sortedKeys(sigs []Signal) []string {
	out := []string{}
	for _, s := range sigs {
		out = append(out, s.Key)
	}
	sort.Strings(out)
	return out
}

func equalKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A database without the signal table is "not available", not an error:
// stats reads it on every default run.
func TestReadSnapshotWithoutTable(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	snap, err := ReadSnapshot(context.Background(), db, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("ReadSnapshot on a database without the table: %v", err)
	}
	if snap.Available || len(snap.Latest) != 0 || len(snap.Unsafe) != 0 {
		t.Fatalf("snapshot = %+v, want unavailable and empty", snap)
	}
}

// The first run is the baseline: what a box already has is listed but not
// unsafe. A high signal first seen after it is unsafe while the latest run
// still sees it and it is inside the alert window; a login (a point in
// time, seen by one run only) stays unsafe for the window.
func TestStoreRunBaselineAndUnsafe(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	t1 := now.Add(-30 * time.Hour)
	ssh := sig(KindListenPort, "tcp4/any/22", SeverityHigh)
	lo := sig(KindListenPort, "tcp4/loopback/8080", SeverityInfo)
	key := sig(KindAuthorizedKey, "SHA256:base", SeverityHigh)

	fresh, err := StoreRun(ctx, db, t1, runReport(ssh, lo, key))
	if err != nil {
		t.Fatalf("StoreRun 1: %v", err)
	}
	if len(fresh) != 3 {
		t.Fatalf("first run returns every signal as new, got %v", sortedKeys(fresh))
	}
	snap, err := ReadSnapshot(ctx, db, t1.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Available || !snap.BaselineAt.Equal(t1) || !snap.LastRunAt.Equal(t1) || snap.RunSeq != 1 {
		t.Fatalf("after baseline: available=%v baseline=%v last=%v seq=%d", snap.Available, snap.BaselineAt, snap.LastRunAt, snap.RunSeq)
	}
	if len(snap.Latest) != 3 || len(snap.Unsafe) != 0 {
		t.Fatalf("baseline run: latest=%v unsafe=%v, want 3 latest and nothing unsafe", sortedKeys(snap.Latest), sortedKeys(snap.Unsafe))
	}
	if snap.Latest[0].Severity != SeverityHigh {
		t.Fatalf("Latest is not highest severity first: %+v", snap.Latest)
	}

	t2 := t1.Add(time.Hour)
	wide := sig(KindListenPort, "tcp4/any/9000", SeverityHigh)
	login := Signal{Kind: KindLogin, Key: "u|public|1", Severity: SeverityHigh, Meta: Meta{User: "u", SourceClass: ClassPublic}}
	fresh, err = StoreRun(ctx, db, t2, runReport(ssh, lo, key, wide, login))
	if err != nil {
		t.Fatalf("StoreRun 2: %v", err)
	}
	if got := sortedKeys(fresh); !equalKeys(got, []string{"tcp4/any/9000", "u|public|1"}) {
		t.Fatalf("second run new = %v, want the new port and the login", got)
	}
	if at, err := LastRunAt(ctx, db); err != nil || !at.Equal(t2) {
		t.Fatalf("LastRunAt = %v, %v; want %v", at, err, t2)
	}
	snap, err = ReadSnapshot(ctx, db, t2.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedKeys(snap.Unsafe); !equalKeys(got, []string{"tcp4/any/9000", "u|public|1"}) {
		t.Fatalf("unsafe after run 2 = %v", got)
	}

	// Run 3: the login is not seen again (logins are read since the last
	// run) and the port is closed: the login stays unsafe, the port not.
	t3 := t2.Add(time.Hour)
	if _, err := StoreRun(ctx, db, t3, runReport(ssh, lo, key)); err != nil {
		t.Fatalf("StoreRun 3: %v", err)
	}
	snap, err = ReadSnapshot(ctx, db, t3.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedKeys(snap.Unsafe); !equalKeys(got, []string{"u|public|1"}) {
		t.Fatalf("unsafe after run 3 = %v, want only the login", got)
	}
	if !snap.BaselineAt.Equal(t1) {
		t.Fatalf("baseline moved to %v", snap.BaselineAt)
	}

	// Past the alert window nothing is unsafe.
	snap, err = ReadSnapshot(ctx, db, t2.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Unsafe) != 0 {
		t.Fatalf("unsafe outside the alert window = %v", sortedKeys(snap.Unsafe))
	}
}

// A clean first run is still the baseline: a high signal that appears on a
// later run, while the table is still empty before it, is unsafe, and the
// baseline does not move to that run.
func TestStoreRunCleanBaselineThenExposure(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	t1 := now.Add(-2 * time.Hour)
	if _, err := StoreRun(ctx, db, t1, runReport()); err != nil {
		t.Fatalf("StoreRun 1 (clean): %v", err)
	}
	t2 := t1.Add(time.Hour)
	wide := sig(KindListenPort, "tcp4/any/9000", SeverityHigh)
	if _, err := StoreRun(ctx, db, t2, runReport(wide)); err != nil {
		t.Fatalf("StoreRun 2: %v", err)
	}
	snap, err := ReadSnapshot(ctx, db, t2.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !snap.BaselineAt.Equal(t1) {
		t.Fatalf("baseline = %v, want the clean first run %v", snap.BaselineAt, t1)
	}
	if got := sortedKeys(snap.Unsafe); !equalKeys(got, []string{"tcp4/any/9000"}) {
		t.Fatalf("unsafe after a clean baseline = %v, want the new port", got)
	}
}

// A probe that could not read its source (the port table, say) says
// nothing about what it lists: a public listener the previous run saw
// stays in Latest, and stays unsafe while inside the alert window, until a
// run that could read the source no longer sees it.
func TestStoreRunUnreadablePortTableKeepsListener(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	t0 := now.Add(-3 * time.Hour)
	if _, err := StoreRun(ctx, db, t0, runReport()); err != nil {
		t.Fatalf("baseline run: %v", err)
	}
	pub := sig(KindListenPort, "tcp4/any/4444", SeverityHigh)
	if _, err := StoreRun(ctx, db, now.Add(-2*time.Hour), runReport(pub)); err != nil {
		t.Fatalf("run with the listener: %v", err)
	}
	blind := Report{Probes: okProbes()}
	for i := range blind.Probes {
		if blind.Probes[i].Name == probeListenPorts {
			blind.Probes[i] = ProbeStatus{Name: probeListenPorts, Status: ProbeUnavailable, Reason: "port table not readable"}
		}
	}
	if _, err := StoreRun(ctx, db, now.Add(-time.Hour), blind); err != nil {
		t.Fatalf("run without the port table: %v", err)
	}
	// The window starts after the listener was first seen: only Latest
	// can carry it, and must.
	snap, err := ReadSnapshot(ctx, db, now.Add(-90*time.Minute))
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	if got := sortedKeys(snap.Latest); !equalKeys(got, []string{"tcp4/any/4444"}) {
		t.Fatalf("Latest after an unreadable port table = %v, want the listener kept", got)
	}
	snap, err = ReadSnapshot(ctx, db, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	if got := sortedKeys(snap.Unsafe); !equalKeys(got, []string{"tcp4/any/4444"}) {
		t.Fatalf("Unsafe after an unreadable port table = %v, want the listener kept", got)
	}
	// A run that reads the port table and no longer sees it clears it.
	if _, err := StoreRun(ctx, db, now, runReport()); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	snap, err = ReadSnapshot(ctx, db, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	if len(snap.Latest) != 0 || len(snap.Unsafe) != 0 {
		t.Fatalf("after a run that reads the port table: Latest %v, Unsafe %v; want both empty", sortedKeys(snap.Latest), sortedKeys(snap.Unsafe))
	}
}
