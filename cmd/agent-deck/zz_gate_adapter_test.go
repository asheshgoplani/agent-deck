package main

import "io"

// The input-gate tests reach production code through these adapters, so the
// same test files also run against the head before the gate (the red run
// swaps in an adapter that calls that head's code). Here they are the
// production entry points.

// launchNoWaitSend is `launch -m --no-wait`'s initial prompt send.
func launchNoWaitSend(target sendRetryTarget, tool, message string) (sendRetryTarget, error) {
	gated, _, err := sendLaunchPromptNoWait(target, tool, message, 0)
	return gated, err
}

// draftInto is `session send --draft` without --require-input-prompt.
func draftInto(target sendRetryTarget, tool, message string) error {
	return executeDraft(newDraftTarget(target, tool, false), message)
}

// skillContinue is the `skill` restart's "continue".
func skillContinue(target sendRetryTarget, tool string) error {
	return sendSkillContinue(target, tool)
}

// skillContinueReport is what the `skill` restart prints for the
// "continue" send's result.
func skillContinueReport(err error, quiet bool, w io.Writer) {
	reportSkillContinue(err, quiet, w)
}
