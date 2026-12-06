package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
)

// PR #3469 review F1. The readiness wait a Codex send runs before it types
// no longer passes at an open menu (issue #3463). A guarded send
// (--require-input-prompt) must still refuse at once with menu_open and
// "no keys typed", and the send queue must classify that as not sent (so it
// retries), not as typed with an unknown outcome.

const issue3469CodexApproval = "  Would you like to run the following command?\n" +
	"  $ ls -la\n" +
	"› 1. Yes, proceed (y)\n" +
	"  2. No, and tell Codex what to do differently (esc)\n" +
	"\n" +
	"  Press enter to confirm or esc to cancel\n"

const issue3469CodexHooksReview = "  Hooks need review\n" +
	"  1 hook is new or changed.\n" +
	"\n" +
	"› 1. Review hooks\n" +
	"  2. Trust all and continue\n" +
	"  3. Continue without trusting (hooks won't run)\n" +
	"\n" +
	"  enter confirm · esc skip\n"

// issue3469QueueResult is the --json result `session send` prints when its
// readiness wait fails, as the queue worker reads it from the child.
func issue3469QueueResult(err error) map[string]interface{} {
	msg, code, data := readyFailure("worker", "id-1", err)
	result := map[string]interface{}{}
	for k, v := range data {
		result[k] = v
	}
	result["success"] = false
	result["error"] = msg
	result["code"] = code
	return result
}

func TestIssue3469_GuardedSendAtCodexMenuIsNotSent(t *testing.T) {
	for name, pane := range map[string]string{"approval": issue3469CodexApproval, "hooks review": issue3469CodexHooksReview} {
		t.Run(name, func(t *testing.T) {
			target := &mockSendRetryTarget{statuses: []string{"active", "waiting"}, panes: []string{pane}}
			start := time.Now()
			err := send.WaitForAgentReady(target, "codex", time.Minute, sendReadyGates("codex", true))
			if err == nil {
				t.Fatal("guarded send passed readiness at an open Codex menu")
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("refused after %s; must refuse at once", elapsed)
			}
			result := issue3469QueueResult(err)
			if result["delivery"] != deliveryMenuOpen || !strings.Contains(result["error"].(string), "no keys typed") {
				t.Fatalf("result=%v, want delivery menu_open and no keys typed", result)
			}
			if outcome, _ := classifyChild(result, 1); outcome != childNotSent {
				t.Fatalf("queue outcome=%v, want not sent", outcome)
			}
			if target.sendKeysCalls+target.sendEnterCalls+target.sendChunkedCalls+target.sendCtrlCCalls != 0 {
				t.Fatal("keys reached the menu")
			}
		})
	}
}

// An unguarded send keeps the launch behaviour: it waits for the menu to
// clear, and only the guarded send refuses at once.
func TestIssue3469_SendReadyGates(t *testing.T) {
	if g := sendReadyGates("codex", false); !g.CodexPrompt || g.RefuseOpenMenu {
		t.Fatalf("unguarded codex gates=%+v", g)
	}
	if g := sendReadyGates("codex", true); !g.CodexPrompt || !g.RefuseOpenMenu {
		t.Fatalf("guarded codex gates=%+v", g)
	}
	if g := sendReadyGates("claude", true); !g.ClaudeComposer || g.CodexPrompt {
		t.Fatalf("claude gates=%+v", g)
	}
}

// A plain readiness timeout stays a timeout: nothing proves it was untyped
// in the queue's eyes beyond the error text, and it is not a menu refusal.
func TestIssue3469_ReadyTimeoutIsNotMenuOpen(t *testing.T) {
	msg, _, data := readyFailure("worker", "id-1", errors.New("agent not ready after 10m0s"))
	if data["delivery"] == deliveryMenuOpen || !strings.Contains(msg, "timeout waiting for agent") {
		t.Fatalf("msg=%q data=%v", msg, data)
	}
	wrapped := fmt.Errorf("ready: %w", send.ErrMenuOpen)
	if _, _, data := readyFailure("worker", "id-1", wrapped); data["delivery"] != deliveryMenuOpen {
		t.Fatalf("wrapped ErrMenuOpen lost: %v", data)
	}
}

// Review F4 sibling: the prompt guard reads a Codex menu under a usage-limit
// banner as a menu, so it never types into the picker.
func TestIssue3469_PromptGuardSeesCodexMenuUnderBanner(t *testing.T) {
	pane := "■ You've hit your usage limit. To continue using Codex, start a free\n" +
		"trial of Plus today (https://chatgpt.com/explore/plus), or try again at Oct 10th, 2026 8:03 AM.\n" +
		"› Ask Codex to do anything\n" +
		"  Your current model is rate limited for this account.\n" +
		"› 1. Switch to gpt-5.6-luna                 Fast and affordable agentic coding model.\n" +
		"  2. Keep current model\n" +
		"  Press enter to confirm or esc to go back\n"
	guard := &promptGuardTarget{sendRetryTarget: &mockSendRetryTarget{panes: []string{pane}}, tool: "codex"}
	if err := guard.beforeBatch(); err == nil || !guard.menuOpen {
		t.Fatalf("err=%v menuOpen=%v, want a menu refusal", err, guard.menuOpen)
	}
}
