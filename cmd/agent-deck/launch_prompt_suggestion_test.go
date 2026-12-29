package main

import (
	"testing"
)

// `launch -m … --no-wait` runs the same pre-send probe as the waited launch:
// a shown Claude prompt suggestion turns on the typed text check (exercised
// by TestGuardedSendAtSuggestionUsesTypedTextCheck), so an Enter whose typed
// bytes were lost on a cold start never submits the suggestion.
func TestLaunchNoWaitPromptConfirmsTypedTextAtSuggestion(t *testing.T) {
	pane := &mockSendRetryTarget{panes: []string{ghostPane(ghostRows["focused"])}}
	if opts := launchPromptSendOptions(pane, "claude"); !opts.suggestionShownBeforeSend || !opts.composerPasteFreeBeforeSend {
		t.Fatalf("claude probe: suggestion=%v pasteFree=%v, want true true", opts.suggestionShownBeforeSend, opts.composerPasteFreeBeforeSend)
	}
	if opts := launchPromptSendOptions(pane, "codex"); opts.suggestionShownBeforeSend {
		t.Fatal("the Claude suggestion rule must not apply to a codex launch")
	}
}
