package session

import "testing"

// Issue #3338: a coordinator that relays its worker's record verbatim must not
// assert its OWN done. Only a sentinel the session prints as its own line (the
// marker at the start of the line, after optional whitespace, and outside a
// fenced code block) counts.

// The coordinator reply from the issue's log, verbatim.
const issue3338InlineQuote = "record received: `===AGENTDECK_DONE=== status=ok summary=probe worker done` (urgent, from the inbox). The Codex worker has not reported yet."

func TestIssue3338_ParseRejectsQuotedMarker(t *testing.T) {
	cases := []struct{ name, line string }{
		{"inline quote after prose", issue3338InlineQuote},
		{"prose before marker", "blah blah ===AGENTDECK_DONE=== status=ok summary=all green now"},
		{"backticked at line start", "`===AGENTDECK_DONE=== status=ok summary=probe worker done`"},
		{"indented backticked", "   `===AGENTDECK_DONE=== status=ok summary=x`"},
		{"double-quoted", `"===AGENTDECK_DONE=== status=ok summary=x"`},
		{"single-quoted", `'===AGENTDECK_DONE=== status=ok summary=x'`},
		{"markdown blockquote", "> ===AGENTDECK_DONE=== status=ok summary=x"},
		{"list item", "- ===AGENTDECK_DONE=== status=ok summary=x"},
		{"bracketed record", "[urgent] coord: ===AGENTDECK_DONE=== status=ok summary=x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if sig, ok := ParseDoneSentinel(tc.line); ok {
				t.Fatalf("quoted marker %q parsed as own done: %+v", tc.line, sig)
			}
		})
	}
}

func TestIssue3338_ParseAcceptsOwnLine(t *testing.T) {
	cases := []struct{ name, line, status, summary string }{
		{"bare", "===AGENTDECK_DONE=== status=ok summary=did it", "ok", "did it"},
		{"leading spaces (kickoff indent)", "  ===AGENTDECK_DONE=== status=ok summary=did it", "ok", "did it"},
		{"leading tab", "\t===AGENTDECK_DONE=== status=fail summary=blocked", "fail", "blocked"},
		{"CRLF", "===AGENTDECK_DONE=== status=ok summary=did it\r", "ok", "did it"},
		// A summary may itself mention a quote; only the line start matters.
		{"summary holds backticks", "===AGENTDECK_DONE=== status=ok summary=fixed `foo` in bar", "ok", "fixed `foo` in bar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig, ok := ParseDoneSentinel(tc.line)
			if !ok {
				t.Fatalf("own sentinel %q rejected", tc.line)
			}
			if sig.Status != tc.status || sig.Summary != tc.summary {
				t.Fatalf("got %+v, want status=%q summary=%q", sig, tc.status, tc.summary)
			}
		})
	}
}

func TestIssue3338_ScanCoordinatorReplyIsNotDone(t *testing.T) {
	texts := map[string]string{
		"inline quote":       issue3338InlineQuote,
		"fenced relay":       "Worker W reported:\n```\n===AGENTDECK_DONE=== status=ok summary=probe worker done\n```\nStill waiting on the Codex worker.",
		"tilde fenced relay": "Record:\n~~~text\n===AGENTDECK_DONE=== status=ok summary=w done\n~~~\n",
		"indented fence":     "Record:\n  ```\n  ===AGENTDECK_DONE=== status=ok summary=w done\n  ```\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			if sig, ok := ScanDoneSentinel(text); ok {
				t.Fatalf("relayed record counted as own done: %+v", sig)
			}
		})
	}
}

func TestIssue3338_ScanOwnSentinelAfterRelayAndLastWins(t *testing.T) {
	text := "Worker W reported:\n```\n===AGENTDECK_DONE=== status=fail summary=worker failed\n```\n" +
		"===AGENTDECK_DONE=== status=fail summary=first try\n" +
		"retried; " + issue3338InlineQuote + "\n" +
		"===AGENTDECK_DONE=== status=ok summary=coordinator done\n" +
		"```\n===AGENTDECK_DONE=== status=fail summary=quoted after\n```\n"
	sig, ok := ScanDoneSentinel(text)
	if !ok {
		t.Fatal("own sentinel not found")
	}
	if sig.Status != "ok" || sig.Summary != "coordinator done" {
		t.Fatalf("got %+v, want the coordinator's own last sentinel", sig)
	}
}

func TestIssue3338_UnclosedFenceHidesRest(t *testing.T) {
	// An unclosed fence is still a quote: nothing after it counts.
	text := "relay:\n```\n===AGENTDECK_DONE=== status=ok summary=w done\n"
	if sig, ok := ScanDoneSentinel(text); ok {
		t.Fatalf("line inside an unclosed fence counted: %+v", sig)
	}
}

// The transcript path the Stop hook and the daemon use: the coordinator's
// relaying reply as the last assistant record is conclusive "no done".
func TestIssue3338_TranscriptTailCoordinatorReply(t *testing.T) {
	path := writeScanTranscript(t,
		scanUserLine,
		scanAssistantLine(t, issue3338InlineQuote),
	)
	sig, found, pending := ScanTranscriptTailForDone(path)
	if found || pending {
		t.Fatalf("coordinator relay: found=%v pending=%v sig=%+v, want found=false pending=false", found, pending, sig)
	}
}

// A fence closes only on a line of the same character, at least as long as
// the opener, with nothing but whitespace after it (Markdown's rule). A
// fence-like opener inside the block ("```text", a shorter run, the other
// character) does not close it, so a relayed sentinel after it stays quoted.
func TestIssue3338_FenceClosesOnlyOnAMatchingCloser(t *testing.T) {
	texts := map[string]string{
		"opener with info inside":   "relay:\n```\n```text\n===AGENTDECK_DONE=== status=ok summary=w done\n```\n",
		"shorter run inside":        "relay:\n````\n```\n===AGENTDECK_DONE=== status=ok summary=w done\n````\n",
		"other char inside":         "relay:\n```\n~~~\n===AGENTDECK_DONE=== status=ok summary=w done\n```\n",
		"closer with trailing text": "relay:\n~~~\n~~~ not a closer\n===AGENTDECK_DONE=== status=ok summary=w done\n~~~\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			if sig, ok := ScanDoneSentinel(text); ok {
				t.Fatalf("sentinel inside a still-open fence counted: %+v", sig)
			}
		})
	}
	// A longer closer closes; the session's own line after it counts.
	sig, ok := ScanDoneSentinel("relay:\n```\nquoted\n`````\n===AGENTDECK_DONE=== status=ok summary=own")
	if !ok || sig.Summary != "own" {
		t.Fatalf("own line after a valid longer closer: ok=%v %+v", ok, sig)
	}
}
