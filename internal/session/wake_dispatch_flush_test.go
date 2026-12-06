package session

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A typed wake (a Claude parent, not on the pi socket) is started from a
// goroutine in this process: Flush, which `notify-daemon --once` calls right
// before it exits, must wait for that leg, whether it was dispatched by a
// notifier's wiring or through the package-level sendWakeNudge. Without the
// wait the pass exits before the wake is typed, and a test that swapped
// wakeNudgeExec restored it under the still-running leg (a DATA RACE seen in
// CI between pi_turn_fingerprint_test.go and inbox_nudge_wiring.go).
func TestWakeDispatch_FlushWaitsForATypedWakeLeg(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dispatch func(w *wakeNudgeWiring, parent *Instance) error
	}{
		{"wiring dispatch", func(w *wakeNudgeWiring, parent *Instance) error {
			return w.dispatch(parent, "default", "wake up")
		}},
		{"package-level sendWakeNudge", func(_ *wakeNudgeWiring, parent *Instance) error {
			return sendWakeNudge(parent, "default", "wake up")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var typed atomic.Int32
			orig := wakeNudgeExec
			t.Cleanup(func() { wakeNudgeExec = orig })
			wakeNudgeExec = func(context.Context, string, ...string) error {
				time.Sleep(200 * time.Millisecond)
				typed.Add(1)
				return nil
			}
			parent := NewInstanceWithTool("conductor-flush", t.TempDir(), "claude")
			parent.ID = "parent-flush-typed"
			if ridesPiSocket(parent) {
				t.Fatal("fixture: a claude parent must take the typed leg")
			}
			w := defaultWakeNudgeWiring()
			if err := tc.dispatch(w, parent); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			(&TransitionNotifier{wake: w}).Flush()
			if got := typed.Load(); got != 1 {
				t.Fatalf("Flush returned with %d typed wakes sent, want 1 (the typed leg was not waited for)", got)
			}
		})
	}
}
