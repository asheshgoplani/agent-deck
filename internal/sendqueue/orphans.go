package sendqueue

import (
	"os"
	"strings"
	"time"
)

// OrphanGrace is how young a record must be for an OrphanScan to leave it
// alone. Its sender is starting a worker for it at that moment, and a lock
// probe in the same instant would make that worker give up.
const OrphanGrace = time.Second

// OrphanScan finds, look after look, the targets in one queue directory that
// have a send waiting and no worker: the sender could not start one
// (ErrWorkerConfined), or the worker was killed. It is for one caller that
// looks at a steady pace; it is not safe for concurrent use.
//
// Between looks it remembers two things. The ids of the records that have
// left queued and typing, so a look reads only the records that can still
// wait: such a record is never queued or typed again (delivery is at most
// once), and it stays in the directory for RetainFinished. And, per target,
// how long to wait since it last reported the target, so a worker that exits
// without moving its record is not started again at every look.
type OrphanScan struct {
	dir   string
	done  map[string]struct{}
	tried map[string]*orphanStart
}

// orphanStart is what an OrphanScan remembers about a target it reported.
type orphanStart struct {
	stamp string // the target's waiting records when it was last reported
	gap   int    // looks from that report to the next one
	skip  int    // looks still to let pass
}

// NewOrphanScan returns a scan of the queue directory dir.
func NewOrphanScan(dir string) *OrphanScan { return &OrphanScan{dir: dir} }

// Due lists the targets to start a worker for now: those with a record that
// is queued, or typing (handed to a child that never reported), and no worker
// holding the target lock. A record younger than OrphanGrace does not count.
//
// A target reported once is reported again only while it still has no worker,
// and then after 2, 4, 8, ... looks, at most maxGap, for as long as its
// waiting records stay as they were. Any change to them (a state, an attempt,
// a new send) starts that over, so the next look reports the target at once.
func (s *OrphanScan) Due(now time.Time, maxGap int) []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	done := make(map[string]struct{}, len(s.done))
	// Per target, its waiting records as "id state updated_at" lines, in id
	// order. One builder per target, so a target with many waiting sends
	// does not copy what it has so far again for each of them.
	lines := map[string]*strings.Builder{}
	var targets []string // by their oldest waiting record: entries are sorted by id
	for _, e := range entries {
		id, isRecord := strings.CutSuffix(e.Name(), ".json")
		if !isRecord || e.IsDir() {
			continue
		}
		if _, known := s.done[id]; known {
			done[id] = struct{}{}
			continue
		}
		r, err := Load(s.dir, id)
		if err != nil {
			continue
		}
		if r.State != StateQueued && r.State != StateTyping {
			done[id] = struct{}{}
			continue
		}
		if created, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err == nil {
			// A record from the future (a clock set back) is not young.
			if age := now.Sub(created); age >= 0 && age < OrphanGrace {
				continue
			}
		}
		b := lines[r.SessionID]
		if b == nil {
			b = &strings.Builder{}
			lines[r.SessionID] = b
			targets = append(targets, r.SessionID)
		}
		b.WriteString(r.SendID + " " + r.State + " " + r.UpdatedAt + "\n")
	}
	s.done = done // only ids still in the directory: pruned records are forgotten

	tried := make(map[string]*orphanStart, len(targets))
	var due []string
	for _, target := range targets {
		stamp := lines[target].String()
		t := s.tried[target]
		if t != nil && t.stamp != stamp {
			t = nil // the records moved on: start over
		}
		if t != nil {
			tried[target] = t
			if t.skip > 0 {
				t.skip--
				continue
			}
		}
		lock, ok, err := TryLock(s.dir, target)
		if err != nil || !ok {
			continue // a worker owns the target
		}
		_ = lock.Release()
		if t == nil {
			t = &orphanStart{stamp: stamp}
			tried[target] = t
		}
		t.gap = min(max(2*t.gap, 2), max(maxGap, 1))
		t.skip = t.gap - 1
		due = append(due, target)
	}
	s.tried = tried
	return due
}
