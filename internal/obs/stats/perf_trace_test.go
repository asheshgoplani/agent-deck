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

// largeTraceFixture is a trace.db for the large fixture: one PR link and
// one error kind per session, and 60 stored security signals.
func largeTraceFixture(tb testing.TB) *sql.DB {
	tb.Helper()
	db, _ := traceFixture(tb, func(db *sql.DB) {
		tx, err := db.Begin()
		if err != nil {
			tb.Fatal(err)
		}
		at := statstest.Now.Add(-time.Hour).Unix()
		for i := 0; i < largeSessions; i++ {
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
func TestBuild1000SessionsWithTraceDBWithinBudget(t *testing.T) {
	db := largeFixture(t)
	tdb := largeTraceFixture(t)
	run := func() (*stats.Report, error) {
		return stats.Build(context.Background(), stats.Options{
			DB: db, TraceDB: tdb, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
			Filter: stats.Filter{IncludeArchived: true}, Quota: acmeQuota,
		})
	}
	r, err := run()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Sessions) != largeSessions || !r.Sources.SessionLinks || r.Security == nil || len(r.Sessions[0].Links) != 1 {
		t.Fatalf("large report: %d sessions, links=%v security=%v", len(r.Sessions), r.Sources.SessionLinks, r.Security != nil)
	}
	best := time.Duration(1<<63 - 1)
	for i := 0; i < 3; i++ {
		start := time.Now()
		if _, err := run(); err != nil {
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
	t.Logf("build of %d sessions with trace.db: best %v (budget %v)", largeSessions, best, budget)
	if best > budget {
		t.Fatalf("building the record of %d sessions with trace.db took %v, budget %v", largeSessions, best, budget)
	}
}
