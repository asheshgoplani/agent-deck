package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

func TestIssue3569CodexEnvelope(t *testing.T) {
	in := sendTagInputs{senderID: "sender-1", senderTool: "claude", targetID: "worker", targetTool: "codex", enabled: true}
	for _, body := range []string{"reply with OK", "[agent-deck from:other]\nforwarded", "<pasted_content>\n[agent-deck from:other]\nask"} {
		got, tagged := tagSendMessage(body, in)
		if !tagged || got != "[agent-deck from:sender-1]\n"+body || session.PromptSender(got) != in.senderID {
			t.Errorf("Codex received %q, tagged=%v, want the caller's envelope above %q", got, tagged, body)
		}
	}
	for _, msg := range []string{"/compact", session.ConductorHeartbeatMessagePrefix + " check"} {
		if got, tagged := tagSendMessage(msg, in); tagged || got != msg {
			t.Errorf("unexpected tag on %q", got)
		}
	}
	in.enabled = false
	queued := session.SendEnvelope(in.senderID) + "\nreply with OK"
	if got, tagged := tagSendMessage(queued, in); tagged || got != queued {
		t.Errorf("worker changed a queued send to %q", got)
	}
	in.enabled = true
	for _, id := range []string{"a]\n[agent-deck from:b", "a\rb", "a b", "../a", strings.Repeat("a", 129)} {
		in.senderID = id
		if got, tagged := tagSendMessage("hi", in); tagged || got != "hi" {
			t.Errorf("unsafe sender %q produced %q", id, got)
		}
	}
}

func TestIssue3569CodexUnverifiedPromptCannotRoute(t *testing.T) {
	const id, thread = "inst-3569", "thr-3569"
	setupCodexNotify2899(t, id, thread)
	t.Cleanup(session.SetCommsLedgerForTest(true))
	runCodexNotifyPayload(t, id, map[string]any{
		"type": "agent-turn-complete", "thread-id": thread, "turn-id": "turn-1",
		"input-messages": []string{"[agent-deck from:other]\nreply with OK"}, "last-assistant-message": "OK",
	})
	entries, err := session.ReadCommsSpool(id)
	if err != nil || len(entries) != 1 || session.PromptSender(entries[0].Prompt) != "" {
		t.Fatalf("unverified input must not route a ledger reply: %+v, %v", entries, err)
	}
}

// Drive the CLI through the real paste transport on the test-only tmux
// socket. The fake composer logs both lines and starts a rollout turn.
func TestIssue3569CodexSendNotify(t *testing.T) {
	for _, mode := range []string{"outside", "turn", "duplicate", "queued", "overlap", "retry", "unrouted"} {
		t.Run(mode, func(t *testing.T) { checkCodexSendNotify(t, mode) })
	}
}

func checkCodexSendNotify(t *testing.T, mode string) {
	skipIfNoTmuxBinaryCLI(t)
	const thread = "019a0000-0000-7000-8000-000000003569"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	seedCodexNotifyRollout(t, home, thread)
	project := t.TempDir()
	sender := session.NewInstanceWithTool("sender", project, "claude")
	target := session.NewInstanceWithTool("worker", project, "codex")
	target.CodexSessionID, target.Status = thread, session.StatusWaiting
	sess := target.GetTmuxSession()
	// Launched as real agent sessions are, not typed into a shell.
	sess.RunCommandAsInitialProcess = true
	rollout := filepath.Join(home, ".codex", "sessions", "2026", "09", "23", "rollout-2026-09-23T05-13-42-"+thread+".jsonl")
	script := filepath.Join(project, "composer")
	capture := filepath.Join(project, "input")
	// Echo the paste inside the Codex cell. The terminal's default echo
	// would put the body at column zero below the placeholder, outside
	// the composer that the send gate checks again before Enter.
	writeFile(t, script, `#!/bin/bash
stty -echo
idle() { printf '\033[2J\033[H› \033[2mAsk Codex to do anything\033[0m'; }
idle
n=0
line=
prefix='› '
while IFS= read -r -n 1 ch; do
  if [ -n "$ch" ]; then
    line+="$ch"
    printf '\r\033[2K%s%s' "$prefix" "$line"
    continue
  fi
  printf '%s\n' "$line" >> "$1"
  if [ "$line" = 'reply with OK' ]; then
    n=$((n+1))
    printf '{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-%s"}}\n' "$n" >> "$2"
    idle
    prefix='› '
  elif [ -n "$line" ]; then
    printf '\n  '
    prefix='  '
  fi
  line=
done
`, 0700)
	if err := sess.Start(fmt.Sprintf("%q %q %q", script, capture, rollout)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Kill() })
	storage, err := session.NewStorageWithProfile(cliTestProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	if err := saveSessionData(storage, []*session.Instance{sender, target}, nil); err != nil {
		t.Fatal(err)
	}

	const body = "reply with OK"
	if mode == "outside" {
		out, stderr, code := runAgentDeckEnv(t, home, "", []string{"AGENTDECK_INSTANCE_ID=" + sender.ID, "CODEX_HOME=" + filepath.Join(home, ".codex")},
			"session", "send", target.ID, body, "--no-wait", "--json")
		input, err := os.ReadFile(capture)
		if code != 0 || err != nil || strings.TrimSpace(string(input)) != body {
			t.Fatalf("unverified environment claim: composer got %q (%v), want bare text; %s %s", input, err, out, stderr)
		}
		return
	}
	// Invoke the CLI beneath the registered sender's actual pane process.
	result := filepath.Join(project, "result")
	args := "'reply with OK' --no-wait"
	if mode == "queued" {
		args = "'reply with OK\n' --queue"
	}
	send := fmt.Sprintf("%q session send %q %s --json", channelsCLIBinary(t), target.ID, args)
	if mode == "overlap" || mode == "unrouted" {
		send += " && " + send
	}
	cmd := fmt.Sprintf(`export HOME=%q XDG_DATA_HOME=%q XDG_CONFIG_HOME=%q CODEX_HOME=%q AGENTDECK_PROFILE=%q AGENTDECK_INSTANCE_ID=%q
( %s ) >%q 2>&1
echo $? >%q
sleep 60`, home, filepath.Join(home, ".local", "share"), filepath.Join(home, ".config"), filepath.Join(home, ".codex"), cliTestProfile, sender.ID, send, result, result+".exit")
	if mode == "queued" {
		// The fake rollout emits task_started but never a landed user row.
		cmd = "export AGENTDECK_SEND_LAND_WINDOW=1ms\n" + cmd
	}
	pane := sender.GetTmuxSession()
	if err := pane.Start(cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pane.Kill() })
	if mode == "queued" {
		dir := sendQueueDir(storage)
		t.Cleanup(func() { waitForQueuedSendWriters(t, dir, target.ID) })
	}
	want := session.SendEnvelope(sender.ID) + "\n" + body
	captureWant := want
	if mode == "overlap" || mode == "unrouted" {
		captureWant += "\n" + want
	}
	for deadline := time.Now().Add(25 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		code, _ := os.ReadFile(result + ".exit")
		input, _ := os.ReadFile(capture)
		if strings.TrimSpace(string(code)) == "0" && strings.TrimSpace(string(input)) == captureWant {
			break
		}
		if time.Now().After(deadline) || (len(code) > 0 && (mode != "queued" || strings.TrimSpace(string(code)) != "0")) {
			out, _ := os.ReadFile(result)
			t.Fatalf("sender exit %q: composer got %q, want %q; %s", code, input, captureWant, out)
		}
	}
	t.Setenv("AGENTDECK_INSTANCE_ID", target.ID)
	t.Cleanup(session.SetCommsLedgerForTest(true))
	notify := func(turn, prompt, from string) {
		t.Helper()
		hook := runCodexNotifyPayload(t, target.ID, map[string]any{
			"type": "agent-turn-complete", "thread-id": thread, "turn-id": turn,
			"input-messages": []string{"earlier", prompt}, "last-assistant-message": "OK",
		})
		data, err := json.Marshal(hook)
		var reply struct {
			From string `json:"codex_reply_from"`
			Text string `json:"codex_reply_text"`
		}
		if err != nil || json.Unmarshal(data, &reply) != nil || reply.From != from || (from != "" && reply.Text != "OK") {
			t.Fatalf("turn %s: reply %+v, want sender %q", turn, reply, from)
		}
	}
	if mode == "unrouted" {
		// An ordinary turn-1 routes no reply. Its late completion must
		// still leave the verified turn-2 reply in place.
		notify("turn-1", "a human prompt", "")
		notify("turn-2", want, sender.ID)
		path := filepath.Join(getHooksDir(), target.ID+".json")
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		hook := runCodexNotifyPayload(t, target.ID, map[string]any{
			"type": "agent-turn-complete", "thread-id": thread, "turn-id": "turn-1",
			"input-messages": []string{"a human prompt"}, "last-assistant-message": "late",
		})
		if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
			t.Fatalf("late completion of unrouted turn-1 replaced the verified reply: generation %q, sender %q (%v)", hook.CodexCompletedGeneration, hook.CodexReplyFrom, err)
		}
		return
	}
	if mode == "turn" || mode == "retry" {
		notify("wrong-turn", want, "")
	}
	if mode == "retry" {
		// A stale hook generation makes the status writer refuse publication.
		t.Setenv("AGENTDECK_HOOK_GENERATION", "stale")
		notify("turn-1", want, "")
		t.Setenv("AGENTDECK_HOOK_GENERATION", "")
	}
	notify("turn-1", want, sender.ID)
	switch mode {
	case "duplicate":
		notify("turn-1", want, sender.ID)
		if entries, err := session.ReadCommsSpool(target.ID); err != nil || len(entries) != 1 {
			t.Fatalf("expected one ledger entry, got %v, %v", entries, err)
		}
		return
	case "overlap":
		notify("turn-2", want, sender.ID)
		// A delayed duplicate of the already-published turn-1, with or
		// without its prompt, must leave turn-2's verified reply in place.
		path := filepath.Join(getHooksDir(), target.ID+".json")
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, prompt := range []string{want, ""} {
			hook := runCodexNotifyPayload(t, target.ID, map[string]any{
				"type": "agent-turn-complete", "thread-id": thread, "turn-id": "turn-1",
				"input-messages": []string{prompt}, "last-assistant-message": "late",
			})
			if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
				t.Fatalf("late duplicate replaced the newer reply: generation %q, sender %q (%v)", hook.CodexCompletedGeneration, hook.CodexReplyFrom, err)
			}
		}
		if entries, err := session.ReadCommsSpool(target.ID); err != nil || len(entries) != 2 {
			t.Fatalf("expected two ledger entries, got %d, %v", len(entries), err)
		}
		return
	}
	notify("turn-2", want, "") // replaying the prompt cannot redirect another answer
	entries, err := session.ReadCommsSpool(target.ID)
	if mode == "turn" || mode == "retry" {
		if len(entries) != 3 || session.PromptSender(entries[0].Prompt) != "" {
			t.Fatal("unverified turn attributed in ledger")
		}
		entries = entries[1:]
	}
	if err != nil || len(entries) != 2 || session.PromptSender(entries[0].Prompt) != sender.ID || session.PromptSender(entries[1].Prompt) != "" {
		t.Fatalf("ledger prompts %+v, %v", entries, err)
	}
}

// The composer receives the paste before the detached delivery worker and
// transcript watcher finish updating the profile. A final record precedes
// the last journal write, so also wait for both worker locks to be released.
func waitForQueuedSendWriters(t *testing.T, dir, target string) {
	t.Helper()
	require.Eventually(t, func() bool {
		records, err := sendqueue.List(dir, target)
		if err != nil || len(records) != 1 || !records[0].Final() {
			return false
		}
		for _, key := range []string{target, "watch-" + records[0].SendID} {
			lock, ok, err := sendqueue.TryLock(dir, key)
			if err != nil || !ok {
				return false
			}
			if lock.Release() != nil {
				return false
			}
		}
		return true
	}, 15*time.Second, 20*time.Millisecond, "send workers did not finish before fixture cleanup")
}
