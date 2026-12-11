package session

import (
	"errors"
	"testing"
	"time"
)

// PR 2988 follow-up: if the initial unarchive persist fails (e.g. UPDATE
// succeeded in SQLite and metadata touch failed), UnarchiveAround must restore
// the archive timestamp in memory AND attempt a rollback persist so the stored
// row is not left unarchived.
func TestUnarchiveAroundAttemptsRollbackWhenFirstPersistFails(t *testing.T) {
	archivedAt := time.Date(2026, time.October, 1, 9, 30, 0, 0, time.UTC)
	inst := NewInstance("archived-persist-fail", t.TempDir())
	inst.ArchivedAt = archivedAt

	var calls []time.Time
	persist := func(i *Instance) error {
		calls = append(calls, i.ArchivedAtThreadSafe())
		if len(calls) == 1 {
			return errors.New("touch failed after update")
		}
		return nil
	}

	unarchived, err := UnarchiveAround(inst, "start", persist, func() error {
		t.Fatal("op must not run when initial unarchive persist fails")
		return nil
	})
	if unarchived || err == nil {
		t.Fatalf("UnarchiveAround = (%v, %v), want (false, error)", unarchived, err)
	}
	if !inst.ArchivedAtThreadSafe().Equal(archivedAt) {
		t.Fatalf("in-memory ArchivedAt = %v, want restored to %v", inst.ArchivedAtThreadSafe(), archivedAt)
	}
	if len(calls) != 2 || !calls[0].IsZero() || !calls[1].Equal(archivedAt) {
		t.Fatalf("persist calls = %v, want [zero, %v] (rollback persist after failed first persist)", calls, archivedAt)
	}
}

// PR 2988 follow-up: PersistArchived must return an error when no stored row
// matches the instance ID instead of silently succeeding.
func TestPersistArchivedRejectsMissingRow(t *testing.T) {
	storage := reviewTestHome(t, "persist_missing_row")
	inst := NewInstance("not-in-db", t.TempDir())
	inst.ArchivedAt = time.Date(2026, time.October, 1, 9, 30, 0, 0, time.UTC)

	if err := storage.PersistArchived(inst); err == nil {
		t.Fatal("PersistArchived returned nil for a session ID missing from SQLite, want error")
	}
}
