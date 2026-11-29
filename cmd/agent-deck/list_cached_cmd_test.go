package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// Issue #3220: `list --cached --json` is the documented read path for
// watchers of many sessions: stored status plus the last recorded substate,
// with no tmux process and no pane capture.

type cachedFeedFixture struct {
	sb    *harness.Sandbox
	calls string
}

// newCachedFeedFixture seeds rows into a sandbox profile and installs a tmux
// shim that only logs its calls, so a test can prove none were made.
func newCachedFeedFixture(t *testing.T, rows []*statedb.InstanceRow, subs []statedb.SubstateObservation) *cachedFeedFixture {
	t.Helper()
	sb := harness.NewSandbox(t)
	profileDir := filepath.Join(sb.Home, ".agent-deck", "profiles", "default")
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := statedb.Open(filepath.Join(profileDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveInstances(rows); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteSubstates(subs); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	shim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/tmux-calls\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(sb.ShimDir, "tmux"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	return &cachedFeedFixture{sb: sb, calls: filepath.Join(sb.Home, "tmux-calls")}
}

func (f *cachedFeedFixture) run(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.sb.BinPath, args...)
	cmd.Env = perfEnv(f.sb)
	return cmd.Output()
}

func (f *cachedFeedFixture) feed(t *testing.T, args ...string) statusFeed {
	t.Helper()
	out, err := f.run(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	var feed statusFeed
	if err := json.Unmarshal(out, &feed); err != nil {
		t.Fatalf("status feed JSON: %v\n%s", err, out)
	}
	return feed
}

func (f *cachedFeedFixture) assertNoTmux(t *testing.T) {
	t.Helper()
	if data, err := os.ReadFile(f.calls); err == nil {
		t.Fatalf("list --cached started tmux:\n%s", data)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func feedRow(id string, order int, status string, archived bool, toolData string) *statedb.InstanceRow {
	row := &statedb.InstanceRow{
		ID: id, Title: "title " + id, ProjectPath: "/tmp/" + id, GroupPath: "work", Order: order,
		Tool: "claude", Command: "claude", Status: status, TmuxSession: "agentdeck_" + id,
		CreatedAt: time.Date(2026, 1, 1, 0, 0, order, 0, time.UTC), ToolData: json.RawMessage(toolData),
	}
	if archived {
		row.ArchivedAt = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	}
	return row
}

func TestListCachedJSON_StatusFeedContract(t *testing.T) {
	observed := time.Now().Add(-5 * time.Second).Truncate(time.Millisecond)
	f := newCachedFeedFixture(t, []*statedb.InstanceRow{
		feedRow("live", 1, "waiting", false, `{}`),
		feedRow("plain", 2, "idle", false, `{}`),
		feedRow("old", 3, "stopped", true, `{}`),
		feedRow("source", 4, "stopped", true, `{"cross_harness_superseded_by":"live"}`),
	}, []statedb.SubstateObservation{
		{ID: "live", Substate: "interactive-menu", Detail: "pick one", At: observed},
	})

	feed := f.feed(t, "list", "--cached", "--json")
	f.assertNoTmux(t)
	if feed.Format != statusFeedFormat || feed.Version != 1 || feed.Profile != "default" || feed.GeneratedAt.IsZero() {
		t.Fatalf("envelope = %+v", feed)
	}
	if len(feed.Sessions) != 3 {
		t.Fatalf("rows = %+v, want live, plain, old (superseded source hidden)", feed.Sessions)
	}
	live, plain, old := feed.Sessions[0], feed.Sessions[1], feed.Sessions[2]
	if live.ID != "live" || live.Title != "title live" || live.Status != "waiting" || live.Archived || live.Group != "work" || live.Tool != "claude" {
		t.Fatalf("live row = %+v", live)
	}
	if live.StatusChangedAt == nil {
		t.Fatal("live row has no status_changed_at")
	}
	if live.Substate != "interactive-menu" || live.SubstateDetail != "pick one" {
		t.Fatalf("live substate = %q/%q", live.Substate, live.SubstateDetail)
	}
	if live.SubstateObservedAt == nil || !live.SubstateObservedAt.Equal(observed) || live.SubstateChangedAt == nil {
		t.Fatalf("live substate times = %v / %v, want observed %v", live.SubstateObservedAt, live.SubstateChangedAt, observed)
	}
	if live.SubstateAgeMS == nil || *live.SubstateAgeMS < 4000 || *live.SubstateAgeMS > 60000 {
		t.Fatalf("live substate_age_ms = %v, want about 5000", live.SubstateAgeMS)
	}
	if plain.ID != "plain" || plain.Substate != "" || plain.SubstateObservedAt != nil || plain.SubstateAgeMS != nil {
		t.Fatalf("never-observed row = %+v, want empty substate and no substate times", plain)
	}
	if old.ID != "old" || !old.Archived || old.ArchivedAt == nil || old.Status != "stopped" {
		t.Fatalf("archived row = %+v", old)
	}

	if got := f.feed(t, "list", "--cached", "--json", "--no-archived").Sessions; len(got) != 2 || got[0].ID != "live" || got[1].ID != "plain" {
		t.Fatalf("--no-archived rows = %+v", got)
	}
	if got := f.feed(t, "list", "--cached", "--json", "--include-superseded").Sessions; len(got) != 4 || got[3].ID != "source" {
		t.Fatalf("--include-superseded rows = %+v", got)
	}
	f.assertNoTmux(t)
}

func TestListCachedJSON_RejectsMisuse(t *testing.T) {
	f := newCachedFeedFixture(t, []*statedb.InstanceRow{feedRow("live", 1, "waiting", false, `{}`)}, nil)
	for _, args := range [][]string{
		{"list", "--cached"},
		{"list", "--cached", "--json", "--all"},
		{"list", "--cached", "--json", "--sync"},
		{"list", "--cached", "--json", "--stats"},
	} {
		if out, err := f.run(t, args...); err == nil {
			t.Errorf("%v succeeded, want an error:\n%s", args, out)
		}
	}
	f.assertNoTmux(t)
}

func TestListCachedJSON_EmptyProfileIsEmptyFeed(t *testing.T) {
	sb := harness.NewSandbox(t)
	f := &cachedFeedFixture{sb: sb, calls: filepath.Join(sb.Home, "tmux-calls")}
	feed := f.feed(t, "list", "--cached", "--json")
	if feed.Format != statusFeedFormat || feed.Sessions == nil || len(feed.Sessions) != 0 {
		t.Fatalf("empty profile feed = %+v", feed)
	}
}

// TestPerf_ListCached500 is the reporter's scale: 500 sessions, 60 live with
// a recorded substate. The feed reads state.db once, so it stays well inside
// a cold-start budget and starts no tmux process at all, which is what keeps
// it flat under CPU load.
func TestPerf_ListCached500(t *testing.T) {
	testutil.SkipIfShort(t)
	const total, live = 500, 60
	rows := make([]*statedb.InstanceRow, total)
	var subs []statedb.SubstateObservation
	now := time.Now()
	for n := range rows {
		id := fmt.Sprintf("feed-%03d", n)
		rows[n] = feedRow(id, n, "stopped", n >= live, `{}`)
		if n < live {
			rows[n].Status = "waiting"
			subs = append(subs, statedb.SubstateObservation{ID: id, Substate: "idle-at-empty-prompt", At: now})
		}
	}
	f := newCachedFeedFixture(t, rows, subs)
	budget := testutil.ColdBudget(t, 150*time.Millisecond)
	got := testutil.TrimmedMean(func() {
		if feed := f.feed(t, "list", "--cached", "--json"); len(feed.Sessions) != total {
			t.Fatalf("rows = %d, want %d", len(feed.Sessions), total)
		}
	})
	f.assertNoTmux(t)
	t.Logf("list --cached --json %d sessions (%d live): trimmed mean=%v budget=%v", total, live, got, budget)
	if got > budget {
		t.Fatalf("list --cached --json %d sessions = %v, budget %v", total, got, budget)
	}
}
