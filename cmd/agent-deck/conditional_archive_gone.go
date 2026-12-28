package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Conditional archive of a worker that is definitely gone (#3135).
//
// The waiting path archives a worker whose last turn completed. A worker that
// crashed, exited or lost its pane is never `waiting`, so before this its
// parent could not archive it through the guarded path at all. The gone path
// keeps the same ownership and exact-version fence and adds: proof that the
// tmux session and every recorded process are gone, a quiet window, a pin
// refusal and a compare-and-set on the row. Archive only: no transcript, row or
// receipt is deleted, and `session unarchive` restores it.

// goneArchiveQuietWindow is how long after the row's last creation, attach or
// send a gone worker stays protected. A send to a dead session may be
// restarting it, and an attach means a person is looking at it right now.
const goneArchiveQuietWindow = time.Minute

// Conditional archive outcomes reported in --json output.
const (
	archiveOutcomeCompleted = "completed" // waiting worker, latest turn completed
	archiveOutcomeGone      = "gone"      // gone worker, latest turn completed
	// archiveOutcomeGoneUnfinished is a gone worker whose latest turn has no
	// completed terminal response (it died mid-turn). The parent fenced the
	// exact transcript version it read, so it saw that state.
	archiveOutcomeGoneUnfinished = "gone_unfinished"
)

// The gone probes, as variables so tests need no tmux server or process
// table. Production never replaces them.
var (
	// ProbeExists is the exact, uncached has-session whose false is proven
	// absence and whose error is indeterminate (#2265); Exists would answer
	// "alive" on a timeout, which is right there and useless here.
	goneArchiveProbeSession = func(s *tmux.Session) (bool, error) {
		exists, err := s.ProbeExists()
		if err == nil && !exists && s.AbsenceIsForeignServer() {
			// A socket-less probe followed this process's $TMUX to another
			// server; the default server has the session.
			return false, fmt.Errorf("absence was seen from a foreign tmux server")
		}
		if err == nil && !exists && tmux.SocketOwnerUnknown(s.SocketName) {
			return false, tmux.ErrServerNotAnswering
		}
		return exists, err
	}
	goneArchiveOwnership = func(inst *session.Instance) session.OwnershipStatus { return inst.OwnershipStatus() }
	// The spawn exclusion: Start, StartWithMessage and restart spawn under
	// this lock and bump the generation before releasing it.
	goneArchiveSpawnLock    = session.AcquireInstanceSpawnLock
	goneArchiveSpawnedSince = session.SpawnedSince
)

// definitelyGoneReason returns "" when inst is definitely gone, otherwise why
// it does not count as gone. Anything short of proof counts as not gone: an
// indeterminate tmux probe, an unreadable receipt or pane, a recorded process
// that is alive or unverifiable, a worker still inside its start grace.
func definitelyGoneReason(inst *session.Instance, now time.Time) string {
	// A queued worker has no tmux session on purpose: it waits for a group
	// slot, it is not dead.
	if inst.Status == session.StatusQueued {
		return "worker is queued for a group slot"
	}
	if inst.Status == session.StatusStarting && now.Sub(cleanupLastTouched(inst)) <= cleanupStartupGrace {
		return "worker is still starting"
	}
	ts := inst.GetTmuxSession()
	if ts == nil || ts.Name == "" {
		return "worker has no recorded tmux session"
	}
	exists, err := goneArchiveProbeSession(ts)
	if err != nil {
		return "tmux probe was indeterminate: " + err.Error()
	}
	if exists {
		return "tmux session still exists"
	}
	ownership := goneArchiveOwnership(inst)
	switch {
	case ownership.LoadErr != nil, ownership.PaneCheckErr != nil:
		return "ownership could not be verified: " + ownership.Reason()
	case ownership.Receipt != nil &&
		(ownership.Report.Verdict != procowner.VerdictClear || len(ownership.Survivors) > 0):
		return "recorded processes are alive or unverifiable: " + ownership.Reason()
	}
	return ""
}

// validateGoneArchive is the fence for a worker that is not waiting. guard is
// the stored row, read after the archive lock was taken; the caller archives
// with ArchiveIfUnchanged(guard) so the row must still match at the write.
// It returns the outcome to report.
func validateGoneArchive(inst *session.Instance, peers []*session.Instance, guard statedb.ArchiveGuard, parent, version string, now time.Time) (string, error) {
	if err := conditionalArchiveOwnerAndTool(inst, parent, version); err != nil {
		return "", err
	}
	tmuxName := ""
	if ts := inst.GetTmuxSession(); ts != nil {
		tmuxName = ts.Name
	}
	if guard.ArchivedAt != 0 || guard.ParentSessionID != inst.ParentSessionID || guard.Tool != inst.Tool ||
		guard.Pin != string(inst.Pin) || guard.TmuxSession != tmuxName ||
		guard.TmuxSocketName != inst.TmuxSocketName {
		return "", fmt.Errorf("conditional archive refused: session row changed since it was read")
	}
	if inst.Pin != session.PinNone {
		return "", fmt.Errorf("conditional archive refused: worker is pinned")
	}
	last := max(guard.CreatedAt, guard.LastAccessed, guard.LastSentAt)
	if quiet := now.Sub(time.Unix(last, 0)); quiet < goneArchiveQuietWindow {
		return "", fmt.Errorf("conditional archive refused: worker was created, attached or sent to %s ago; retry after %s",
			quiet.Round(time.Second), goneArchiveQuietWindow)
	}
	if reason := definitelyGoneReason(inst, now); reason != "" {
		return "", fmt.Errorf("conditional archive requires a waiting or definitely gone worker: %s", reason)
	}
	currentVersion, err := conditionalArchiveExactVersion(inst, peers, version)
	if err != nil {
		return "", err
	}
	// Only a turn read and positively seen incomplete is "unfinished". A
	// transcript that cannot be inspected, or a Codex submission marker that
	// cannot be reconciled, refuses like the waiting path does.
	if err := conditionalArchiveTurnComplete(inst, peers, currentVersion); err != nil {
		var incomplete *turnIncompleteError
		if errors.As(err, &incomplete) {
			return archiveOutcomeGoneUnfinished, nil
		}
		return "", err
	}
	return archiveOutcomeGone, nil
}

// archiveGoneWorker persists the archive of a worker validateGoneArchive
// accepted. Nothing is killed: there is nothing left to kill.
//
// The row compare-and-set cannot see a start or restart, which writes the row
// only after it has spawned. So the archive is written under the per-instance
// spawn lock: a spawn that completed since spawnGeneration was taken (before
// the worker was judged) refuses, and the gone proof is taken again under the
// lock, where no new spawn can begin until the write is done.
func archiveGoneWorker(storage *session.Storage, inst *session.Instance, guard statedb.ArchiveGuard, spawnGeneration uint64, now time.Time) error {
	db := storage.GetDB()
	if db == nil {
		return fmt.Errorf("state database unavailable")
	}
	release, err := goneArchiveSpawnLock(inst.ID)
	if err != nil {
		return fmt.Errorf("conditional archive refused: cannot exclude a concurrent start: %w", err)
	}
	defer release()
	if goneArchiveSpawnedSince(inst.ID, spawnGeneration) {
		return fmt.Errorf("conditional archive refused: worker was started or restarted during the archive")
	}
	if reason := definitelyGoneReason(inst, now); reason != "" {
		return fmt.Errorf("conditional archive refused: %s", reason)
	}
	at := time.Now().UTC()
	// A start or restart already waiting on the spawn lock with a copy loaded before this write re-reads archived_at once it holds the lock and refuses (refuseIfArchivedUnderSpawnLock), so it does not spawn the archived worker.
	archived, err := db.ArchiveIfUnchanged(guard, at, string(session.StatusStopped))
	if !archived {
		if err != nil {
			return fmt.Errorf("failed to persist archive: %w", err)
		}
		return fmt.Errorf("conditional archive refused: session row changed during the archive")
	}
	if err != nil {
		// The archive is committed; only the change signal for running TUIs
		// failed. Reporting failure here would make a retry read "already
		// archived" for an archive that succeeded.
		fmt.Fprintf(os.Stderr, "Warning: archived, but could not signal the change: %v\n", err)
	}
	inst.MarkStopped()
	inst.SetArchivedAtThreadSafe(at)
	return nil
}

// reloadArchiveTarget loads the instances again and returns the one with id,
// with its peers.
func reloadArchiveTarget(storage *session.Storage, id string) (*session.Instance, []*session.Instance, error) {
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return nil, nil, fmt.Errorf("conditional archive refused: cannot reload the session: %w", err)
	}
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			if inst.IsArchived() {
				return nil, nil, fmt.Errorf("conditional archive refused: session was archived meanwhile")
			}
			return inst, instances, nil
		}
	}
	return nil, nil, fmt.Errorf("conditional archive refused: session row not found")
}
