package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A queued message whose text stands in the input box without an Enter fails, with
// the reason, for a program without a transcript: nothing would settle it later. With
// a transcript, or once the Enter went out, the record stays open.
func TestQueuedMessageTypedNotSubmitted(t *testing.T) {
	for _, tc := range []struct{ tool, delivery, state string }{
		{"crush", deliveryTypedNotSubmitted, sendqueue.StateFailed},
		{"crush", deliveryUnverified, sendqueue.StateTyped},
		{"claude", deliveryTypedNotSubmitted, sendqueue.StateTyped},
	} {
		rec := &sendqueue.Record{SendID: "01D", State: sendqueue.StateTyping, Tool: tc.tool}
		set := func(f func(*sendqueue.Record)) error { f(rec); return nil }
		applyChildResult(rec, map[string]interface{}{"success": false, "delivery": tc.delivery, "error": "why"}, 1, true, set)
		if rec.State != tc.state || rec.State == sendqueue.StateFailed && rec.Reason != "typed, not submitted: why" {
			t.Errorf("%s, %s: %s (%s), want %s", tc.tool, tc.delivery, rec.State, rec.Reason, tc.state)
		}
	}
}

// The notice of a failed queued send calls resending safe only when nothing was
// typed. It goes by what the attempt answered, not by the words of the reason.
func TestFailedQueuedSendSaysWhetherResendingIsSafe(t *testing.T) {
	const safe, careful = "Nothing was typed, so resending is safe.",
		"The text may still be in the input box: look at the session before you send it again."
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "20ms")
	f := newRetryFixture(t, "_test_send_resend_advice")
	for name, tc := range map[string]struct {
		evidence      map[string]interface{} // the answer of the last attempt; nil: none
		attempts      int
		reason, state string
		want          string // in the sender's inbox; "": no notice
	}{
		"typed, not submitted": {map[string]interface{}{"delivery": deliveryTypedNotSubmitted, "error": "why"}, 1, "", sendqueue.StateFailed, careful},
		"typed, and a reason that says otherwise": {map[string]interface{}{"delivery": deliveryTypedNotSubmitted, "composer_residue": "left",
			"error": "Nothing was typed"}, 1, "", sendqueue.StateFailed, careful},
		"refused for good before typing": {map[string]interface{}{"delivery": deliveryComposerBlocked, "final": true, "error": "status row off"}, 1, "", sendqueue.StateFailed, safe},
		"budget spent on refusals": {map[string]interface{}{"delivery": deliveryComposerBlocked, "composer_residue": "none", "error": "why"}, 7,
			"not delivered", sendqueue.StateFailed, safe},
		"a question open all the time":   {map[string]interface{}{"delivery": deliveryMenuOpen, "composer_residue": "none", "error": "why"}, 7, "not delivered", sendqueue.StateFailed, safe},
		"never tried":                    {nil, 0, "target not running", sendqueue.StateFailed, safe},
		"tried, no answer kept":          {nil, 2, "not delivered", sendqueue.StateFailed, careful},
		"an answer that does not say":    {map[string]interface{}{"delivery": deliveryNoEvidence, "error": "why"}, 1, "not delivered", sendqueue.StateFailed, careful},
		"the worker died while it typed": {nil, 1, "", sendqueue.StateUncertain, ""},
	} {
		rec := f.queue(t, time.Hour, f.senderID)
		rec.Tool, rec.Attempts, rec.State = "crush", tc.attempts, sendqueue.StateTyping
		if tc.reason != "" {
			rec.State, rec.Reason, rec.DeliveryEvidence = tc.state, tc.reason, tc.evidence
		} else {
			set := func(fn func(*sendqueue.Record)) error { fn(rec); return nil }
			if tc.evidence != nil {
				tc.evidence["success"] = false
			}
			applyChildResult(rec, tc.evidence, 1, tc.evidence != nil, set)
		}
		if rec.State != tc.state {
			t.Errorf("%s: state %s, want %s", name, rec.State, tc.state)
		}
		finishQueuedSend(f.profile, rec, true)
		inbox, err := session.ReadInboxEvents(f.senderID)
		if err != nil {
			t.Fatal(err)
		}
		text := ""
		for _, e := range inbox {
			if strings.Contains(e.Text, rec.SendID) {
				text = e.Text
			}
		}
		for _, sentence := range []string{safe, careful} {
			if strings.Contains(text, ". "+sentence+" It began: ") != (sentence == tc.want) {
				t.Errorf("%s: %q, want %q", name, text, tc.want)
			}
		}
	}
}

// launch and session start end well when only their message is open; --json says so.
func TestMessageWarningJSON(t *testing.T) {
	for warning, want := range map[string]interface{}{
		"":                       nil,
		"started with /bin/bash": nil,
		launchPromptNotConfirmed: deliveryUnverified,
		"warning: launch prompt not submitted: no Enter was pressed for it.":                    deliveryTypedNotSubmitted,
		"first message not submitted: the input box holds it and no Enter was pressed.":         deliveryTypedNotSubmitted,
		"first message: Enter was pressed, but the message is not confirmed: still in the box.": deliveryUnverified,
	} {
		data := map[string]interface{}{}
		confirmed := addMessageWarningJSON(data, warning)
		if data["message_delivery"] != want || confirmed != (want == nil) || (data["warning"] != nil) != (warning != "") {
			t.Errorf("%q: confirmed %v, %v; want %v", warning, confirmed, data, want)
		}
	}
}

// A type around the gate that embeds it as an interface loses InputGate, and with it
// the answer after an Enter. Each one has to pass it on.
func TestWrappersPassTheInputGateOn(t *testing.T) {
	gate := send.Gated(&askingPane{}, "claude")
	if inputGateOf(&promptGuardTarget{sendRetryTarget: gate}) != gate || inputGateOf(&promptGuardTarget{}) != nil {
		t.Error("promptGuardTarget does not pass its gate on")
	}
	embeds := regexp.MustCompile(`(?m)^type (\w+) struct \{\n(?:[^}]*\n)?\s*(?:sendRetryTarget|send\.(?:TypedSender|EnterPresser|ComposerGuardTarget))\n`)
	found := 0
	for _, dir := range []string{".", "../../internal/session", "../../internal/ui", "../../internal/web", "../../internal/send"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		all := ""
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			all += string(b)
		}
		for _, m := range embeds.FindAllStringSubmatch(all, -1) {
			found++
			if !regexp.MustCompile(`func \(\w+ \*?` + m[1] + `\) InputGate\(\)`).MatchString(all) {
				t.Errorf("%s: %s embeds a send target and has no InputGate", dir, m[1])
			}
		}
	}
	if found == 0 {
		t.Error("promptGuardTarget not found: the search is out of date")
	}
}

// Such a message is never typed again, also when a person submits it by hand
// before the next one goes out.
func TestQueuedMessageSubmittedByHand(t *testing.T) {
	parallelSubprocessTest(t)
	skipIfNoTmuxBinaryCLI(t)
	home, lab := t.TempDir(), t.TempDir()
	bin, project := filepath.Join(home, "bin"), filepath.Join(home, "proj")
	// Somebody writes before the message ahead of its Enter.
	standIn := strings.Replace(hermesStandIn, "*) buf=$buf$c ;;", "*) buf=$buf$c; case $buf in please*zq7) buf=\"mine $buf\" ;; esac ;;", 1)
	if standIn == hermesStandIn {
		t.Fatal("the stand-in has changed")
	}
	for _, dir := range []string{bin, project} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "hermes"), []byte(standIn), 0o755); err != nil {
		t.Fatal(err)
	}
	sockets, err := os.MkdirTemp("/tmp", "ht")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	extra := []string{
		"TMUX_TMPDIR=" + sockets,
		"AGENTDECK_SEND_WORKER_POLL=200ms", "AGENTDECK_SEND_RETRY_BACKOFF_MAX=500ms", "AGENTDECK_SEND_LAND_WINDOW=1s",
		"HERMES_STAND_IN=" + lab, "PATH=" + bin + ":" + os.Getenv("PATH"),
	}
	must := func(args ...string) string {
		t.Helper()
		stdout, stderr, code := runAgentDeckEnv(t, home, "", extra, args...)
		if code != 0 {
			t.Fatalf("%v: %d %s %s", args, code, stdout, stderr)
		}
		return stdout
	}
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(must("add", "-t", "h", "-c", "hermes", "--no-parent", "--json", project)), &added); err != nil {
		t.Fatal(err)
	}
	must("session", "start", added.ID)
	t.Cleanup(func() { _, _, _ = runAgentDeckEnv(t, home, "", extra, "session", "stop", added.ID) })
	time.Sleep(time.Second)

	queue := func(text string) (state func() string) {
		t.Helper()
		var rec sendRecordJSON
		if err := json.Unmarshal([]byte(must("session", "send", "--queue", "--json", added.ID, text)), &rec); err != nil {
			t.Fatal(err)
		}
		return func() string {
			out, _, _ := runAgentDeckEnv(t, home, "", extra, "session", "send-status", rec.SendID, "--json")
			return out
		}
	}
	first := queue("please look zq7")
	for end := time.Now().Add(60 * time.Second); !strings.Contains(first(), "typed, not submitted"); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the record did not end: %s", first())
		}
	}
	if !strings.Contains(first(), `"failed"`) {
		t.Errorf("record: %s", first())
	}
	if b, _ := os.ReadFile(filepath.Join(lab, "got")); len(b) != 0 {
		t.Fatalf("submitted with somebody's text: %q", b)
	}
	tmux := func(args ...string) string {
		cmd := exec.Command("tmux", args...)
		cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+sockets, "TMUX=", "TMUX_PANE=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tmux("send-keys", "-t", tmux("list-panes", "-a", "-F", "#{pane_id}"), "Enter")
	time.Sleep(500 * time.Millisecond)
	queue("second one")
	want := "mine please look zq7\nsecond one\n"
	got := func() string { b, _ := os.ReadFile(filepath.Join(lab, "got")); return string(b) }
	issue2530WaitFor(t, 20*time.Second, "the second message", func() bool { return strings.Contains(got(), "second one") })
	time.Sleep(2 * time.Second)
	if got() != want {
		t.Errorf("got %q, want %q", got(), want)
	}
}
