package stats_test

import (
	"context"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
)

func buildLive(t *testing.T, f stats.Filter, live map[string]stats.LiveStatus) *stats.Report {
	t.Helper()
	db, _ := fixtureDB(t, statstest.FixtureOptions{WithHistory: true})
	r, err := stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		Filter: f, Quota: acmeQuota, LiveStatus: live,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return r
}

// The status `agent-deck status` resolves now wins over the stored one
// when they differ: the session shows it, the status view counts it and
// the status filter selects on it. When the stored status is stale, when
// it changed and the time spent in it since its last stored change are
// unknown, so status_since is dropped and that open stretch is not
// counted. A session whose live status matches keeps what was stored.
func TestBuildPrefersLiveStatus(t *testing.T) {
	live := map[string]stats.LiveStatus{
		"s-alpha": {Status: "idle"},                         // stored: waiting since 11:55
		"s-beta":  {Status: "running", Substate: "working"}, // stored: running
	}
	r := buildLive(t, stats.Filter{}, live)

	alpha := session(t, r, "s-alpha")
	if alpha.Status != "idle" {
		t.Fatalf("s-alpha status = %q, want the live status idle", alpha.Status)
	}
	if alpha.Substate != "" {
		t.Fatalf("s-alpha keeps the stored substate %q of a status it left", alpha.Substate)
	}
	if alpha.StatusSince != nil {
		t.Fatalf("s-alpha status_since = %v, the stored change time of a stale status", alpha.StatusSince)
	}
	if alpha.History == nil {
		t.Fatal("s-alpha has no history")
	}
	for _, d := range alpha.History.TimeToday {
		if d.Status == "waiting" {
			t.Fatalf("s-alpha counts %ds waiting after the last stored change while it is idle: %+v", d.Seconds, alpha.History.TimeToday)
		}
	}

	beta := session(t, r, "s-beta")
	if beta.Status != "running" || beta.StatusSince == nil || beta.Substate != "working" {
		t.Fatalf("s-beta = %q since %v substate %q, want running with its stored change time and the live substate", beta.Status, beta.StatusSince, beta.Substate)
	}

	counts := map[string]int{}
	for _, c := range r.Status.Counts {
		counts[c.Status] = c.Sessions
	}
	if counts["waiting"] != 0 || counts["idle"] != 2 {
		t.Fatalf("status counts = %v, want waiting 0 and idle 2 (s-alpha and s-gamma)", counts)
	}

	if got := ids(buildLive(t, stats.Filter{Statuses: []string{"waiting"}}, live)); len(got) != 0 {
		t.Fatalf("--status waiting = %v, want none", got)
	}
	got := ids(buildLive(t, stats.Filter{Statuses: []string{"idle"}}, live))
	if len(got) != 2 || !contains(got, "s-alpha") {
		t.Fatalf("--status idle = %v, want s-alpha and s-gamma", got)
	}

	// Without live statuses the stored ones stand.
	if st := session(t, buildLive(t, stats.Filter{}, nil), "s-alpha"); st.Status != "waiting" || st.StatusSince == nil {
		t.Fatalf("stored s-alpha = %q since %v", st.Status, st.StatusSince)
	}
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
