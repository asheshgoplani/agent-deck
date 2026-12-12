package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// Issue #3404: a message read from stdin over ssh has no end marker. When
// the link drops mid-upload the remote reads a clean EOF and would queue a
// cut copy. --message-sha256 names the whole message, so a cut copy is
// refused before anything is queued.

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestSendMessageSHA256RefusesACutMessage(t *testing.T) {
	home := t.TempDir()
	a := addSessionJSON(t, home, "sha-a", "claude")
	full := "first half of the instruction, then the part that says do NOT delete"
	cut := full[:30]
	stdout, stderr, code := runAgentDeckStdin(t, home, cut, "session", "send", a, "--message-file=-", "--json", "--queue",
		"--idempotency-key=k-sha-cut", "--message-sha256="+sha256Hex(full))
	if code != 2 || !strings.Contains(stdout+stderr, "message-sha256") {
		t.Fatalf("cut message: exit %d %s %s, want exit 2 naming --message-sha256", code, stdout, stderr)
	}
	if n := queuedRecordFiles(t, home); n != 0 {
		t.Fatalf("records after a cut message = %d, want 0", n)
	}
	// The whole message under the same key is then queued, not refused as a
	// key reuse: nothing was recorded for the cut copy.
	stdout, stderr, code = runAgentDeckStdin(t, home, full+"\n", "session", "send", a, "--message-file=-", "--json", "--queue",
		"--idempotency-key=k-sha-cut", "--message-sha256="+sha256Hex(full))
	// The test target is not running, so the send is recorded and fails at
	// once (exit 1); what matters is that it got a record of its own.
	if r := decodeKeyedSend(t, stdout); r.SendID == "" || strings.Contains(r.Error, "idempotency key already used") {
		t.Fatalf("whole message: exit %d %s %s", code, stdout, stderr)
	}
	if n := queuedRecordFiles(t, home); n != 1 {
		t.Fatalf("records after the whole message = %d, want 1", n)
	}
}

func TestSendMessageSHA256Validation(t *testing.T) {
	home := t.TempDir()
	a := addSessionJSON(t, home, "sha-v", "claude")
	for _, bad := range []string{"xyz", strings.Repeat("a", 63), strings.Repeat("A", 64)} {
		stdout, stderr, code := runAgentDeck(t, home, "session", "send", a, "hello", "--json", "--queue", "--message-sha256="+bad)
		if code != 2 {
			t.Fatalf("--message-sha256=%s: exit %d %s %s, want 2", bad, code, stdout, stderr)
		}
	}
	if n := queuedRecordFiles(t, home); n != 0 {
		t.Fatalf("records after bad sums = %d, want 0", n)
	}
	stdout, stderr, _ := runAgentDeck(t, home, "session", "send", "--help")
	if !strings.Contains(stdout+stderr, "-message-sha256") {
		t.Fatalf("send --help does not list --message-sha256")
	}
}
