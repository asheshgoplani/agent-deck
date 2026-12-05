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
