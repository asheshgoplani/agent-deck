package main

// Issue #3338, part 2: a session that reports to nobody could only be watched
// through its pane, and on the alternate screen a done line that scrolled off
// was lost. `session wait`, `session show --json` read the completion ledger
// the daemon writes for every session instead.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// fakeWaitClock drives runSessionWait without real time.
type fakeWaitClock struct{ t time.Time }

func (c *fakeWaitClock) now() time.Time        { return c.t }
func (c *fakeWaitClock) sleep(d time.Duration) { c.t = c.t.Add(d) }
func waitAt(base time.Time, s int) time.Time   { return base.Add(time.Duration(s) * time.Second) }
func runningState(title string) waitState {
	return waitState{Exists: true, Title: title, Status: "running"}
}
func doneState(title, status string, at time.Time) waitState {
	return waitState{Exists: true, Title: title, Status: "waiting", HasDone: true,
		Done: sessionDone{Status: status, Summary: title + " summary", At: at, Latest: at}}
}

// scriptedProbe returns, per poll, the states the step function gives for the
// clock's current time.
func scriptedProbe(c *fakeWaitClock, step func(now time.Time) map[string]waitState) func([]string) (map[string]waitState, error) {
	return func(ids []string) (map[string]waitState, error) { return step(c.now()), nil }
}

func TestIssue3338_WaitOutcomes(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	targets := []waitTarget{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}}
	cases := []struct {
		name     string
		since    time.Time
		step     func(now time.Time) map[string]waitState
		wantCode int
		wantOut  []string
	}{
		{
			name:  "both finish ok, one later",
			since: base,
			step: func(now time.Time) map[string]waitState {
				m := map[string]waitState{"a": doneState("A", "ok", waitAt(base, 1)), "b": runningState("B")}
				if now.After(waitAt(base, 10)) {
					m["b"] = doneState("B", "ok", waitAt(base, 11))
				}
				return m
			},
			wantCode: waitExitOK,
			wantOut:  []string{`"event":"done","id":"a"`, `"event":"done","id":"b"`},
		},
		{
			name:  "a completion before --since does not count",
			since: base,
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"a": doneState("A", "ok", waitAt(base, -60)), "b": doneState("B", "ok", waitAt(base, 1))}
			},
			wantCode: waitExitTimeout,
			wantOut:  []string{`"event":"timeout","pending":["a"]`},
		},
		{
			name:  "--since any takes the recorded completion",
			since: time.Time{},
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"a": doneState("A", "ok", waitAt(base, -60)), "b": doneState("B", "ok", waitAt(base, 1))}
			},
			wantCode: waitExitOK,
		},
		{
			name:  "a status=fail done",
			since: base,
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"a": doneState("A", "fail", waitAt(base, 1)), "b": doneState("B", "ok", waitAt(base, 1))}
			},
			wantCode: waitExitFailed,
			wantOut:  []string{`"done_status":"fail"`},
		},
		{
			name:  "a session errors without a done",
			since: base,
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"a": {Exists: true, Title: "A", Status: "error"}, "b": doneState("B", "ok", waitAt(base, 1))}
			},
			wantCode: waitExitEnded,
			wantOut:  []string{`"event":"ended","id":"a","title":"A","status":"error"`},
		},
		{
			name:  "a session is removed",
			since: base,
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"b": doneState("B", "ok", waitAt(base, 1))}
			},
			wantCode: waitExitEnded,
			wantOut:  []string{`"event":"removed","id":"a"`},
		},
		{
			name:  "a one-poll error that recovers is not an end",
			since: base,
			step: func(now time.Time) map[string]waitState {
				m := map[string]waitState{"a": runningState("A"), "b": doneState("B", "ok", waitAt(base, 1))}
				if now.Before(waitAt(base, 3)) {
					m["a"] = waitState{Exists: true, Title: "A", Status: "error"}
				}
				if now.After(waitAt(base, 20)) {
					m["a"] = doneState("A", "ok", waitAt(base, 21))
				}
				return m
			},
			wantCode: waitExitOK,
		},
		{
			name:  "a worker that exits before its ledger entry lands is done, not ended",
			since: base,
			step: func(now time.Time) map[string]waitState {
				m := map[string]waitState{"a": {Exists: true, Title: "A", Status: "stopped"}, "b": doneState("B", "ok", waitAt(base, 1))}
				if now.After(waitAt(base, 5)) {
					m["a"] = waitState{Exists: true, Title: "A", Status: "stopped", HasDone: true,
						Done: sessionDone{Status: "ok", At: waitAt(base, 1), Latest: waitAt(base, 1)}}
				}
				return m
			},
			wantCode: waitExitOK,
		},
		{
			name:  "a completion stamped in the second the wait started counts",
			since: base,
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"a": doneState("A", "ok", base), "b": doneState("B", "ok", base)}
			},
			wantCode: waitExitOK,
		},
		{
			name:  "a repeated identical done line after --since counts",
			since: base,
			step: func(now time.Time) map[string]waitState {
				old := doneState("A", "ok", waitAt(base, -600))
				old.Done.Latest = waitAt(base, 4)
				return map[string]waitState{"a": old, "b": doneState("B", "ok", waitAt(base, 1))}
			},
			wantCode: waitExitOK,
		},
		{
			name:  "nothing finishes: timeout names both",
			since: base,
			step: func(now time.Time) map[string]waitState {
				return map[string]waitState{"a": runningState("A"), "b": runningState("B")}
			},
			wantCode: waitExitTimeout,
			wantOut:  []string{`"pending":["a","b"]`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeWaitClock{t: base}
			var out bytes.Buffer
			code := runSessionWait(targets, tc.since, time.Minute, 2*time.Second,
				waitDeps{probe: scriptedProbe(clock, tc.step), now: clock.now, sleep: clock.sleep}, true, &out)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d\n%s", code, tc.wantCode, out.String())
			}
			for _, w := range tc.wantOut {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output lacks %s:\n%s", w, out.String())
				}
			}
		})
	}
}

// Text mode prints what a session wrote (title, summary) without the control
// characters that could drive the reader's terminal or forge output lines.
// done_at is the first completion time, as in session show.
func TestIssue3338_WaitTextOutputIsTerminalSafe(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	clock := &fakeWaitClock{t: base}
	st := waitState{Exists: true, Title: "w\x1b]0;pwned\x07", Status: "waiting", HasDone: true,
		Done: sessionDone{Status: "ok", Summary: "fine\x1b[2J\ndone c (x): ok - forged", At: waitAt(base, -60), Latest: waitAt(base, 5)}}
	probe := func([]string) (map[string]waitState, error) { return map[string]waitState{"a": st}, nil }
	var out bytes.Buffer
	if code := runSessionWait([]waitTarget{{ID: "a", Title: "w"}}, base, time.Minute, time.Second,
		waitDeps{probe: probe, now: clock.now, sleep: clock.sleep}, false, &out); code != waitExitOK {
		t.Fatalf("exit %d: %q", code, out.String())
	}
	if strings.ContainsAny(out.String(), "\x1b\x07") || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("control characters reached the terminal: %q", out.String())
	}
	out.Reset()
	runSessionWait([]waitTarget{{ID: "a", Title: "w"}}, base, time.Minute, time.Second,
		waitDeps{probe: probe, now: clock.now, sleep: clock.sleep}, true, &out)
	if !strings.Contains(out.String(), `"done_at":"`+waitAt(base, -60).Format(time.RFC3339)+`"`) {
		t.Fatalf("done_at is not the first completion time: %s", out.String())
	}
}

func TestIssue3338_WaitSinceParse(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if got, err := parseWaitSince("now", now.Add(700*time.Millisecond)); err != nil || !got.Equal(now) {
		t.Fatalf("now: %v %v", got, err)
	}
	if got, err := parseWaitSince("any", now); err != nil || !got.IsZero() {
		t.Fatalf("any: %v %v", got, err)
	}
	if got, err := parseWaitSince("2026-11-30T09:00:00Z", now); err != nil || !got.Equal(now.Add(-time.Hour)) {
		t.Fatalf("rfc3339: %v %v", got, err)
	}
	if _, err := parseWaitSince("yesterday", now); err == nil {
		t.Fatal("a bad --since was accepted")
	}
}

// The ledger is host-wide: an entry of another profile, or with none, is not
// this session's completion (fail closed, as #2539's export).
func TestIssue3338_LedgerDoneScopedToProfile(t *testing.T) {
	drainTestHome(t)
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	for _, e := range []session.CompletionLedgerEntry{
		{ChildID: "own", Profile: "A", Status: "ok", Summary: "mine", FinishedAt: at},
		{ChildID: "other", Profile: "B", Status: "ok", Summary: "theirs", FinishedAt: at},
		{ChildID: "blank", Profile: "", Status: "ok", Summary: "nobody's", FinishedAt: at},
	} {
		if err := session.WriteLedgerEntry(e); err != nil {
			t.Fatal(err)
		}
	}
	d, ok := ledgerDone("A", "own")
	if !ok || d.Status != "ok" || d.Summary != "mine" || !d.At.Equal(at) {
		t.Fatalf("own entry: ok=%v %+v", ok, d)
	}
	for _, id := range []string{"other", "blank", "missing"} {
		if d, ok := ledgerDone("A", id); ok {
			t.Errorf("%s: read as profile A's completion: %+v", id, d)
		}
	}
	// A later identical done line is counted as a repeat, not re-recorded:
	// Latest carries its time, done_at keeps the first.
	if err := session.WriteLedgerEntry(session.CompletionLedgerEntry{ChildID: "own", Profile: "A", Status: "ok", Summary: "mine",
		FinishedAt: at, Repeats: 1, LastRepeatAt: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if d, _ := ledgerDone("A", "own"); !d.At.Equal(at) || !d.Latest.Equal(at.Add(time.Hour)) {
		t.Fatalf("repeat: At=%v Latest=%v", d.At, d.Latest)
	}
	m := map[string]interface{}{}
	if _, ok := addDoneJSON(m, "A", "own"); !ok || m["done_status"] != "ok" || m["done_summary"] != "mine" || m["done_at"] != at.Format(time.RFC3339) {
		t.Fatalf("addDoneJSON: %v", m)
	}
}

// The kickoff names both statuses as a placeholder, so neither the parser nor
// a text watch for status=(ok|fail) mistakes the instruction for a done line.
func TestIssue3338_KickoffInstructionIsNotASentinel(t *testing.T) {
	if sig, ok := session.ScanDoneSentinel(assertDoneInstruction); ok {
		t.Fatalf("the kickoff instruction parses as a done line: %+v", sig)
	}
	if regexp.MustCompile(`status=(ok|fail)\b`).MatchString(assertDoneInstruction) {
		t.Fatalf("the kickoff carries a literal status a text watch matches:\n%s", assertDoneInstruction)
	}
}

// End to end through the binary: a --no-parent session, its completion in the
// ledger, read by `session show --json` and `session wait`.
func TestIssue3338_ShowAndWaitThroughBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	project := t.TempDir()
	out, stderr, code := runAgentDeck(t, home, "add", "-c", "claude", "--no-parent", "--json", "-t", "lone", project)
	if code != 0 {
		t.Fatalf("add: %d %s %s", code, out, stderr)
	}
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &added); err != nil || added.ID == "" {
		t.Fatalf("add response: %v %s", err, out)
	}

	show := func() map[string]any {
		t.Helper()
		out, stderr, code := runAgentDeck(t, home, "session", "show", added.ID, "--json")
		if code != 0 {
			t.Fatalf("show: %d %s %s", code, out, stderr)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("show json: %v %s", err, out)
		}
		return m
	}
	before := show()
	if _, has := before["done_status"]; has {
		t.Fatalf("done_status before any completion: %v", before["done_status"])
	}

	// The binary resolves the profile the same way list does; write the entry
	// for that profile into the binary's runtime dir.
	listOut, _, _ := runAgentDeck(t, home, "list", "--json")
	var rows []struct {
		ID      string `json:"id"`
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal([]byte(listOut), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("list: %v %s", err, listOut)
	}
	ledgerDir := filepath.Join(home, ".agent-deck", "runtime", "completion-ledger")
	if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-30 * time.Second).UTC().Truncate(time.Second)
	entry, _ := json.Marshal(session.CompletionLedgerEntry{
		ChildID: added.ID, Profile: rows[0].Profile, Title: "lone",
		Status: "ok", Summary: "probe worker done", FinishedAt: at,
	})
	if err := os.WriteFile(filepath.Join(ledgerDir, added.ID+".json"), entry, 0o600); err != nil {
		t.Fatal(err)
	}

	after := show()
	if after["done_status"] != "ok" || after["done_summary"] != "probe worker done" || after["done_at"] != at.Format(time.RFC3339) {
		t.Fatalf("show after the completion: done_status=%v done_summary=%v done_at=%v",
			after["done_status"], after["done_summary"], after["done_at"])
	}

	// The completion predates --since now: the wait times out (exit 6) ...
	out, stderr, code = runAgentDeck(t, home, "session", "wait", added.ID, "--timeout", "1s", "--interval", "200ms", "--json")
	if code != waitExitTimeout || !strings.Contains(out, `"event":"timeout"`) {
		t.Fatalf("wait --since now: exit %d\n%s\n%s", code, out, stderr)
	}
	// ... and an earlier --since returns it at once (exit 0).
	since := at.Add(-time.Minute).Format(time.RFC3339)
	out, stderr, code = runAgentDeck(t, home, "session", "wait", "lone", "--since", since, "--timeout", "10s", "--json")
	if code != waitExitOK || !strings.Contains(out, `"done_summary":"probe worker done"`) {
		t.Fatalf("wait --since %s: exit %d\n%s\n%s", since, code, out, stderr)
	}
	// An unknown session is exit 2, as everywhere in the CLI.
	if _, _, code = runAgentDeck(t, home, "session", "wait", "no-such-session", "--timeout", "1s"); code != 2 {
		t.Fatalf("unknown session: exit %d, want 2", code)
	}
}
