package ui

import "testing"

func TestSeparateDeckSharedHookRepair(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", t.TempDir())
	prior := homeBackgroundWorkersEnabled
	homeBackgroundWorkersEnabled = true
	t.Cleanup(func() { homeBackgroundWorkersEnabled = prior })
	if claudeHooksStartupDecision(true, true, "").watch || shouldPromptHermesHooks(false, "") || shouldPromptKimiHooks(false, "") {
		t.Error("shared hook setup is active")
	}
	if shouldAutoInstallCursorHooks(nil, "cursor") {
		t.Error("would install shared Cursor hooks")
	}
	if claudeHooksStartupDecision(true, false, "").reinstall {
		t.Error("would repair shared Claude hooks")
	}
}
