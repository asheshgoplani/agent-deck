package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func newDaemonPrompt(t *testing.T, storage *Storage) *Instance {
	t.Helper()
	skipIfNoTmuxBinary(t)
	inst := NewInstanceWithTool("quiet-prompt", t.TempDir(), "shell")
	// Keep the same shell in the foreground for both frames.
	script := `printf '────────────────────\n❯ \n────────────────────\n  ? for shortcuts\n'
read -r answer
printf '\033[2J\033[HDo you want to proceed?\n❯ 1. Yes\n  2. No\nEnter to select · Tab/Arrow keys to navigate · Esc to cancel\n'
read -r answer`
	if err := os.WriteFile(filepath.Join(inst.ProjectPath, "prompt.sh"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := inst.tmuxSession.Start("exec sh prompt.sh"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	waitForPaneFull(t, inst, "for shortcuts", 3*time.Second)
	inst.Tool, inst.Command = "claude", "claude"
	inst.Status = StatusWaiting
	inst.LastStartedAt = time.Now().Add(-10 * time.Minute)
	if err := storage.SaveWithGroups([]*Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestDaemonQuietSameSecondPermissionPrompt(t *testing.T) {
	const profile = "_test_quiet_menu"
	d, storage := bootstrapDaemonProfile(t, profile)
	// Start at a second boundary so both frames have the same window_activity.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	inst := newDaemonPrompt(t, storage)
	d.syncProfile(profile)
	if got := d.lastJournaled[profile][inst.ID]; got != "waiting|idle-at-empty-prompt" {
		t.Fatalf("initial journal = %q", got)
	}
	ts := inst.GetTmuxSession()
	first := ts.GetCachedWindowActivity()
	if err := ts.SendEnter(); err != nil {
		t.Fatal(err)
	}
	waitForPaneFull(t, inst, "Do you want to proceed?", 3*time.Second)
	// Delay the next poll until the activity itself is old enough for reuse.
	// Testing age only at reuse time would still lose the second frame.
	time.Sleep(time.Until(time.Unix(first+2, 0)))
	d.syncProfile(profile)
	if got := ts.GetCachedWindowActivity(); first <= 0 || got != first {
		t.Fatalf("fixture needs same-second activity, got %d then %d", first, got)
	}
	if got := d.lastJournaled[profile][inst.ID]; got != "waiting|interactive-menu" {
		t.Fatalf("next journal = %q, want waiting|interactive-menu", got)
	}
}

func TestDaemonQuietProbeGuards(t *testing.T) {
	const profile = "_test_quiet_guards"
	d, storage := bootstrapDaemonProfile(t, profile)
	inst := newDaemonPrompt(t, storage)
	ts := inst.GetTmuxSession()
	hook := HookStatus{Status: "waiting", Event: "Stop", UpdatedAt: time.Now().Add(-10 * time.Minute)}
	d.passStatus = map[string]*HookStatus{inst.ID: &hook}
	time.Sleep(2 * time.Second)
	d.syncProfile(profile)
	prev, ok := d.prevProbes[profile][inst.ID]
	info, live := tmux.GetCachedPaneInfo(ts.TmuxName())
	if !ok || !live || prev.inst.CachedSubstate() != tmux.SubstateIdleAtEmptyPrompt {
		t.Fatal("expected a quiet prompt baseline")
	}

	// Observe what the daemon gives the status probe, before a fresh capture
	// can overwrite a wrongly inherited substate.
	original := updateInstanceStatus.Load()
	t.Cleanup(func() { updateInstanceStatus.Store(original) })
	var inherited tmux.Substate
	updateInstanceStatus.Store(statusProbeFunc(func(sample *Instance) error {
		inherited = sample.CachedSubstate()
		return nil
	}))
	for _, name := range []string{"unchanged", "zero activity", "recent activity", "missing pane", "dead pane", "title", "command", "received at", "sequence", "generation", "pi run"} {
		t.Run(name, func(t *testing.T) {
			tmux.RefreshExistingSessions()
			p, pane, hs := prev, info, hook
			switch name {
			case "zero activity":
				tmux.SeedSessionCacheForTest(t)
				p.activity = 0
			case "recent activity":
				tmux.SeedSessionCacheForTest(t, ts.TmuxName())
				p.activity = ts.GetCachedWindowActivity()
			case "dead pane":
				pane.Dead = true
			case "title":
				pane.Title += " changed"
			case "command":
				pane.CurrentCommand += " changed"
			case "received at":
				hs.ReceivedAt = hs.UpdatedAt.Add(time.Nanosecond)
			case "sequence":
				hs.Sequence++
			case "generation":
				hs.CodexCompletedGeneration = "next"
			case "pi run":
				hs.PiRunID = "next"
			}
			panes := map[string]tmux.PaneInfo{ts.TmuxName(): pane}
			if name == "missing pane" {
				panes = nil
			}
			tmux.SeedPaneInfoCacheForTest(t, panes)
			d.passTmuxRefreshedAt = time.Now()
			d.passStatus[inst.ID] = &hs
			d.prevProbes[profile][inst.ID] = p
			d.syncProfile(profile)
			want := tmux.SubstateNone
			if name == "unchanged" {
				want = tmux.SubstateIdleAtEmptyPrompt
			}
			if inherited != want {
				t.Errorf("inherited %q, want %q", inherited, want)
			}
			switch name {
			case "zero activity", "recent activity", "missing pane", "dead pane":
				if _, cached := d.prevProbes[profile][inst.ID]; cached {
					t.Error("recorded an unsafe probe for the next tick")
				}
			}
		})
	}
}
