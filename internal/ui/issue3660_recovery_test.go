package ui

import (
	"strings"
	"testing"
)

// Recovery of a swallowed Enter (#3660, round 2). The delayed Enter of the
// send can be lost; the loop then sees our text still in the conductor's
// composer and presses Enter again. These panes are real captures where that
// recovery was lost, and the dialogs it must still never answer.

// codex167Stuck is a Codex 0.167 capture with the input row holding text.
// The model and warnings footer stays under it, after a blank row.
func codex167Stuck(t *testing.T, fixture, text string) string {
	t.Helper()
	pane := fixtureTail(t, "../../cmd/agent-deck/testdata/issue3085/"+fixture, 40)
	const placeholder = "\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m"
	if !strings.Contains(pane, placeholder) {
		t.Fatalf("%s: no idle input row", fixture)
	}
	return strings.Replace(pane, placeholder, "\x1b[1m›\x1b[0m "+text, 1)
}

func TestConductorDelivery_Codex167SwallowedEnterRecovered(t *testing.T) {
	long := conductorEnterMsg + " and reply with a short summary of what changed since the last heartbeat"
	for _, fixture := range []string{"terra-idle.txt", "sol-idle.txt", "sol-idle-w60.txt", "sol-idle-w120.txt"} {
		for name, stuck := range map[string]string{
			"one row": codex167Stuck(t, fixture, conductorEnterMsg),
			// A long message wraps onto indented rows above the blank row.
			"wrapped": codex167Stuck(t, fixture, long[:60]+"\n  "+long[60:]),
		} {
			msg := conductorEnterMsg
			if name == "wrapped" {
				msg = long
			}
			idle := fixtureTail(t, "../../cmd/agent-deck/testdata/issue3085/"+fixture, 40)
			f := &fakeConductorPane{captures: []string{idle, stuck, idle}, statuses: []string{"waiting"}}
			err := deliverToConductorPaneGuarded(toolConductorPane{f, "codex"}, msg, conductorGuardOpts(), 10, 0)
			if err != nil {
				t.Errorf("%s %s: %v, want delivered", fixture, name, err)
			}
			if f.enterCalls != 1 {
				t.Errorf("%s %s: %d recovery Enters, want 1", fixture, name, f.enterCalls)
			}
		}
	}
}

// An operator draft in a Codex 0.167 composer is still refused untouched,
// and the approval dialog still gets no Enter.
func TestConductorDelivery_Codex167DraftAndDialog(t *testing.T) {
	draft := fixtureTail(t, "../../cmd/agent-deck/testdata/issue3085/terra-draft.txt", 40)
	f := &fakeConductorPane{captures: []string{draft}, statuses: []string{"waiting"}}
	if err := deliverToConductorPaneGuarded(toolConductorPane{f, "codex"}, conductorEnterMsg, conductorGuardOpts(), 10, 0); err == nil || f.sendKeysCalls != 0 || f.enterCalls != 0 {
		t.Fatalf("codex draft: err=%v typed=%d enters=%d, want refused untouched", err, f.sendKeysCalls, f.enterCalls)
	}
	idle := fixtureTail(t, "../../cmd/agent-deck/testdata/issue3085/terra-idle.txt", 40)
	approval := fixtureTail(t, "../../cmd/agent-deck/testdata/issue3085/terra-approval.txt", 40)
	f = &fakeConductorPane{captures: []string{idle, approval}, statuses: []string{"waiting"}}
	if err := deliverToConductorPaneGuarded(toolConductorPane{f, "codex"}, conductorEnterMsg, conductorGuardOpts(), 10, 0); err == nil || f.enterCalls != 0 {
		t.Fatalf("codex approval: err=%v enters=%d, want not confirmed, 0 Enters", err, f.enterCalls)
	}
}

// Claude's session survey and dialog text quoted at the end of a reply sit
// in the transcript above a live composer. They do not own the keyboard:
// the recovery Enter still fires when the composer holds our text.
func TestConductorDelivery_TranscriptDialogTextDoesNotBlockRecovery(t *testing.T) {
	rule := strings.Repeat("─", 62)
	frame := func(body string) string {
		return rule + "\n❯ " + body + "\n" + rule + "\n  ⏵⏵ bypass permissions on\n"
	}
	survey := fixtureTail(t, "../tmux/testdata/status_corpus/claude-local-huawei_cfe7d2c4.txt", 40)
	quotedOption := "⏺ The dialog showed:\n\n  Do you want to proceed?\n  ❯ 1. Yes\n    2. No\n"
	quotedFooter := "⏺ Then it showed the footer \"Enter to confirm · Esc to cancel\" and\n  waited for a key.\n\n"
	cases := map[string][2]string{
		"session survey": {survey, strings.Replace(survey, "❯\u00a0\n", "❯\u00a0"+conductorEnterMsg+"\n", 1)},
		"quoted option":  {quotedOption + frame(""), quotedOption + frame(conductorEnterMsg)},
		"quoted footer":  {quotedFooter + frame(""), quotedFooter + frame(conductorEnterMsg)},
	}
	for name, c := range cases {
		idle, stuck := c[0], c[1]
		if idle == stuck {
			t.Fatalf("%s: stuck pane not built", name)
		}
		f := &fakeConductorPane{captures: []string{idle, stuck, idle}, statuses: []string{"waiting"}}
		if err := deliverToConductorPaneGuarded(f, conductorEnterMsg, conductorGuardOpts(), 10, 0); err != nil {
			t.Errorf("%s: %v, want delivered", name, err)
		}
		if f.enterCalls != 1 {
			t.Errorf("%s: %d recovery Enters, want 1", name, f.enterCalls)
		}
	}
}

// The other direction: a real dialog at the bottom still gets no Enter,
// whatever the transcript above it quotes, and a box holding our text drawn
// over a live dialog is not the composer.
func TestConductorDelivery_LiveDialogStillGetsNoEnter(t *testing.T) {
	rule := strings.Repeat("─", 62)
	quoted := "⏺ Earlier the survey asked:\n\n  1: Bad    2: Fine   3: Good   0: Dismiss\n"
	perm := rule + "\n Bash command\n\n   rm -rf build\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No, and tell Claude what to do differently (esc)\n"
	ourBox := rule + "\n❯ " + conductorEnterMsg + "\n" + rule + "\n"
	panes := map[string]string{
		"permission dialog under quoted survey":     quoted + perm,
		"our text in a box over a permission menu":  quoted + ourBox + " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n",
		"our text in a box over a hint footer":      quoted + ourBox + " Select model\n\n   Default\n   Opus\n\n Enter to confirm · Esc to cancel\n",
		"our text in a box, dialog below footer":    quoted + ourBox + "  ⏵⏵ bypass permissions on\n\n Allow this edit?\n   Yes\n   No\n Esc to cancel\n",
		"our text in a box between dialog options":  strings.Replace(perm, "   2. No", ourBox+"   2. No", 1),
		"our text in a box under a permission menu": quoted + perm + "\n" + ourBox,
		"our text in a box under a trust footer":    " Quick safety check: Is this a project you trust?\n\n   1. Yes, I trust this folder\n   2. No, exit\n\n Enter to confirm · Esc to cancel\n" + ourBox,
		"our text in a box above a workflow pill":   fixtureTailCut(t, "../tmux/testdata/background_work/workflow-permission-menu.txt", 40, 2) + ourBox + "\n  ◯ probe-two-agents  ▰▰▱▱  1/2 · 22s\n",
	}
	for name, pane := range panes {
		f := &fakeConductorPane{captures: []string{idleConductorComposer(), pane}, statuses: []string{"waiting"}}
		err := deliverToConductorPaneGuarded(f, conductorEnterMsg, conductorGuardOpts(), 10, 0)
		if f.enterCalls != 0 {
			t.Errorf("%s: %d Enter press(es) into a dialog", name, f.enterCalls)
		}
		if err == nil {
			t.Errorf("%s: dialog confirmed the delivery", name)
		}
	}
}

// fixtureTailCut is fixtureTail without its last cut lines.
func fixtureTailCut(t *testing.T, path string, n, cut int) string {
	t.Helper()
	l := strings.Split(strings.TrimRight(fixtureTail(t, path, n), "\n"), "\n")
	return strings.Join(l[:len(l)-cut], "\n") + "\n"
}

// Real dialogs that draw their rows at an indent of two (the MCP server
// prompt, the usage-limit notice) with a box holding our text under them:
// no Enter.
func TestConductorDelivery_IndentedDialogOverBoxGetsNoEnter(t *testing.T) {
	rule := strings.Repeat("─", 62)
	ourBox := rule + "\n❯ " + conductorEnterMsg + "\n" + rule + "\n"
	for _, f := range []string{
		"../tmux/testdata/status_corpus/claude-local-codex-bar_e2e1c2e8.txt",
		"../tmux/testdata/status_corpus/claude-remote-agentbox-LEDGER-proj-a_fd8d422e.txt",
	} {
		pane := fixtureTail(t, f, 40) + ourBox
		p := &fakeConductorPane{captures: []string{idleConductorComposer(), pane}, statuses: []string{"waiting"}}
		err := deliverToConductorPaneGuarded(p, conductorEnterMsg, conductorGuardOpts(), 10, 0)
		if p.enterCalls != 0 || err == nil {
			t.Errorf("%s: enters=%d err=%v, want 0 Enters, not confirmed", f, p.enterCalls, err)
		}
	}
}
