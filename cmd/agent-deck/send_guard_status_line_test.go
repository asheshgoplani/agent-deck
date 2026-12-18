package main

import (
	"strings"
	"sync/atomic"
	"testing"
)

// A status line that starts with the prompt marker sits under the real,
// empty composer: guarded and plain sends both type and submit.
func TestSendAcceptsStatusLineStartingWithMarker(t *testing.T) {
	rule := strings.Repeat("─", 62)
	pane := "⏺ ok\n\n" + rule + "\n❯ \n" + rule + "\n  ❯ ~/proj  main\n  ⏵⏵ bypass permissions on\n"
	for _, guarded := range []bool{true, false} {
		target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{pane}}
		tun := testGuardTuning(sendRetryOptions{maxRetries: 1, checkDelay: 0})
		tun.requireInputPrompt = guarded
		// --no-wait: this checks the gate before typing, not delivery.
		if _, err := executeSend(target, "claude", "ordinary message", true, tun); err != nil {
			t.Errorf("guarded=%v: send refused: %v", guarded, err)
		}
		if n := atomic.LoadInt32(&target.sendKeysCalls) + atomic.LoadInt32(&target.sendChunkedCalls); n == 0 {
			t.Errorf("guarded=%v: nothing typed", guarded)
		}
	}
}
