package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// #3579 review: the profile rule lives in the store open. An open that may
// not create refuses a missing named profile with a typed error and leaves
// nothing behind.
func TestIssue3579ExistingOnlyOpenCreatesNothing(t *testing.T) {
	withCleanProfileEnv(t)
	const name = "issue3579_missing"
	_, err := OpenStorage(name, ExistingProfileOnly)
	var unknown *UnknownProfileError
	if !errors.Is(err, ErrUnknownProfile) || !errors.As(err, &unknown) || unknown.Name != name {
		t.Fatalf("OpenStorage(ExistingProfileOnly) = %v, want *UnknownProfileError for %q", err, name)
	}
	dir, err := GetProfileDir(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("refused open created %s (stat: %v)", dir, err)
	}
}

// The existing-only open never recreates a store that disappears after the
// existence check: the database is opened without the create flag.
func TestIssue3579OpenExistingNeverCreatesTheDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone", "state.db")
	if db, err := statedb.OpenExisting(path); err == nil {
		_ = db.Close()
		t.Fatal("OpenExisting opened a database that does not exist")
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("OpenExisting created %s (stat: %v)", filepath.Dir(path), err)
	}
}

// Of several first-use opens of one profile, only the one that created the
// store announces it.
func TestIssue3579ConcurrentFirstUseAnnouncesOnce(t *testing.T) {
	withCleanProfileEnv(t)
	// A fresh name per run: -count=N must not find the previous run's store.
	name := fmt.Sprintf("issue3579_race_%d", time.Now().UnixNano())
	var notices atomic.Int32
	OnProfileCreated(func(got string) {
		if got == name {
			notices.Add(1)
		}
	})
	t.Cleanup(func() { OnProfileCreated(nil) })

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := OpenStorage(name, MayCreateProfile)
			if err != nil {
				errs <- err
				return
			}
			_ = st.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		// Goroutines of one process racing the first WAL switch of a new
		// database can see SQLITE_BUSY; that is not what this test is about.
		if !isSQLiteBusyError(err) {
			t.Errorf("OpenStorage(MayCreateProfile): %v", err)
		}
	}
	if got := notices.Load(); got != 1 {
		t.Fatalf("%d creation notices for one new profile, want 1", got)
	}
	if st, err := OpenStorage(name, ExistingProfileOnly); err != nil {
		t.Fatalf("existing-only open of the created profile: %v", err)
	} else {
		_ = st.Close()
	}
	if got := notices.Load(); got != 1 {
		t.Fatalf("reopening announced again: %d notices", got)
	}
}
