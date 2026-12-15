package tmux_test

import (
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// gatedSend is an automated send into s for gate family tool (the red run
// swaps in that head's API).
func gatedSend(s *tmux.Session, family, message string) error {
	_, err := send.TypeAndSubmitReport(send.Gated(s, family), message, 0, false, false, nil)
	return err
}
