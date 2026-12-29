package session

import (
	"testing"
	"time"
)

// Round-4 reviews (Claude 7, Fable 5): [send] echo_wait_ms had no upper
// bound; a typo held a send to a never-echoing shell for half an hour.
func TestRound4_SendEchoWaitIsCapped(t *testing.T) {
	for ms, want := range map[int]time.Duration{
		0:       0,
		-5:      0,
		50:      50 * time.Millisecond,
		3000:    3 * time.Second,
		30000:   30 * time.Second,
		2000000: 30 * time.Second,
		1 << 62: 30 * time.Second,
	} {
		c := &UserConfig{Send: SendSettings{EchoWaitMS: ms}}
		if got := c.GetSendEchoWait(); got != want {
			t.Errorf("echo_wait_ms=%d: %v, want %v", ms, got, want)
		}
	}
}
