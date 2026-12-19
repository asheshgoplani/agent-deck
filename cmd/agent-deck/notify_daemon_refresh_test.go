package main

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Exercise the same public pass as notify-daemon. With no TUI running, three
// populated profiles used to refresh both tmux listings three times per tick.
// Since #3657 the two listings are one batched tmux client per tick.
func TestNotifyDaemonSharesRefreshAcrossQuietProfiles(t *testing.T) {
	skipIfNoTmuxBinaryCLI(t)
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "AGENT_DECK_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, "")
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	for _, profile := range []string{"quiet1", "quiet2", "quiet3"} {
		store, err := session.NewStorageWithProfile(profile)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		inst := session.NewInstanceWithTool(profile, t.TempDir(), "shell")
		pane := inst.GetTmuxSession()
		if err := pane.Start("exec sleep 60"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pane.Kill() })
		inst.Status = session.StatusIdle
		inst.LastStartedAt = time.Now().Add(-10 * time.Minute)
		pane.Acknowledge()
		if err := store.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.GetDB().SetAcknowledged(inst.ID, true); err != nil {
			t.Fatal(err)
		}
	}

	time.Sleep(2 * time.Second) // Let the last pane clear the activity window.
	d := session.NewTransitionDaemon()
	t.Cleanup(d.Flush)
	d.SyncOnce(t.Context())
	before := tmux.SubprocessStarts()
	const ticks = 3
	for range ticks {
		d.SyncOnce(t.Context())
	}
	// Allow one extra listing for a slow pass crossing the cache refresh
	// window. A no-op daemon must not satisfy the budget either.
	starts := tmux.SubprocessStarts() - before
	t.Logf("%d tmux starts over %d quiet ticks", starts, ticks)
	if starts < ticks || starts > ticks+1 {
		t.Fatalf("quiet tmux starts over %d ticks = %d, want %d..%d", ticks, starts, ticks, ticks+1)
	}
}
