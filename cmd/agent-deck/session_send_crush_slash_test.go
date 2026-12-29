package main

import (
	"strings"
	"testing"
)

// Crush opens its command list on a "/": such a message is refused at once,
// before it is queued. A "/" further on is text. The rule is Crush's
// own.
func TestSendToCrushRefusesSlashFirst(t *testing.T) {
	home := t.TempDir()
	crush := addSessionJSON(t, home, "slash-crush", "crush")
	claude := addSessionJSON(t, home, "slash-claude", "claude")
	const refusal = "not sent: Crush opens its command list on '/'"
	for _, flags := range [][]string{{"--json"}, {"--json", "--queue"}, {"--json", "--no-wait"}, {"--no-wait"}, {"--json", "--draft"}} {
		stdout, stderr, code := runAgentDeck(t, home, append([]string{"session", "send", crush, " /status"}, flags...)...)
		if code != 1 || !strings.Contains(stdout+stderr, refusal) || strings.Contains(stdout, `"success": true`) {
			t.Errorf("%v: exit %d %s %s, want exit 1 and %q", flags, code, stdout, stderr, refusal)
		}
	}
	for _, message := range []string{"!ls", `C:\temp\`, "exit", "look ╭──╮"} {
		stdout, stderr, code := runAgentDeck(t, home, "session", "send", crush, message, "--json")
		if code != 1 || !strings.Contains(stdout+stderr, "not sent: ") {
			t.Errorf("%q: exit %d %s %s", message, code, stdout, stderr)
		}
	}
	if n := queuedRecordFiles(t, home); n != 0 {
		t.Fatalf("a refused message left %d queue records", n)
	}
	for _, args := range [][]string{{crush, "look at /tmp/x"}, {claude, "/status"}} {
		stdout, stderr, _ := runAgentDeck(t, home, "session", "send", args[0], args[1], "--json")
		if strings.Contains(stdout+stderr, "command list") {
			t.Errorf("%q: %s %s", args[1], stdout, stderr)
		}
	}
}
