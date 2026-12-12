package security

import (
	"context"
	"testing"
	"time"
)

// Every unsafe signal ReadSnapshot returns was first seen after the
// baseline, so it is new: it carries change "new", the value stats'
// security.unsafe[] and the fleet view's CHANGE column show. A signal of
// the latest run that is not unsafe carries no change.
func TestReadSnapshotUnsafeCarriesChange(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	t1 := now.Add(-3 * time.Hour)
	base := sig(KindListenPort, "tcp4/any/22", SeverityHigh)
	if _, err := StoreRun(ctx, db, t1, runReport(base)); err != nil {
		t.Fatalf("StoreRun 1: %v", err)
	}
	t2 := t1.Add(time.Hour)
	port := sig(KindListenPort, "tcp4/any/9000", SeverityHigh)
	login := Signal{Kind: KindLogin, Key: "u|public|1", Severity: SeverityHigh, Meta: Meta{User: "u", SourceClass: ClassPublic}}
	if _, err := StoreRun(ctx, db, t2, runReport(base, port, login)); err != nil {
		t.Fatalf("StoreRun 2: %v", err)
	}
	snap, err := ReadSnapshot(ctx, db, t2.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Unsafe) != 2 {
		t.Fatalf("unsafe = %v, want the new port and the login", sortedKeys(snap.Unsafe))
	}
	for _, s := range snap.Unsafe {
		if s.Change != ChangeNew {
			t.Fatalf("unsafe %s %s has change %q, want %q", s.Kind, s.Key, s.Change, ChangeNew)
		}
	}
	for _, s := range snap.Latest {
		if s.Key == base.Key && s.Change != "" {
			t.Fatalf("baseline signal in Latest has change %q, want none", s.Change)
		}
	}
}
