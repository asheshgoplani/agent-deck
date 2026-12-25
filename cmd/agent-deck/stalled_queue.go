package main

import (
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// queueStalled reports a Claude that keeps submitted prompts in its
// queued-messages list after its turn has ended (ASK-200): the hook says idle,
// the input box is empty and shows "Press up to edit queued messages". Nothing
// takes the queue up until an Enter is pressed there. agent-deck does not press
// it: the box is empty, and a question that opens at that moment would take the
// key. The send reports the message as not submitted.
func queueStalled(c send.PaneCapture, opts sendRetryOptions) bool {
	return session.IsClaudeCompatible(opts.tool) && c.OK && opts.hookIdleNow() &&
		!send.ComposerBodyIsSuggestion(c.Raw) && send.ComposerShowsQueuedHint(c.Raw, tmux.StripANSI)
}
