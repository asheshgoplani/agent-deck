package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A Claude child started with a custom or wrapped command gets no fresh-start
// token (#2954), so its idle or waiting edges at boot, before it ran any turn
// and before a transcript exists, took the legacy branch and woke the parent
// with an untiered (urgent) status-only record.
func TestUntieredBootEdge(t *testing.T) {
	const (
		drop   = "drop"    // consumed, nothing reaches the parent
		notYet = "not yet" // left for the next poll, nothing reaches the parent
		record = "record"  // the legacy urgent record, as before
	)
	for _, tc := range []struct {
		name, status string
		substate     Substate // cached for the edge
		pane         Substate // what a pane capture shows
		sessionStart bool     // the SessionStart hook fired
		turnRan      bool     // turn_seq moved: a turn started
		noHooks      bool     // Claude's hooks are not installed
		ownDir       bool     // the command sets its own CLAUDE_CONFIG_DIR
		age          time.Duration
		want         string
	}{
		{"before any hook", "idle", SubstateNone, SubstateNone, false, false, false, false, time.Second, notYet},
		{"prompt before any hook", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, false, false, false, false, time.Second, notYet},
		{"prompt after SessionStart", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, false, false, false, time.Second, drop},
		{"waiting, pane shows the prompt", "waiting", SubstateNone, SubstateIdleAtEmptyPrompt, true, false, false, false, 30 * time.Second, drop},
		{"waiting, pane unrecognised", "waiting", SubstateNone, SubstateNone, true, false, false, false, time.Second, notYet},
		{"error", "error", SubstateNone, SubstateNone, false, false, false, false, time.Second, record},
		{"menu", "waiting", SubstateInteractiveMenu, SubstateNone, true, false, false, false, time.Second, record},
		{"a turn ran", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, true, false, false, time.Second, record},
		{"hooks not installed", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, false, true, false, time.Second, record},
		{"command sets its own config dir", "idle", SubstateIdleAtEmptyPrompt, SubstateNone, true, false, false, true, time.Second, record},
		{"past the boot timeout", "idle", SubstateNone, SubstateNone, false, false, false, false, 10 * time.Minute, record},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTurnTestFixture(t)
			if !tc.noHooks {
				if _, err := InjectClaudeHooks(GetClaudeConfigDir()); err != nil {
					t.Fatalf("InjectClaudeHooks: %v", err)
				}
			}
			if tc.turnRan {
				path := hookStatusFilePath(f.child.ID)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(`{"status":"running","event":"UserPromptSubmit","turn_seq":1}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// A wrapped launch command gets no fresh-start token (#2954).
			f.child.Command = `/bin/sh -c 'exec claude "$@"' agentdeck`
			if tc.ownDir {
				// Hooks in a dir the deck does not resolve: turn_seq proves nothing.
				f.child.Command = `env CLAUDE_CONFIG_DIR=/tmp/other claude`
			}
			f.child.CreatedAt = time.Now().Add(-tc.age)
			savedSub, savedPane, savedHook := turnCachedSubstate, restartPaneSubstate, restartHookStatus
			turnCachedSubstate = func(*Instance) Substate { return tc.substate }
			restartPaneSubstate = func(*Instance) string { return string(tc.pane) }
			restartHookStatus = func(string) *HookStatus {
				if tc.sessionStart {
					return &HookStatus{Status: "waiting", Event: "SessionStart", UpdatedAt: time.Now()}
				}
				return nil
			}
			t.Cleanup(func() { turnCachedSubstate, restartPaneSubstate, restartHookStatus = savedSub, savedPane, savedHook })

			ev, ok := f.d.emitTurn("default", f.child, f.byID, "running", tc.status, time.Now(), true)
			got := f.inboxRecords(t)
			switch tc.want {
			case record:
				if !ok || len(got) != 1 || !got[0].IsUrgent() || *f.sends != 1 {
					t.Fatalf("legacy attention lost: ok=%v records=%+v wakes=%d", ok, got, *f.sends)
				}
				return
			case drop:
				if !ok || ev.DeliveryResult != transitionDeliveryDropped {
					t.Fatalf("the boot must be consumed as dropped: ok=%v result=%s", ok, ev.DeliveryResult)
				}
			case notYet:
				if ok {
					t.Fatalf("an unjudged boot must be left for the next poll: result=%s", ev.DeliveryResult)
				}
			}
			if len(got) != 0 || *f.sends != 0 {
				t.Fatalf("boot edge must not wake: records=%+v wakes=%d", got, *f.sends)
			}
			// The child's first real reply is still delivered, exactly once.
			turnCachedSubstate = func(*Instance) Substate { return SubstateIdleAtEmptyPrompt }
			f.appendTurn(t, fxHuman("u1", "review the change"), fxAssistantText("a1", "Should I post the findings?"))
			statuses := map[string]string{f.child.ID: tc.status, f.parent.ID: "waiting"}
			f.observeAllPaths(statuses)
			f.observeAllPaths(statuses)
			got = f.inboxRecords(t)
			if len(got) != 1 || got[0].TurnUUID != "a1" || got[0].Tier != TurnTierUrgent || *f.sends != 1 {
				t.Fatalf("first reply must wake once: records=%+v wakes=%d", got, *f.sends)
			}
		})
	}
}
