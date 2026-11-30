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

// run-task runs one-shot workers verbatim, some with JSON output (claude -p
// --output-format json|stream-json, codex exec --json). Their done line sits
// inside a JSON string, so it starts its own line only once the string is
// decoded. The old anywhere-match caught it (with a trailing `"}` in the
// summary); the own-line rule must not lose it.
func TestIssue3338_TaskWorkerJSONOutputSentinel(t *testing.T) {
	cases := map[string]string{
		"claude -p json":        `{"type":"result","subtype":"success","is_error":false,"result":"All tests pass.\n===AGENTDECK_DONE=== status=fail summary=lint still red","session_id":"x"}`,
		"claude -p stream-json": `{"type":"system","subtype":"init"}` + "\n" + `{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}` + "\n" + `{"type":"result","result":"done\n===AGENTDECK_DONE=== status=fail summary=lint still red"}`,
		"codex exec --json":     `{"type":"item.completed","item":{"type":"agent_message","text":"===AGENTDECK_DONE=== status=fail summary=lint still red"}}`,
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			rec := deriveCompletion("c", "p", "t", out, 0)
			if rec.Status != "fail" || rec.Summary != "lint still red" {
				t.Fatalf("got status=%q summary=%q, want the worker's own fail sentinel", rec.Status, rec.Summary)
			}
		})
	}
	// A relayed record inside a JSON string is still a quote.
	quoted := `{"type":"result","result":"record received: ` + "`===AGENTDECK_DONE=== status=fail summary=w`" + `"}`
	if rec := deriveCompletion("c", "p", "t", quoted, 0); rec.Status != "ok" || rec.Summary != "" {
		t.Fatalf("quoted record in JSON output counted: status=%q summary=%q", rec.Status, rec.Summary)
	}
}

// A line that starts with an inline code span ("```x``` ...") is not a
// fence opener (Markdown: a backtick fence's info string has no backtick), so
// it does not hide the session's own done line after it.
func TestIssue3338_InlineTripleBackticksAreNotAFence(t *testing.T) {
	sig, ok := ScanDoneSentinel("```go test``` passed\n===AGENTDECK_DONE=== status=ok summary=own")
	if !ok || sig.Summary != "own" {
		t.Fatalf("own line after an inline code span: ok=%v %+v", ok, sig)
	}
}

// Markdown lets a closing fence be indented by at most three spaces more
// than its opener; a fence-like line indented further is block content, so
// a relayed sentinel after it stays quoted.
func TestIssue3338_DeeplyIndentedFenceLineDoesNotClose(t *testing.T) {
	for name, text := range map[string]string{
		"four spaces":  "relay:\n~~~\n    ~~~\n===AGENTDECK_DONE=== status=ok summary=w done\n~~~\n",
		"tab":          "relay:\n```\n\t```\n===AGENTDECK_DONE=== status=ok summary=w done\n```\n",
		"list nesting": "- relay:\n  ```\n         ```\n  ===AGENTDECK_DONE=== status=ok summary=w done\n  ```\n",
	} {
		t.Run(name, func(t *testing.T) {
			if sig, ok := ScanDoneSentinel(text); ok {
				t.Fatalf("sentinel after an over-indented fence line counted: %+v", sig)
			}
		})
	}
	// Up to three spaces more than the opener still closes.
	sig, ok := ScanDoneSentinel("relay:\n```\nquoted\n   ```\n===AGENTDECK_DONE=== status=ok summary=own")
	if !ok || sig.Summary != "own" {
		t.Fatalf("own line after a closer indented three spaces: ok=%v %+v", ok, sig)
	}
}

// Only the worker's own text in JSON output counts: a tool result (a child's
// output it read) or a reasoning item quoting the kickoff is not its done.
func TestIssue3338_TaskWorkerJSONOnlyOwnText(t *testing.T) {
	cases := map[string]string{
		"claude stream-json tool_result": `{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"===AGENTDECK_DONE=== status=ok summary=child done"}]}]}}`,
		"codex reasoning":                `{"type":"item.completed","item":{"type":"reasoning","text":"===AGENTDECK_DONE=== status=ok summary=<what you accomplished, one line>"}}`,
		"codex command output":           `{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"===AGENTDECK_DONE=== status=ok summary=child done"}}`,
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			if rec := deriveCompletion("c", "p", "t", out, 1); rec.Status != "fail" || rec.Summary != "" {
				t.Fatalf("got status=%q summary=%q, want the exit-code fallback (fail)", rec.Status, rec.Summary)
			}
		})
	}
	// The assistant's own text block in stream-json does count.
	own := `{"type":"assistant","message":{"content":[{"type":"text","text":"done\n===AGENTDECK_DONE=== status=ok summary=own"}]}}`
	if rec := deriveCompletion("c", "p", "t", own, 1); rec.Status != "ok" || rec.Summary != "own" {
		t.Fatalf("assistant text: status=%q summary=%q", rec.Status, rec.Summary)
	}
	// Older codex exec --json: {"msg":{"type":"agent_message","message":...}}.
	old := `{"id":"1","msg":{"type":"agent_message","message":"===AGENTDECK_DONE=== status=ok summary=own"}}`
	if rec := deriveCompletion("c", "p", "t", old, 1); rec.Status != "ok" || rec.Summary != "own" {
		t.Fatalf("older codex agent_message: status=%q summary=%q", rec.Status, rec.Summary)
	}
}
