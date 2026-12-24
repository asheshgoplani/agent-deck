package stats_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

const maxAllocsPer1000SessionsWithTrace = 1_000_000

// sizedTraceFixture is a trace.db for n sessions: one PR link and one error
// kind per session, and 60 stored security signals.
func sizedTraceFixture(tb testing.TB, n int) *sql.DB {
	tb.Helper()
	db, _ := traceFixture(tb, func(db *sql.DB) {
		tx, err := db.Begin()
		if err != nil {
			tb.Fatal(err)
		}
		at := statstest.Now.Add(-time.Hour).Unix()
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("sess-%05d", i)
			if _, err := tx.Exec(`INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen) VALUES (?, 'pr', 'o', 'r', ?, ?, ?)`,
				id, i+1, fmt.Sprintf("https://github.com/o/r/pull/%d", i+1), at); err != nil {
				tb.Fatal(err)
			}
			if _, err := tx.Exec(`INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES (?, 'api_error', 2, ?, ?)`, id, at, at); err != nil {
				tb.Fatal(err)
			}
		}
		for i := 0; i < 60; i++ {
			if _, err := tx.Exec(`INSERT INTO obs_security_signal (kind, key, severity, first_seen, last_seen, last_run) VALUES ('listen_port', ?, 'info', ?, ?, 1)`,
				fmt.Sprintf("tcp4/loopback/%d", 10000+i), at, at); err != nil {
				tb.Fatal(err)
			}
		}
		if _, err := tx.Exec(`INSERT INTO obs_security_state (name, value) VALUES ('run_seq', 1)`); err != nil {
			tb.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			tb.Fatal(err)
		}
	})
	return db
}

// The default path with a populated trace.db stays inside the same budget:
// links, errors and security signals are bulk reads, never per session.
// Like TestBuild1000SessionsWithinBudget, every build checks machine-
// independent allocations and 250->1000 scaling, while non-race builds enforce
// the 300 ms wall-clock budget.
func TestBuild1000SessionsWithTraceDBWithinBudget(t *testing.T) {
	db250 := sizedFixture(t, scaleSessions, largeEventsPer)
	tdb250 := sizedTraceFixture(t, scaleSessions)
	db1000 := largeFixture(t)
	tdb1000 := sizedTraceFixture(t, largeSessions)
	run := func(db, tdb *sql.DB) (*stats.Report, error) {
		return stats.Build(context.Background(), stats.Options{
			DB: db, TraceDB: tdb, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
			Filter: stats.Filter{IncludeArchived: true}, Quota: acmeQuota,
		})
	}

	var r250, r1000 *stats.Report
	allocs250 := testing.AllocsPerRun(1, func() {
		var err error
		r250, err = run(db250, tdb250)
		if err != nil {
			t.Fatal(err)
		}
	})
	if len(r250.Sessions) != scaleSessions || !r250.Sources.SessionLinks || r250.Security == nil || len(r250.Sessions[0].Links) != 1 {
		t.Fatalf("250-session trace report: %d sessions, links=%v security=%v", len(r250.Sessions), r250.Sources.SessionLinks, r250.Security != nil)
	}
	best := time.Duration(1<<63 - 1)
	allocs1000 := testing.AllocsPerRun(1, func() {
		start := time.Now()
		var err error
		r1000, err = run(db1000, tdb1000)
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < best {
			best = d
		}
	})
	if len(r1000.Sessions) != largeSessions || !r1000.Sources.SessionLinks || r1000.Security == nil || len(r1000.Sessions[0].Links) != 1 {
		t.Fatalf("large report: %d sessions, links=%v security=%v", len(r1000.Sessions), r1000.Sources.SessionLinks, r1000.Security != nil)
	}
	ratio := allocs1000 / allocs250
	t.Logf("allocs with trace.db: %d sessions=%.0f, %d sessions=%.0f (ratio %.2fx, limit %.1fx; ceiling %d)",
		scaleSessions, allocs250, largeSessions, allocs1000, ratio, maxScaleAllocsRatio, maxAllocsPer1000SessionsWithTrace)
	if allocs1000 > maxAllocsPer1000SessionsWithTrace {
		t.Fatalf("building %d sessions with trace.db allocated %.0f objects, limit %d",
			largeSessions, allocs1000, maxAllocsPer1000SessionsWithTrace)
	}
	if ratio > maxScaleAllocsRatio {
		t.Fatalf("allocs with trace.db grew %.2fx from %d to %d sessions (%.0f -> %.0f), limit %.1fx",
			ratio, scaleSessions, largeSessions, allocs250, allocs1000, maxScaleAllocsRatio)
	}

	if testutil.RaceEnabled {
		t.Logf("build of %d sessions with trace.db (-race): %v (wall-clock budget enforced without -race)", largeSessions, best)
		return
	}

	for i := 0; i < 3; i++ {
		start := time.Now()
		if _, err := run(db1000, tdb1000); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d < best {
			best = d
		}
	}
	budget := time.Duration(float64(buildBudget) * testutil.BudgetMultiplier(t))
	t.Logf("build of %d sessions with trace.db: best %v (budget %v)", largeSessions, best, budget)
	if best > budget {
		t.Fatalf("building the record of %d sessions with trace.db took %v, budget %v", largeSessions, best, budget)
	}
}
