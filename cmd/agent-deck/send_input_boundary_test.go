package main

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
)

// Codex review of PR #3606, finding 1: `session send` waits for readiness
// (send.WaitForAgentReady, whose last capture can be 300 ms old when it
// returns) and then types the message and presses Enter. Nothing looked at
// the pane again, so a trust or approval menu drawn in that gap received the
// keys, and the Enter picked its highlighted option. executeSend runs after
// the readiness wait, so a menu on its first capture is a menu that opened
// after the pane read ready.

// boundaryMenus is one open menu per tool family, as each tool draws it.
var boundaryMenus = map[string]string{
	"claude": "Read file\n\n" +
		" Do you want to proceed?\n" +
		" ❯ 1. Yes\n" +
		"   2. Yes, and don't ask again for this project\n" +
		"   3. No, and tell Claude what to do differently (esc)\n",
	"codex": "• I'll list the files.\n" +
		"  Would you like to run the following command?\n" +
		"  $ rm -rf build\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. No, and tell Codex what to do differently (esc)\n" +
		"\n" +
		"  Press enter to confirm or esc to cancel\n",
	"gemini": "╭──────────────────────────────────────────╮\n" +
		"│ ?  Shell rm -rf build                    │\n" +
		"│                                          │\n" +
		"│ Allow execution of: 'rm'?                │\n" +
		"│                                          │\n" +
		"│ ● 1. Yes, allow once                     │\n" +
		"│   2. Yes, allow always ...               │\n" +
		"│   3. No, suggest changes (esc)           │\n" +
		"╰──────────────────────────────────────────╯\n",
	"antigravity": "Do you trust the contents of this project?\n" +
		"> 1. Yes, trust this folder\n" +
		"  2. No, exit\n",
	"shell": "$ ./deploy.sh\n" +
		"? Overwrite the production config?\n" +
		"❯ 1. Yes\n" +
		"  2. No\n",
	"my-custom-tool": "Apply these changes?\n" +
		"❯ 1. Apply\n" +
		"  2. Discard\n",
}

func TestExecuteSend_MenuOpenedAfterReadyGetsNoKeys(t *testing.T) {
	for tool, menu := range boundaryMenus {
		t.Run(tool, func(t *testing.T) {
			mock := &mockSendRetryTarget{
				statuses: []string{"waiting"},
				panes:    []string{menu},
			}
			res, err := executeSend(mock, tool, "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 3}))
			if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 0 {
				t.Fatalf("%s: typed into an open menu (%d send-keys) and pressed its Enter; delivery=%q err=%v", tool, got, res.delivery, err)
			}
			if got := atomic.LoadInt32(&mock.sendEnterCalls) + atomic.LoadInt32(&mock.sendChunkedCalls) + atomic.LoadInt32(&mock.sendCtrlCCalls); got != 0 {
				t.Fatalf("%s: sent %d other key batches to an open menu", tool, got)
			}
			if err == nil {
				t.Fatalf("%s: a send refused at the input boundary must fail", tool)
			}
			if claudeOrCodex(tool) {
				// The composer draft guard (Claude and Codex) already
				// refused this frame on main, before the boundary.
				if res.delivery != deliveryComposerBlocked || !strings.Contains(err.Error(), "nothing was typed") {
					t.Fatalf("%s: delivery=%q err=%v, want %q with nothing typed", tool, res.delivery, err, deliveryComposerBlocked)
				}
				return
			}
			if !errors.Is(err, send.ErrMenuOpen) || !strings.Contains(err.Error(), "no keys typed") {
				t.Fatalf("%s: err=%v, want ErrMenuOpen saying no keys were typed", tool, err)
			}
			if res.delivery != deliveryMenuOpen || !res.untyped {
				t.Fatalf("%s: delivery=%q untyped=%v, want %q untyped", tool, res.delivery, res.untyped, deliveryMenuOpen)
			}
		})
	}
}

// A pane that still shows its ready prompt sends exactly as before: one
// send-keys with its Enter.
func TestExecuteSend_ReadyPaneStillSends(t *testing.T) {
	ready := map[string]string{
		"claude":         claudeComposer(""),
		"codex":          "• Worked for 1m 2s · done 5:01 PM\n› Ask Codex to do anything\n  gpt-6-sol · /work/sb · Context 100% left\n",
		"gemini":         "╭──────────────────────╮\n│ > Type your message  │\n╰──────────────────────╯\n",
		"shell":          "build ok\n$ ",
		"my-custom-tool": "ready\n> ",
	}
	for tool, pane := range ready {
		t.Run(tool, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{pane}}
			_, _ = executeSend(mock, tool, "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 1}))
			if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
				t.Fatalf("%s: ready pane got %d send-keys, want 1", tool, got)
			}
		})
	}
}

func claudeOrCodex(tool string) bool { return tool == "claude" || tool == "codex" }

// `launch -m --no-wait` types the prompt through sendWithRetryTarget with
// launchPromptSendOptions and no readiness wait. A menu the tool drew at
// startup (folder trust, sign-in) must get neither the prompt nor its Enter,
// for every tool family; the Claude and Codex launch paths have no draft
// guard in front of this.
func TestLaunchPromptSend_MenuGetsNoKeys(t *testing.T) {
	for tool, menu := range boundaryMenus {
		t.Run(tool, func(t *testing.T) {
			mock := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{menu}}
			delivery, err := sendWithRetryTarget(mock, "run the tests", skipClaudeDeliveryVerify(tool), launchPromptSendOptions(mock, tool))
			if got := atomic.LoadInt32(&mock.sendKeysCalls) + atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
				t.Fatalf("%s: launch prompt sent %d key batches into an open menu; delivery=%q err=%v", tool, got, delivery, err)
			}
			if err == nil || delivery != deliveryMenuOpen || !errors.Is(err, send.ErrMenuOpen) {
				t.Fatalf("%s: delivery=%q err=%v, want %q / ErrMenuOpen", tool, delivery, err, deliveryMenuOpen)
			}
		})
	}
}
