package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
)

// Issue #3404 (stage 1): a client that loses the reply to a queued send, or
// dies before saving its send_id, retries under the same
// --idempotency-key and gets the first send back instead of a second copy.

type keyedSendJSON struct {
	SendID           string `json:"send_id"`
	State            string `json:"state"`
	SessionID        string `json:"session_id"`
	Message          string `json:"message"`
	IdempotentReplay bool   `json:"idempotent_replay"`
	Success          *bool  `json:"success"`
	Error            string `json:"error"`
}

// queuedRecordFiles counts the send records (not key files) under home.
func queuedRecordFiles(t *testing.T, home string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if filepath.Base(filepath.Dir(path)) == "sendqueue" && strings.HasSuffix(path, ".json") {
			n++
		}
		return nil
	})
	return n
}

func decodeKeyedSend(t *testing.T, stdout string) keyedSendJSON {
	t.Helper()
	var r keyedSendJSON
	if err := json.Unmarshal([]byte(stdout), &r); err != nil {
		t.Fatalf("JSON: %v %q", err, stdout)
	}
	return r
}

// A repeat with the same key, target and text answers with the first
// record and writes nothing; a send without a key is unaffected.
func TestSendIdempotencyKeyReplaysFirstRecord(t *testing.T) {
	home := t.TempDir()
	id := addSessionJSON(t, home, "key-stopped", "claude")

	stdout, stderr, code := runAgentDeckStdin(t, home, "hello", "session", "send", id, "--message-file", "-", "--json", "--queue", "--idempotency-key", "intent-01")
	if code != 1 {
		t.Fatalf("first keyed send to a stopped target: exit %d %s %s", code, stdout, stderr)
	}
	first := decodeKeyedSend(t, stdout)
	if first.SendID == "" || first.State != "failed" || first.IdempotentReplay {
		t.Fatalf("first record: %+v", first)
	}

	stdout, stderr, code = runAgentDeckStdin(t, home, "hello", "session", "send", id, "--message-file", "-", "--json", "--queue", "--idempotency-key", "intent-01")
	if code != 1 {
		t.Fatalf("replay: exit %d %s %s", code, stdout, stderr)
	}
	again := decodeKeyedSend(t, stdout)
	if again.SendID != first.SendID || !again.IdempotentReplay || again.State != "failed" {
		t.Fatalf("replay must return the first send %s with idempotent_replay, got %+v", first.SendID, again)
	}
	if n := queuedRecordFiles(t, home); n != 1 {
		t.Fatalf("records after a replay = %d, want 1", n)
	}

	// Bare --json (the queued path without --queue) honours the key too.
	stdout, _, _ = runAgentDeckStdin(t, home, "hello", "session", "send", id, "--message-file", "-", "--json", "--idempotency-key", "intent-01")
	if r := decodeKeyedSend(t, stdout); r.SendID != first.SendID || !r.IdempotentReplay {
		t.Fatalf("bare --json replay: %s", stdout)
	}

	// No key: every call is its own send, as before.
	_, _, _ = runAgentDeckStdin(t, home, "hello", "session", "send", id, "--message-file", "-", "--json", "--queue")
	if n := queuedRecordFiles(t, home); n != 2 {
		t.Fatalf("records after an unkeyed send = %d, want 2", n)
	}
}

// The same key with other text or another target is refused, and the
// refusal does not echo the first send's text.
func TestSendIdempotencyKeyMismatchRefused(t *testing.T) {
	home := t.TempDir()
	a := addSessionJSON(t, home, "key-a", "claude")
	b := addSessionJSON(t, home, "key-b", "claude")
	stdout, _, _ := runAgentDeck(t, home, "session", "send", a, "secret first text", "--json", "--queue", "--idempotency-key", "k-mismatch")
	first := decodeKeyedSend(t, stdout)
	if first.SendID == "" {
		t.Fatalf("first: %s", stdout)
	}
	for _, tc := range []struct {
		name, target, text string
		extra              []string
	}{
		{"other text", a, "different text", nil},
		{"other target", b, "secret first text", nil},
		{"other delivery option", a, "secret first text", []string{"--require-input-prompt"}},
	} {
		args := append([]string{"session", "send", tc.target, tc.text, "--json", "--queue", "--idempotency-key", "k-mismatch"}, tc.extra...)
		stdout, stderr, code := runAgentDeck(t, home, args...)
		if code == 0 || !strings.Contains(stdout+stderr, "idempotency key already used for a different send") {
			t.Fatalf("%s: exit %d %s %s", tc.name, code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, "secret first text") && tc.text != "secret first text" {
			t.Fatalf("%s: refusal leaked the first send's text: %s %s", tc.name, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, first.SendID) {
			t.Fatalf("%s: refusal leaked the first send_id: %s %s", tc.name, stdout, stderr)
		}
	}
	if n := queuedRecordFiles(t, home); n != 1 {
		t.Fatalf("records after refused reuses = %d, want 1", n)
	}
}

// Bad keys and keys on a synchronous send exit 2 before anything is queued.
func TestSendIdempotencyKeyValidation(t *testing.T) {
	home := t.TempDir()
	id := addSessionJSON(t, home, "key-valid", "claude")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"path", []string{"--queue", "--json", "--idempotency-key", "../x"}, "invalid --idempotency-key"},
		{"leading dash", []string{"--queue", "--json", "--idempotency-key=-x"}, "invalid --idempotency-key"},
		{"space", []string{"--queue", "--json", "--idempotency-key", "a b"}, "invalid --idempotency-key"},
		{"too long", []string{"--queue", "--json", "--idempotency-key", strings.Repeat("k", 129)}, "invalid --idempotency-key"},
		{"sync send", []string{"--idempotency-key", "k1"}, "needs a queued send"},
		{"wait", []string{"--json", "--wait", "--idempotency-key", "k1"}, "needs a queued send"},
		{"no-wait", []string{"--json", "--no-wait", "--idempotency-key", "k1"}, "needs a queued send"},
	} {
		args := append([]string{"session", "send", id, "hello"}, tc.args...)
		stdout, stderr, code := runAgentDeck(t, home, args...)
		if code != 2 || !strings.Contains(stdout+stderr, tc.want) {
			t.Fatalf("%s: exit %d (want 2) %s %s", tc.name, code, stdout, stderr)
		}
	}
	png := filepath.Join(home, "shot.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeck(t, home, "session", "send", id, "look", "--image", png, "--json", "--queue", "--idempotency-key", "k1")
	if code != 2 || !strings.Contains(stdout+stderr, "cannot be combined with --image") {
		t.Fatalf("image: exit %d %s %s", code, stdout, stderr)
	}
	if n := queuedRecordFiles(t, home); n != 0 {
		t.Fatalf("records after refused keys = %d, want 0", n)
	}
	stdout, _, _ = runAgentDeck(t, home, "session", "send", "--help")
	if !strings.Contains(stdout, "-idempotency-key") {
		t.Fatalf("send --help lacks --idempotency-key")
	}
}

// On a running target the replay exits 0 with the first send_id while the
// first send is still in the queue, and only one copy is ever typed.
func TestSendIdempotencyKeyReplayWhileQueued(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	extra := []string{"AGENTDECK_SEND_WORKER_POLL=200ms", "AGENTDECK_SEND_LAND_WINDOW=2s"}
	if d := os.Getenv("TMUX_TMPDIR"); d != "" {
		extra = append(extra, "TMUX_TMPDIR="+d)
	}
	run := func(stdin string, args ...string) (string, string, int) {
		return runAgentDeckEnv(t, home, stdin, extra, args...)
	}
	project := filepath.Join(home, "sh")
	_ = os.MkdirAll(project, 0o755)
	stdout, stderr, code := run("", "add", "-t", "key-shell", "-c", "shell", "--no-parent", "--json", project)
	if code != 0 {
		t.Fatalf("add: %d %s %s", code, stdout, stderr)
	}
	var added struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(stdout), &added)
	if stdout, stderr, code := run("", "session", "start", added.ID, "--json"); code != 0 {
		t.Fatalf("start: %d %s %s", code, stdout, stderr)
	}
	t.Cleanup(func() { _, _, _ = run("", "session", "stop", added.ID) })
	time.Sleep(time.Second)

	send := func() keyedSendJSON {
		stdout, stderr, code := run("echo keyed-once", "session", "send", added.ID, "--message-file", "-", "--json", "--queue", "--idempotency-key", "shell-intent")
		if code != 0 {
			t.Fatalf("keyed send: exit %d %s %s", code, stdout, stderr)
		}
		return decodeKeyedSend(t, stdout)
	}
	first, again := send(), send()
	if first.SendID == "" || first.IdempotentReplay || again.SendID != first.SendID || !again.IdempotentReplay {
		t.Fatalf("first %+v, replay %+v", first, again)
	}
	if again.Success == nil || !*again.Success {
		t.Fatalf("replay of a pending send must report success: %+v", again)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		stdout, _, _ = run("", "session", "send-status", first.SendID, "--json")
		var st sendRecordJSON
		_ = json.Unmarshal([]byte(stdout), &st)
		if st.State == "failed" {
			t.Fatalf("worker failed the send: %+v", st)
		}
		if st.Settled || st.State == "landed" {
			if st.Attempts != 1 {
				t.Fatalf("keyed send typed %d times, want 1: %+v", st.Attempts, st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("send never delivered: %s", stdout)
		}
		time.Sleep(300 * time.Millisecond)
	}
	// After delivery the key still answers with the same send.
	if r := send(); r.SendID != first.SendID || !r.IdempotentReplay {
		t.Fatalf("replay after delivery: %+v", r)
	}
	if n := queuedRecordFiles(t, home); n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
}

// fakeKeyRemoteSSH is fakeGuardRemoteSSH for --idempotency-key: the remote's
// `session send --help` lists the flag only when keyed is true.
func fakeKeyRemoteSSH(t *testing.T, keyed bool) string {
	t.Helper()
	shim := t.TempDir()
	log := filepath.Join(shim, "calls.log")
	help := `printf 'Usage: agent-deck session send <id> <message> [options]\n  -json\n  -queue\n' >&2`
	if keyed {
		help = `printf 'Usage: agent-deck session send <id> <message> [options]\n  -idempotency-key string\n  -json\n  -queue\n' >&2`
	}
	script := `#!/bin/sh
for cmd; do :; done
printf '%s\n' "$cmd" >> ` + log + `
case "$cmd" in
  *"'session' 'send' '--help'"*)
    ` + help + `
    exit 0 ;;
  *"'session' 'send'"*)
    cat >/dev/null
    printf '{"success":true,"send_id":"s1","state":"queued"}\n'
    exit 0 ;;
esac
printf 'unexpected remote command: %s\n' "$cmd" >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(shim, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// An older remote that does not list --idempotency-key only sees the help
// probe; nothing is sent.
func TestRemoteKeyedSendRefusedByOlderRemote(t *testing.T) {
	for _, flagArgs := range [][]string{{"--idempotency-key", "k1"}, {"--idempotency-key=k1"}, {"-idempotency-key", "k1"}} {
		home := remoteGuardHome(t)
		callLog := fakeKeyRemoteSSH(t, false)
		args := append([]string{"remote", "edge", "session", "send", "task", "hello", "--json", "--queue"}, flagArgs...)
		stdout, stderr, code := runAgentDeck(t, home, args...)
		if code != 1 || !strings.Contains(stderr, `--idempotency-key unsupported on this remote "edge"`) {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", flagArgs, code, stdout, stderr)
		}
		calls, _ := os.ReadFile(callLog)
		if strings.Count(string(calls), "'session' 'send'") != 1 || !strings.Contains(string(calls), "'--help'") {
			t.Fatalf("%v: an older remote must only see the help probe, got:\n%s", flagArgs, calls)
		}
	}
}

// A remote that lists the flag gets the keyed send with the key intact; a
// key-looking word after "--" is message text and triggers no probe.
func TestRemoteKeyedSendForwarded(t *testing.T) {
	home := remoteGuardHome(t)
	callLog := fakeKeyRemoteSSH(t, true)
	stdout, stderr, code := runAgentDeck(t, home, "remote", "edge", "session", "send", "task", "hello", "--json", "--queue", "--idempotency-key", "k1")
	if code != 0 || !strings.Contains(stdout, `"send_id":"s1"`) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	calls, _ := os.ReadFile(callLog)
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	last := lines[len(lines)-1]
	if len(lines) != 2 || !strings.Contains(last, "'--idempotency-key' 'k1'") || strings.Contains(last, "'--help'") {
		t.Fatalf("want the help probe then the keyed send, got:\n%s", calls)
	}

	home = remoteGuardHome(t)
	callLog = fakeKeyRemoteSSH(t, false)
	if _, stderr, code := runAgentDeck(t, home, "remote", "edge", "session", "send", "task", "--json", "--", "--idempotency-key", "is text"); code != 0 {
		t.Fatalf("message after --: exit=%d stderr=%q", code, stderr)
	}
	calls, _ = os.ReadFile(callLog)
	if strings.Contains(string(calls), "'--help'") {
		t.Fatalf("text after -- must not trigger the probe, got:\n%s", calls)
	}
}

// A retry gets its send back even when a check a first send must pass would
// now refuse it: here the cost budget was spent after the first send.
func TestSendIdempotencyKeyReplayBeforeBudget(t *testing.T) {
	home, id := budgetHome(t, "", 5)
	stdout, _, _ := runAgentDeck(t, home, "session", "send", id, "wake up", "--json", "--queue", "--idempotency-key", "k-budget")
	first := decodeKeyedSend(t, stdout)
	if first.SendID == "" {
		t.Fatalf("first: %s", stdout)
	}
	cfgDir := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte("[costs.budgets]\nenforce = true\ndaily_limit = 1.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, _ := runAgentDeck(t, home, "session", "send", id, "wake up", "--json", "--queue", "--idempotency-key", "k-budget")
	again := decodeKeyedSend(t, stdout)
	if again.SendID != first.SendID || !again.IdempotentReplay || strings.Contains(stdout, "BUDGET_EXCEEDED") {
		t.Fatalf("replay over a spent budget must return %s, got %s %s", first.SendID, stdout, stderr)
	}
	// A new key is a new send, so the budget refuses it.
	stdout, _, _ = runAgentDeck(t, home, "session", "send", id, "wake up", "--json", "--queue", "--idempotency-key", "k-budget-2")
	if !strings.Contains(stdout, "BUDGET_EXCEEDED") {
		t.Fatalf("a new key over budget must be refused: %s", stdout)
	}
}

// A replay of a send cancelled before delivery reports the cancellation
// and exits 1 instead of saying "queued".
func TestSendIdempotencyKeyCancelledReplay(t *testing.T) {
	home := t.TempDir()
	id := addSessionJSON(t, home, "key-cancel", "claude")
	// Any queued send creates the profile's queue directory.
	_, _, _ = runAgentDeck(t, home, "session", "send", id, "seed", "--json", "--queue")
	var dir string
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "sendqueue" {
			dir = p
		}
		return nil
	})
	if dir == "" {
		t.Fatal("sendqueue dir not found")
	}
	now := time.Now()
	sendID, err := sendqueue.NextID(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	ts := now.UTC().Format(time.RFC3339Nano)
	rec := &sendqueue.Record{SendID: sendID, State: sendqueue.StateCancelled, Verdict: "queued", SessionID: id, Message: "hello",
		Key: "send:k-cancel", CreatedAt: ts, UpdatedAt: ts, Sender: "cli"}
	if err := sendqueue.Save(dir, rec); err != nil {
		t.Fatal(err)
	}
	keyPath := sendqueue.KeyPath(dir, rec.Key)
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte(sendID), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeck(t, home, "session", "send", id, "hello", "--json", "--queue", "--idempotency-key", "k-cancel")
	r := decodeKeyedSend(t, stdout)
	if code != 1 || r.SendID != sendID || !r.IdempotentReplay || r.Success == nil || *r.Success || !strings.Contains(stdout+stderr, "cancelled") {
		t.Fatalf("cancelled replay: exit %d %s %s", code, stdout, stderr)
	}
}
