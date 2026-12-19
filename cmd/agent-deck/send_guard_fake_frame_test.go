package main

import (
	"strings"
	"sync/atomic"
	"testing"
)

// A guarded send (--require-input-prompt) and a plain send both refuse,
// with no key typed, when the only "composer" on screen is border-shaped
// output: a frame drawn in agent-output indentation in the transcript, or
// under a question picker that shows no hint line.
func TestSendRefusesFrameDrawnByOutput(t *testing.T) {
	rule := strings.Repeat("─", 62)
	frame := "  ──────────\n  ❯ \n  ──────────\n"
	panes := map[string]string{
		"output": "⏺ Working on it.\n  ⎿  step one\n" + frame + "     step two\n\n⏺ Next I will check the logs.\n",
		"picker": "⏺ Bash(rm -rf build)\n" + rule + "\n ☐ Approach\n\nWhich approach should I take?\n\n" +
			"❯ 1. Rewrite\n  2. Incremental\n  3. Type something.\n" + rule + "\n  4. Chat about this\n" + frame,
	}
	for name, pane := range panes {
		for _, guarded := range []bool{true, false} {
			target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{pane}}
			tun := testGuardTuning(sendRetryOptions{maxRetries: 1, checkDelay: 0, verifyDelivery: true})
			tun.requireInputPrompt = guarded
			res, err := executeSend(target, "claude", "ordinary message", false, tun)
			if err == nil {
				t.Errorf("%s guarded=%v: send accepted (delivery=%q)", name, guarded, res.delivery)
			}
			if n := atomic.LoadInt32(&target.sendKeysCalls) + atomic.LoadInt32(&target.sendChunkedCalls) + atomic.LoadInt32(&target.sendEnterCalls); n != 0 {
				t.Errorf("%s guarded=%v: %d keystroke call(s) reached a pane with no composer", name, guarded, n)
			}
		}
	}
}

// A highlighted option framed by indented rules is still a dialog: the rows
// around it are not the composer's borders.
func TestNumberedDialogOpen_IndentedRulesAreNotTheComposer(t *testing.T) {
	pane := "Which one?\n  ──────────\n❯ 1. Yes\n  2. No\n  ──────────\n"
	if !numberedDialogOpen(pane) {
		t.Fatal("dialog framed by indented rules read as a composer draft")
	}
	draft := strings.Repeat("─", 40) + "\n❯ 1. first do this\n  2. then that\n" + strings.Repeat("─", 40) + "\n  ? for shortcuts\n"
	if numberedDialogOpen(draft) {
		t.Fatal("a numbered draft in the composer read as a dialog")
	}
}
