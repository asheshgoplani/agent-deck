package trace

import (
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A second opener of a v1 file must not migrate (or return) while the first
// is between a migration step and its version bump: steps and bump are one
// BEGIN IMMEDIATE transaction, so the second waits for it and then finds
// the file at the current version.
func TestSchemaConcurrentOpenersOnV1Serialize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.db")
	writeV1(t, path)

	type result struct {
		s   *Store
		err error
	}
	second := make(chan result, 1)
	// Only the first opener's hook acts (a sync.Once would make the second
	// opener's hook wait for the first one's).
	var started atomic.Bool
	var doneDuringStep bool
	migrateStepHook = func(v int) {
		if !started.CompareAndSwap(false, true) {
			return
		}
		func() {
			go func() {
				s, err := Open(path)
				second <- result{s, err}
			}()
			select {
			case r := <-second:
				doneDuringStep = true
				second <- r
			case <-time.After(500 * time.Millisecond):
			}
		}()
	}
	t.Cleanup(func() { migrateStepHook = nil })

	first, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer first.Close()
	r := <-second
	if r.err != nil {
		t.Fatalf("second Open: %v", r.err)
	}
	defer r.s.Close()
	if doneDuringStep {
		t.Fatal("second opener finished while the first was between a migration step and its version bump")
	}
	for _, s := range []*Store{first, r.s} {
		if got := versions(t, s.DB()); len(got) != 1 || got[0] != SchemaVersion {
			t.Fatalf("schema_version rows = %v, want [%d]", got, SchemaVersion)
		}
		for _, table := range v2Tables {
			if !hasTable(t, s.DB(), table) {
				t.Fatalf("table %s missing", table)
			}
		}
	}
}

// Many openers racing on one v1 file all succeed and leave one version row.
func TestSchemaManyConcurrentOpenersOnV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.db")
	writeV1(t, path)
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s, err := Open(path)
			if err != nil {
				errs <- err
				return
			}
			errs <- s.Close()
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Open: %v", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := versions(t, db); len(got) != 1 || got[0] != SchemaVersion {
		t.Fatalf("schema_version rows = %v, want [%d]", got, SchemaVersion)
	}
}

// A step that fails leaves nothing behind: what it created is rolled back
// with the version bump, and the file stays at version 1.
func TestSchemaFailedStepRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.db")
	writeV1(t, path)
	real := migrations[2]
	migrations[2] = func(db schemaDB) error {
		if err := real(db); err != nil {
			return err
		}
		return errors.New("injected failure after the step")
	}
	t.Cleanup(func() { migrations[2] = real })

	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("Open succeeded with a failing migration step")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := versions(t, db); len(got) != 1 || got[0] != 1 {
		t.Fatalf("schema_version rows = %v, want [1]", got)
	}
	for _, table := range v2Tables {
		if hasTable(t, db, table) {
			t.Fatalf("table %s left behind by a failed migration", table)
		}
	}
}
