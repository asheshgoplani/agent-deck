package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ASK-200: a Claude conductor whose turn had ended (Stop hook fired, hook
// status waiting) kept every automated send in its queued-messages list
// ("Press up to edit queued messages") for five hours. Each `session send
// --no-wait` typed the alert, its Enter put it in that queue, the attribution
// gate then refused every bare Enter at the queued hint, and the send exited
// 0 as "delivered". One Enter on the empty composer, pressed by a person,
// submitted the whole queue.

// fakeSubmittedContaining counts the user records the fake wrote whose
// content holds msg (a flushed queue is one record holding every prompt).
func fakeSubmittedContaining(t *testing.T, transcript, msg string) int {
	t.Helper()
	n := 0
	for _, line := range strings.Split(readGolden(t, transcript), "\n") {
		var rec struct {
			Type    string
			Message struct{ Content any }
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "user" {
			continue
		}
		if s, ok := rec.Message.Content.(string); ok && strings.Contains(s, msg) {
			n++
		}
	}
	return n
}

func hookKnown(busy bool) func() (bool, bool) {
	return func() (bool, bool) { return busy, true }
}

// An idle Claude that parks the send behind its queued hint gets no Enter from
// us: its box is empty, and the key would go to whatever opens next. The send
// is reported as not submitted.
func TestASK200StalledQueueGetsNoEnter(t *testing.T) {
	sess, transcript := claudeLikeFakeControl(t, "idle", map[string]any{"stall_queue": true})
	msg := fmt.Sprintf("ASK200_STALLED_%d deckbox ALERT dashboard refresher failed", time.Now().UnixNano())
	tun := sendTuning(true, false)
	tun.retry.targetBusyByHook = hookKnown(false)
	tun.retry.maxRetries, tun.retry.checkDelay = 25, 100*time.Millisecond

	res, err := executeSend(sess, "claude", msg, true, tun)
	if fakeQueued(t, transcript, msg) != 1 || fakeSubmittedContaining(t, transcript, msg) != 0 {
		t.Fatalf("queued=%d submitted=%d, want the message left in the queue", fakeQueued(t, transcript, msg), fakeSubmittedContaining(t, transcript, msg))
	}
	if err == nil || res.delivery != deliveryTypedNotSubmitted || !strings.Contains(err.Error(), "press Enter in the session") {
		t.Fatalf("delivery=%q err=%v, want %q and what to do", res.delivery, err, deliveryTypedNotSubmitted)
	}
}

// The same holds for a target the hook reports mid-turn
// (or a hook that is unknown), the ASK-95 rule: no bare Enter at the
// queued hint, Claude takes the queue up when its turn ends.
func TestASK200NoFlushWhileHookBusyOrUnknown(t *testing.T) {
	for name, probe := range map[string]func() (bool, bool){
		"busy":    hookKnown(true),
		"unknown": func() (bool, bool) { return false, false },
	} {
		t.Run(name, func(t *testing.T) {
			sess, transcript := claudeLikeFakeControl(t, "idle", map[string]any{"stall_queue": true})
			msg := fmt.Sprintf("ASK200_HELD_%s_%d", name, time.Now().UnixNano())
			tun := sendTuning(true, false)
			tun.retry.targetBusyByHook = probe
			_, _ = executeSend(sess, "claude", msg, true, tun)
			if got := fakeSubmittedContaining(t, transcript, msg); got != 0 {
				t.Fatalf("hook %s: Enter pressed at the queued hint, message submitted %d time(s)", name, got)
			}
		})
	}
}
