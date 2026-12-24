package stats_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// buildBudget is MASTER-PLAN section 9's budget for building the record of
// 1,000 sessions on one box. deckbox runs ~975.
const buildBudget = 300 * time.Millisecond

const (
	scaleSessions  = 250
	largeSessions  = 1000
	largeEventsPer = 20

	// Machine-independent work gates for Build(1000 sessions, 20 events/session,
	// 4 history rows/session). With trace.Scrub's fast-path guards, a 1,000-
	// session build allocates ~99k objects (~99/session), down from ~659k.
	maxAllocsPer1000Sessions = 150_000
	maxScaleAllocsRatio      = 5.0 // 4x sessions (250 -> 1000) must scale linearly
)

var (
	sharedFixtureMu    sync.Mutex
	sharedFixtureDir   string
	sharedFixturePaths = map[string]string{}
)

func cleanupSharedFixtures() {
	sharedFixtureMu.Lock()
	dir := sharedFixtureDir
	sharedFixtureDir = ""
	sharedFixturePaths = map[string]string{}
	sharedFixtureMu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func sizedFixture(tb testing.TB, sessions, eventsPer int) *sql.DB {
	tb.Helper()
	key := fmt.Sprintf("%d-%d", sessions, eventsPer)
	sharedFixtureMu.Lock()
	path, ok := sharedFixturePaths[key]
	if !ok {
		if sharedFixtureDir == "" {
			dir, err := os.MkdirTemp("", "agentdeck-stats-fixture-*")
			if err != nil {
				sharedFixtureMu.Unlock()
				tb.Fatal(err)
			}
			sharedFixtureDir = dir
		}
		path = filepath.Join(sharedFixtureDir, "state-"+key+".db")
		if err := statstest.WriteLargeFixture(path, statstest.Now, sessions, eventsPer); err != nil {
			sharedFixtureMu.Unlock()
			tb.Fatal(err)
		}
		sharedFixturePaths[key] = path
	}
	sharedFixtureMu.Unlock()

	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = ro.Close() })
	return ro.DB()
}

func largeFixture(tb testing.TB) *sql.DB {
	tb.Helper()
	return sizedFixture(tb, largeSessions, largeEventsPer)
}

func buildLarge(db *sql.DB) (*stats.Report, error) {
	return stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		Filter: stats.Filter{IncludeArchived: true},
		Quota:  acmeQuota,
	})
}

// TestBuild1000SessionsWithinBudget gates the default path for 1,000 sessions
// (20,000 usage events, 4,000 history rows).
//
// In every build (including -race on shared runners) it checks machine-
// independent work: total allocations per 1,000-session build and linear
// scaling from 250 to 1,000 sessions (4x input). The 300 ms wall-clock budget
// is enforced on non-race builds: pure-Go SQLite slows down ~35x under -race,
// making a fixed wall-clock ceiling under -race a measure of runner load rather
// than code speed.
func TestBuild1000SessionsWithinBudget(t *testing.T) {
	db250 := sizedFixture(t, scaleSessions, largeEventsPer)
	db1000 := largeFixture(t)

	var r250, r1000 *stats.Report
	allocs250 := testing.AllocsPerRun(1, func() {
		var err error
		r250, err = buildLarge(db250)
		if err != nil {
			t.Fatal(err)
		}
	})
	if len(r250.Sessions) != scaleSessions || !r250.Sources.StatusHistory {
		t.Fatalf("250-session fixture report: %d sessions, history=%v", len(r250.Sessions), r250.Sources.StatusHistory)
	}
	var best time.Duration = 1<<63 - 1
	allocs1000 := testing.AllocsPerRun(1, func() {
		start := time.Now()
		var err error
		r1000, err = buildLarge(db1000)
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < best {
			best = d
		}
	})
	if len(r1000.Sessions) != largeSessions || !r1000.Sources.StatusHistory {
		t.Fatalf("large fixture report: %d sessions, history=%v", len(r1000.Sessions), r1000.Sources.StatusHistory)
	}
	ratio := allocs1000 / allocs250
	t.Logf("allocs: %d sessions=%.0f, %d sessions=%.0f (ratio %.2fx, limit %.1fx; ceiling %d)",
		scaleSessions, allocs250, largeSessions, allocs1000, ratio, maxScaleAllocsRatio, maxAllocsPer1000Sessions)
	if allocs1000 > maxAllocsPer1000Sessions {
		t.Fatalf("building %d sessions allocated %.0f objects, limit %d",
			largeSessions, allocs1000, maxAllocsPer1000Sessions)
	}
	if ratio > maxScaleAllocsRatio {
		t.Fatalf("allocs grew %.2fx from %d to %d sessions (%.0f -> %.0f), limit %.1fx",
			ratio, scaleSessions, largeSessions, allocs250, allocs1000, maxScaleAllocsRatio)
	}

	if testutil.RaceEnabled {
		t.Logf("build of %d sessions (-race): %v (wall-clock budget enforced without -race)", largeSessions, best)
		return
	}

	for i := 0; i < 3; i++ {
		start := time.Now()
		if _, err := buildLarge(db1000); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < best {
			best = d
		}
	}
	budget := time.Duration(float64(buildBudget) * testutil.BudgetMultiplier(t))
	t.Logf("build of %d sessions: best %v (budget %v)", largeSessions, best, budget)
	if best > budget {
		t.Fatalf("building the record of %d sessions took %v, budget %v", largeSessions, best, budget)
	}
}

func BenchmarkBuild1000Sessions(b *testing.B) {
	db := largeFixture(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := buildLarge(db); err != nil {
			b.Fatal(err)
		}
	}
}

// largeHistoryRows models a box that keeps a large status history (deckbox
// retains weeks of it): 200,000 rows over the last 7 days.
const largeHistoryRows = 200_000

// TestBuildFilteredWithLargeHistory: a narrow filter over 1,000 sessions
// with a 200,000-row status_history reads history for the selected sessions
// only, so it stays within the same budget as the unfiltered fixture, and
// the unfiltered record stays within the CLI's 1 s budget.
func TestBuildFilteredWithLargeHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("large fixture")
	}
	path := filepath.Join(t.TempDir(), "state.db")
	if err := statstest.WriteLargeFixture(path, statstest.Now, largeSessions, 2); err != nil {
		t.Fatal(err)
	}
	if err := statstest.AddHistoryRows(path, statstest.Now, largeSessions, largeHistoryRows); err != nil {
		t.Fatal(err)
	}
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	run := func(f stats.Filter) (*stats.Report, time.Duration) {
		best := time.Duration(1<<63 - 1)
		var r *stats.Report
		for i := 0; i < 3; i++ {
			start := time.Now()
			got, err := stats.Build(context.Background(), stats.Options{
				DB: ro.DB(), Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC, Filter: f,
			})
			if err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d < best {
				best = d
			}
			r = got
		}
		return r, best
	}
	scale := testutil.BudgetMultiplier(t)
	if testutil.RaceEnabled {
		scale *= 8
	}
	r, filtered := run(stats.Filter{Groups: []string{"g3"}})
	if len(r.Sessions) == 0 || len(r.Sessions) > largeSessions/10 {
		t.Fatalf("filtered report has %d sessions", len(r.Sessions))
	}
	_, all := run(stats.Filter{})
	fBudget := time.Duration(float64(buildBudget) * scale)
	aBudget := time.Duration(float64(time.Second) * scale)
	t.Logf("%d history rows: filtered (%d sessions) best %v (budget %v); unfiltered best %v (budget %v)",
		largeHistoryRows, len(r.Sessions), filtered, fBudget, all, aBudget)
	if filtered > fBudget {
		t.Fatalf("filtered build with %d history rows took %v, budget %v", largeHistoryRows, filtered, fBudget)
	}
	if all > aBudget {
		t.Fatalf("unfiltered build with %d history rows took %v, budget %v", largeHistoryRows, all, aBudget)
	}
}
