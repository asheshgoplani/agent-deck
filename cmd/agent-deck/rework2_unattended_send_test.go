package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Rework round 2 of PR 3487 (sealed review of cc454f93, F1): the conductor
// heartbeat (script and bridge) and the standing-order timer run their
// --require-input-prompt send with AGENTDECK_SEND_UNATTENDED=1. Before the PR
// these sends took Claude's messaging socket under send_transport = "auto";
// the guard pinned them to tmux, so they were typed into the input box again.
// Like a wake (#3389) they now take the socket when one resolves, and only a
// typed fallback carries the guard.

const unattendedEnv = "AGENTDECK_SEND_UNATTENDED"

func TestRework2_UnattendedGuardedSendWithAutoAndSocket_GoesOverSocket(t *testing.T) {
	t.Setenv(session.MachineSendEnv, "")
	t.Setenv(unattendedEnv, "1")
	pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{claudeComposer("half-written operator mess")}}
	spy := &socketSpy{}

	res, err := performSend(claudeInst("sid"), pane, "[HEARTBEAT] ops", true, wakeTuning(t), "auto", false, nil, instResolveOK, spy.send)
	if err != nil {
		t.Fatalf("heartbeat over socket: %v", err)
	}
	if res.transport != "socket" || spy.calls != 1 {
		t.Fatalf("transport=%q socket writes=%d, want one socket write", res.transport, spy.calls)
	}
	if n := paneWrites(pane); n != 0 {
		t.Fatalf("the heartbeat typed into the conductor's pane (%d writes)", n)
	}
}

// With no socket the beat is typed, and the guard still refuses a menu
// before any key is typed.
func TestRework2_UnattendedTypedFallbackKeepsGuard(t *testing.T) {
	t.Setenv(session.MachineSendEnv, "")
	t.Setenv(unattendedEnv, "1")
	for _, transport := range []string{"auto", "tmux", ""} {
		pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{guardedMenu}}
		spy := &socketSpy{}
		res, err := performSend(claudeInst("sid"), pane, "[HEARTBEAT] ops", true, wakeTuning(t), transport, false, nil, resolveNoRecord, spy.send)
		if err == nil || res.delivery != deliveryMenuOpen || res.transport != "tmux" {
			t.Fatalf("%q: transport=%q delivery=%q err=%v, want the guard's menu_open on tmux", transport, res.transport, res.delivery, err)
		}
		if n := paneWrites(pane); n != 0 || spy.calls != 0 {
			t.Fatalf("%q: pane writes=%d socket writes=%d, want none", transport, n, spy.calls)
		}
	}
}

// The standing-order timer's child runs unattended.
func TestRework2_OrderSendRunsUnattended(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	fake := "#!/bin/sh\nprintf '%s\\n' \"${" + unattendedEnv + ":-unset}\" > '" + envFile + "'\ncat >/dev/null\necho '{\"success\": true}'\n"
	if err := os.WriteFile(filepath.Join(dir, "agent-deck"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(unattendedEnv, "")
	if _, err := sendOrderViaCLI("", "conductor-ops", "orders:x", "do the thing"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("order send never ran the CLI: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "1" {
		t.Fatalf("order send %s = %q, want 1", unattendedEnv, got)
	}
}

// F5: a reply that ends in a numbered list, then a composer holding a draft
// that starts with "1. ": the border line between them separates the reply's
// list from the draft, so this is not a dialog.
func TestRework2_NumberedDraftUnderNumberedReplyIsNotADialog(t *testing.T) {
	div := strings.Repeat("─", 40)
	pane := "Next steps:\n  1. build\n  2. test\n  3. ship\n" + div + "\n❯ 1. do the first thing\n" + div + "\n  auto mode on\n"
	g := &promptGuardTarget{tool: "claude"}
	if err := g.check(pane, nil); err != nil {
		t.Fatalf("numbered draft refused before typing: %v", err)
	}
	g2 := &promptGuardTarget{tool: "claude", typedBatches: 1}
	if err := g2.checkAfterTyping(pane, nil); err != nil {
		t.Fatalf("numbered draft refused after typing: %v", err)
	}
	// A draft of several numbered lines is drawn inside the composer too:
	// its second line is not a second option of a dialog.
	multi := "Next steps:\n  1. build\n" + div + "\n❯ 1. do the first thing\n  2. then the second\n" + div + "\n  auto mode on\n"
	if numberedDialogOpen(multi) {
		t.Fatal("a numbered multi-line draft in the composer read as a dialog")
	}
}

// F5 control: a dialog is still a dialog wherever its highlight sits,
// including an option that wraps onto a second line.
func TestRework2_NumberedDialogStillRefused(t *testing.T) {
	div := strings.Repeat("─", 40)
	for name, dialog := range map[string]string{
		"first":   div + "\nBash command\n  echo 'Please run /login'\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n",
		"last":    div + "\nBash command\n  echo 'Please run /login'\nDo you want to proceed?\n  1. Yes\n  2. Yes, and don't ask again\n❯ 3. No\n",
		"wrapped": div + "\nBash command\nDo you want to proceed?\n  1. Yes\n  2. Yes, and don't ask again for commands in\n     /a/very/long/path\n❯ 3. No\n",
		// N1 (review of 45e071b9): Claude's question picker draws a border
		// line between its options and "Chat about this"; the highlight on
		// that last row, below the border, is still a dialog.
		"picker below divider": "⏺ I need one decision.\n" + div + "\n ☐ Storage\nWhich backend? Please run /login first\n  1. SQLite\n  2. Redis\n  3. Type something.\n" + div + "\n❯ 4. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel\n",
	} {
		g := &promptGuardTarget{tool: "claude"}
		if err := g.check(dialog, nil); err == nil {
			t.Fatalf("%s: dialog passed the guard before typing", name)
		}
		g2 := &promptGuardTarget{tool: "claude", typedBatches: 1}
		if err := g2.checkAfterTyping(dialog, nil); err == nil {
			t.Fatalf("%s: dialog passed the guard after typing", name)
		}
		if !numberedDialogOpen(dialog) {
			t.Fatalf("%s: the numbered-dialog check missed it", name)
		}
	}
}

// F3: a wake (AGENTDECK_SEND_MACHINE=1) refused before anything was typed
// exits with session.WakeRefusedExitCode (3), the only status the daemon
// retries. Any other send keeps exit 1.
func TestDeliveryE2E_Rework2_UntypedWakeRefusalExitCode(t *testing.T) {
	parallelSubprocessTest(t)
	for _, tc := range []struct {
		name string
		env  []string
		want int
	}{
		{"wake", []string{"AGENTDECK_SEND_MACHINE=1"}, 3},
		{"ordinary send", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDeliveryEnv(t)
			parent := e.startFake("coordinator", "idle", "")
			e.setPhase(parent, "idle")
			draft := deliveryToken("PARENT_DRAFT") + " half written"
			keys := exec.Command("tmux", "send-keys", "-t", parent.tmux, "-l", draft)
			keys.Env = e.env
			if out, err := keys.CombinedOutput(); err != nil {
				t.Fatalf("type the draft: %v %s", err, out)
			}
			e.waitPane(parent, "the parent's draft", func(p string) bool { return strings.Contains(p, "❯ "+draft) })

			line := "[INBOX] reply · " + deliveryToken("WAKE") + " worker: ok"
			out, errOut, code := e.run("", tc.env,
				"session", "send", parent.id, line, "--no-wait", "--no-tag", "--require-input-prompt", "-q")
			if code != tc.want {
				t.Fatalf("exit %d, want %d (%s %s)", code, tc.want, out, errOut)
			}
			time.Sleep(time.Second)
			if got := parent.draft(t); got != draft {
				t.Fatalf("input box holds %q, want the draft %q", got, draft)
			}
		})
	}
}
