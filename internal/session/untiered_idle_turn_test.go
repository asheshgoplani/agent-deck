package session

import (
	"testing"
	"time"
)

func TestUntieredIdleTurn(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		substate     Substate
		transcript   bool
		wantRecord   bool
	}{
		{"idle", "idle", SubstateIdleAtEmptyPrompt, true, false},
		{"waiting", "waiting", SubstateIdleAtEmptyPrompt, true, false},
		{"error", "error", SubstateIdleAtEmptyPrompt, true, true},
		{"unknown pane", "waiting", SubstateNone, true, true},
		{"permission prompt", "waiting", SubstateInteractiveMenu, true, true},
		{"usage limit", "waiting", SubstateUsageLimit, true, true},
		{"no transcript", "waiting", SubstateIdleAtEmptyPrompt, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTurnTestFixture(t)
			saved := turnCachedSubstate
			turnCachedSubstate = func(*Instance) Substate { return tc.substate }
			t.Cleanup(func() { turnCachedSubstate = saved })
			if tc.transcript {
				// An old transcript with no assistant reply has outlived the flush window.
				f.appendSettled(t, `{"type":"system","subtype":"init"}`)
			}
			ev, ok := f.d.emitTurn("default", f.child, f.byID, "running", tc.status, time.Now(), true)
			if !ok {
				t.Fatal("settled observation must be consumed")
			}
			got := f.inboxRecords(t)
			if tc.wantRecord {
				if len(got) != 1 || !got[0].IsUrgent() || *f.sends != 1 {
					t.Fatalf("legacy attention lost: records=%+v wakes=%d", got, *f.sends)
				}
				return
			}
			if len(got) != 0 || *f.sends != 0 || ev.DeliveryResult != transitionDeliveryDropped {
				t.Fatalf("silent idle must not wake: records=%+v wakes=%d result=%s", got, *f.sends, ev.DeliveryResult)
			}
			// A real reply arriving later must still be delivered exactly once.
			f.appendTurn(t, fxHuman("u1", "check progress"), fxAssistantText("a1", "Should I continue?"))
			statuses := map[string]string{f.child.ID: tc.status, f.parent.ID: "waiting"}
			f.observeAllPaths(statuses)
			f.observeAllPaths(statuses)
			got = f.inboxRecords(t)
			if len(got) != 1 || got[0].TurnUUID != "a1" || got[0].Tier != TurnTierUrgent || *f.sends != 1 {
				t.Fatalf("late reply must wake once: records=%+v wakes=%d", got, *f.sends)
			}
		})
	}
}
