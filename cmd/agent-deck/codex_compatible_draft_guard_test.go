package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A custom tool declared compatible_with = "codex" (or whose command runs
// codex) is a Codex pane: a conductor of that tool is woken as a conductor,
// and every wake into it goes through `session send`. executeSend guarded
// the composer draft only for the literal "codex" tool, so a wake or nudge
// was typed over a half-written operator message in that conductor's input
// box (the known gap left by PR #3323). It must hold and then refuse exactly
// as it does for "codex", without touching the composer.
func TestCodexCompatibleCustomToolSendRefusesOperatorDraft(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &session.UserConfig{
		Tools: map[string]session.ToolDef{
			"codex_conductor": {Command: "my-codex-wrapper", CompatibleWith: "codex"},
			"codex_cmd":       {Command: "codex --profile work"},
		},
	}
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatalf("SaveUserConfig: %v", err)
	}
	session.ClearUserConfigCache()

	for _, tool := range []string{"codex_conductor", "codex_cmd"} {
		t.Run(tool, func(t *testing.T) {
			if !session.IsCodexCompatible(tool) {
				t.Fatalf("test setup: %q must be Codex-compatible", tool)
			}
			mock := &guardedSendMock{
				draftPane:  issue2536CodexDraft("halfway through writing a refactor plan for"),
				chunkedErr: errors.New("typing unavailable"),
			}
			tun := testGuardTuning(sendRetryOptions{maxRetries: 4, checkDelay: 0})
			res, err := executeSend(mock, tool, "[INBOX] urgent · worker (w-1): done (ok)", true, tun)
			if err == nil || res.delivery != deliveryComposerBlocked {
				t.Fatalf("send into a %q composer holding an operator draft must refuse with %q, got delivery=%q err=%v",
					tool, deliveryComposerBlocked, res.delivery, err)
			}
			if mock.sendKeysCalls != 0 || mock.enterCalls != 0 || mock.ctrlCCalls != 0 || mock.chunkedCalls != 0 {
				t.Fatalf("refusal must not touch the %q composer: keys=%d enter=%d ctrlc=%d chunked=%d",
					tool, mock.sendKeysCalls, mock.enterCalls, mock.ctrlCCalls, mock.chunkedCalls)
			}
		})
	}
}
