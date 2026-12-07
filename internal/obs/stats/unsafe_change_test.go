package stats_test

import (
	"bytes"
	"context"
	"database/sql"
	"regexp"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
)

// A stored unsafe signal carries change "new" in the stats record, so the
// snapshot stats collect writes has it and the fleet view's CHANGE column
// shows it instead of "-" (docs/reference/obs-fleet.md's snapshot example).
func TestUnsafeChangeReachesFleet(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	ctx := context.Background()
	tdb, _ := traceFixture(t, func(tdb *sql.DB) {
		for _, run := range []struct {
			at   time.Time
			sigs []security.Signal
		}{
			{statstest.Now.Add(-48 * time.Hour), []security.Signal{port("tcp4/any/22", security.SeverityHigh)}},
			{statstest.Now.Add(-time.Hour), []security.Signal{port("tcp4/any/22", security.SeverityHigh), port("tcp4/any/9000", security.SeverityHigh)}},
		} {
			if _, err := security.StoreRun(ctx, tdb, run.at, probeReport(run.sigs...)); err != nil {
				t.Fatal(err)
			}
		}
	})
	r := buildWith(t, db, tdb, nil)
	if r.Security == nil || len(r.Security.Unsafe) != 1 {
		t.Fatalf("unsafe = %+v", r.Security)
	}
	if got := r.Security.Unsafe[0].Change; got != security.ChangeNew {
		t.Fatalf("stats security.unsafe[0].change = %q, want %q", got, security.ChangeNew)
	}
	snap := fleet.FromReport(r, fleet.Options{Home: "/home/u"})
	if err := fleet.Validate(snap); err != nil {
		t.Fatalf("snapshot fails the allow-list: %v", err)
	}
	v := fleet.Merge(snap, nil, nil, statstest.Now, fleet.DefaultStaleAfter)
	var buf bytes.Buffer
	if err := fleet.Render(&buf, v, stats.FormatText); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`listen_port\s+new\s`).MatchString(buf.String()) {
		t.Fatalf("fleet UNSAFE block has no CHANGE value:\n%s", buf.String())
	}
}
