package stats_test

import (
	"context"
	"database/sql"
	"path/filepath"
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
	largeSessions  = 1000
	largeEventsPer = 20
)

func largeFixture(tb testing.TB) *sql.DB {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "state.db")
	if err := statstest.WriteLargeFixture(path, statstest.Now, largeSessions, largeEventsPer); err != nil {
		tb.Fatal(err)
	}
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = ro.Close() })
	return ro.DB()
}

func buildLarge(db *sql.DB) (*stats.Report, error) {
	return stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		Filter: stats.Filter{IncludeArchived: true},
		Quota:  acmeQuota,
	})
}

// TestBuild1000SessionsWithinBudget gates the default path: the record of
// 1,000 sessions with 20,000 usage events and 4,000 history rows builds in
// under 300 ms (times PERF_BUDGET_MULTIPLIER; the race detector slows
// pure-Go SQLite about 8x, so -race runs get that factor too). Best of
// three, after one warm-up build.
func TestBuild1000SessionsWithinBudget(t *testing.T) {
	db := largeFixture(t)
	r, err := buildLarge(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Sessions) != largeSessions || !r.Sources.StatusHistory {
		t.Fatalf("large fixture report: %d sessions, history=%v", len(r.Sessions), r.Sources.StatusHistory)
	}
	best := time.Duration(1<<63 - 1)
	for i := 0; i < 3; i++ {
		start := time.Now()
		if _, err := buildLarge(db); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < best {
			best = d
		}
	}
	budget := buildBudget
	if testutil.RaceEnabled {
		budget *= 8
	}
	budget = time.Duration(float64(budget) * testutil.BudgetMultiplier(t))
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
