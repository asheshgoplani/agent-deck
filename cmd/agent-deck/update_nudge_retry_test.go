package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// A controller's nudge whose check is refused (the shared anonymous GitHub
// budget spent, v1.16.43 on deckbox) must schedule a retry after the
// reset and install, not exit and leave the host on the old version until
// its next scheduled check. Other triggers check once.
func TestRunUnattendedUpdate_NudgeRetriesFailedCheck(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	now := start
	var slept []time.Duration
	opts := update.RetryOptions{
		Now:   func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error { slept = append(slept, d); now = now.Add(d); return nil },
	}
	reset := start.Add(10 * time.Minute)

	for _, tc := range []struct {
		trigger     string
		wantCode    int
		wantChecks  int
		wantInstall bool
	}{
		{"nudge", exitUpdateOK, 2, true},
		{"timer", exitUpdateFailed, 1, false},
	} {
		t.Run(tc.trigger, func(t *testing.T) {
			slept, now = nil, start
			h := newUnattendedHarness(t, availableInfo())
			h.deps.trigger = tc.trigger
			checks := 0
			h.deps.check = checkForTrigger(tc.trigger, func() (*update.UpdateInfo, error) {
				checks++
				h.calls = append(h.calls, "check")
				if now.Before(reset) {
					return nil, &update.RateLimitError{Status: 403, ResetAt: reset}
				}
				return availableInfo(), nil
			}, opts)
			code := runUnattendedUpdate(h.deps)
			assert.Equal(t, tc.wantCode, code)
			assert.Equal(t, tc.wantChecks, checks)
			if tc.wantInstall {
				assert.Contains(t, h.calls, "install 1.17.0")
				require.Len(t, slept, 1)
				assert.GreaterOrEqual(t, slept[0], 10*time.Minute, "the retry waits for the reset")
			} else {
				assert.NotContains(t, h.calls, "install 1.17.0")
				assert.Empty(t, slept)
			}
		})
	}
}
