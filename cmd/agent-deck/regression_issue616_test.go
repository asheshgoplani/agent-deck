package main

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// composerArrivalTarget is a send target whose Claude composer is not on
// screen for the first `hiddenCaptures` pane captures and is visible (empty)
// afterwards. It records when the composer was first shown and when the
// message was typed.
type composerArrivalTarget struct {
	*mockSendRetryTarget
	hiddenCaptures int

	mu            sync.Mutex
	captures      int
	composerShown time.Time
	typedAt       time.Time
	capturesAtTyp int
}

func (c *composerArrivalTarget) CapturePaneFresh() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.captures++
	if c.captures <= c.hiddenCaptures {
		return "Claude Code is starting...", nil
	}
	if c.composerShown.IsZero() {
		c.composerShown = time.Now()
	}
	return "❯ ", nil
}

func (c *composerArrivalTarget) markTyped() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.typedAt.IsZero() {
		c.typedAt = time.Now()
		c.capturesAtTyp = c.captures
	}
}

func (c *composerArrivalTarget) SendKeysAndEnter(s string) error {
	c.markTyped()
	return c.mockSendRetryTarget.SendKeysAndEnter(s)
}

func (c *composerArrivalTarget) SendKeysAndEnterChecked(s string, capture func() (string, error), check tmux.PostPasteCheck) error {
	c.markTyped()
	return c.mockSendRetryTarget.SendKeysAndEnterChecked(s, capture, check)
}

// Regression for #616: `session send --no-wait` to a freshly launched Claude
// session typed the message before Claude's composer had rendered, so the
// keystrokes (or the Enter) were swallowed and the prompt was left
// typed-but-not-submitted. The --no-wait path must wait (capped) for the
// composer to appear and settle before it types anything.
func TestRegression_Issue616_NoWaitSendWaitsForComposerBeforeTyping(t *testing.T) {
	for _, hidden := range []int{1, 3, 8} {
		hidden := hidden
		t.Run(fmt.Sprintf("composer_after_%d_captures", hidden), func(t *testing.T) {
			target := &composerArrivalTarget{
				mockSendRetryTarget: &mockSendRetryTarget{statuses: []string{"waiting"}},
				hiddenCaptures:      hidden,
			}
			// The production --no-wait tuning, with only the poll intervals
			// shortened so the test is fast. The preflight cap and settle
			// delay are the real ones.
			tun := noWaitSendTuning()
			tun.preflightPoll = 5 * time.Millisecond
			tun.guardPoll = time.Millisecond
			tun.guardHold = 50 * time.Millisecond
			tun.guardClearWait = 10 * time.Millisecond
			tun.retry.checkDelay = 0

			_, _ = executeSend(target, "claude", "MSG_616", true, tun)

			target.mu.Lock()
			defer target.mu.Unlock()
			if target.typedAt.IsZero() {
				t.Fatal("message was never typed")
			}
			if target.composerShown.IsZero() || target.typedAt.Before(target.composerShown) {
				t.Fatalf("message typed before the Claude composer was on screen "+
					"(typed after %d captures, composer appears after %d)", target.capturesAtTyp, hidden)
			}
			if gap := target.typedAt.Sub(target.composerShown); gap < tun.settleDelay/2 {
				t.Fatalf("message typed %v after the composer appeared; want the post-composer "+
					"settle delay (%v) so a not-yet-mounted input handler cannot swallow it", gap, tun.settleDelay)
			}
		})
	}
}
