package session

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// refuseIfArchivedUnderSpawnLock is the start-side half of the gone-worker
// archive's spawn exclusion (#3135). The archive judges and writes under the
// per-instance spawn lock, so a Start, StartWithMessage or restart that
// loaded this copy before the archive and waited on the lock would otherwise
// spawn a worker whose row is now archived. Called with the spawn lock held,
// before anything is spawned or stamped: when this copy is not archived but
// its stored row is, the start refuses.
//
// An archived copy is left alone (an explicit start of an archived session
// unarchives it durably first, see UnarchiveAround). With no state database,
// no row, or a failed read, the start proceeds as before: this check only
// closes a race and must not block a start on its own.
func (i *Instance) refuseIfArchivedUnderSpawnLock() error {
	if i.IsArchived() {
		return nil
	}
	var archived bool
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		var readErr error
		archived, _, readErr = db.RowArchived(i.ID)
		return readErr
	})
	if err != nil {
		if !errors.Is(err, errNoStateDB) {
			sessionLog.Warn("start_archive_recheck_failed",
				slog.String("instance", spawnGuardLogValue(i.ID)),
				slog.String("error", err.Error()))
		}
		return nil
	}
	if archived {
		return fmt.Errorf("session %q was archived while this start waited; unarchive it or start it again", i.Title)
	}
	return nil
}
