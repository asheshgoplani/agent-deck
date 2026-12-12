package integration

import (
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Moved from internal/integration/poll.go.
//
// WaitForPaneContent polls the tmux pane output until it contains the expected string.
// Uses a 200ms poll interval. Handles nil tmux session gracefully (keeps polling).
func WaitForPaneContent(t TestingT, inst *session.Instance, contains string, timeout time.Duration) {
	t.Helper()

	WaitForCondition(t, timeout, 200*time.Millisecond,
		fmt.Sprintf("pane contains %q", contains),
		func() bool {
			tmuxSess := inst.GetTmuxSession()
			if tmuxSess == nil {
				return false
			}
			content, err := tmuxSess.CapturePaneFresh()
			if err != nil {
				return false
			}
			return strings.Contains(content, contains)
		},
	)
}
