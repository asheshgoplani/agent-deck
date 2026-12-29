package main

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A dialog that opens at the last moment, or a list of files, can take the
// Enter for itself. The input box then still holds the message, and that is no
// delivery. Screens of OpenCode 1.19.6 and Kimi Code 2.11.0.
func TestAMessageLeftInTheBoxIsNotADelivery(t *testing.T) {
	defer func(d time.Duration) { boxKeptWait = d }(boxKeptWait)
	boxKeptWait = 300 * time.Millisecond
	read := func(name string) string {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	dialog, list, sent := read("opencode-dialog-took-enter.txt"), read("opencode-list-took-enter.txt"), read("opencode-sent.txt")
	kimiKept := read("kimi-kept.txt")
	if send.BoxStillHolds("kimi", read("kimi-sent.txt"), "say xqboxfirst") {
		t.Error("an empty Kimi box is read as holding the message")
	}
	atEnd := "say xqopencodeat xqopencodeEat @notes.txt"
	for name, tc := range map[string]struct {
		message, want string
		panes         []string
		tool          string
	}{
		"dialog":        {"zqround6 please look", deliveryUnverified, []string{dialog}, "opencode"},
		"list":          {atEnd, deliveryUnverified, []string{list}, "opencode"},
		"taken up late": {atEnd, deliveryDelivered, []string{list, list, list, list, sent}, "opencode"},
		"sent":          {atEnd, deliveryDelivered, []string{sent}, "opencode"},
		"kimi, kept":    {"say xqboxfirst", deliveryUnverified, []string{kimiKept}, "kimi"},
	} {
		target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: tc.panes}
		delivery, err := verifyContentArrival(target, tc.message, sendRetryOptions{tool: tc.tool, maxRetries: 3}, sendArrivalBaseline{paneOK: true, statusOK: true}, false)
		if delivery != tc.want || (err != nil) != (tc.want == deliveryUnverified) {
			t.Errorf("%s: %s, %v; want %s", name, delivery, err, tc.want)
		}
	}
}

// boxAfterEnter shows an empty box, then the typed text, and after the Enter.
type boxAfterEnter struct {
	before, typed, after string
	keys                 string
	enters               int
}

func (p *boxAfterEnter) CapturePaneFresh() (string, error) {
	switch {
	case p.enters > 0:
		return p.after, nil
	case p.keys != "":
		return p.typed, nil
	}
	return p.before, nil
}
func (p *boxAfterEnter) GetStatus() (string, error) { return "waiting", nil }
func (p *boxAfterEnter) SendKeysChunked(keys string) error {
	p.keys += keys
	return nil
}
func (p *boxAfterEnter) SendEnter() error { p.enters++; return nil }
func (p *boxAfterEnter) SendCtrlC() error { return nil }
func (p *boxAfterEnter) SendKeysAndEnter(keys string) error {
	p.keys += keys
	return p.SendEnter()
}

func (p *boxAfterEnter) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.keys += keys
	if check != nil {
		if ok, err := check(capture()); !ok {
			return err
		}
	}
	return p.SendEnter()
}

// A program can change the text while it stays in the box: a "\\" at the end and the
// Enter become a new line. That is no delivery, and neither is a piece of the message.
func TestATextTheProgramChangedIsStillInTheBox(t *testing.T) {
	defer func(d time.Duration) { boxKeptWait = d }(boxKeptWait)
	boxKeptWait = 300 * time.Millisecond
	read := func(name string) string {
		b, err := os.ReadFile("../../internal/send/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	pi := tmux.StripANSI(read("questions/pi-80x24-rest.ansi"))
	border := strings.LastIndex(pi, "\n"+strings.Repeat("─", 80))
	row := strings.LastIndex(pi[:border], "\n") + 1 // the one row of the empty box
	var rows sync.WaitGroup                         // each row looks at its own pane for a while, all at once
	defer rows.Wait()
	for tool, tc := range map[string]struct{ screen, text, indent, empty string }{
		"gemini":      {read("input_boxes/gemini-80-rest-text.txt"), "say hello to the list", "   ", read("input_boxes/gemini-80-rest.txt")},
		"copilot":     {read("input_boxes/copilot-80-rest-text.txt"), "say hello to the list", "", read("input_boxes/copilot-80-rest.txt")},
		"kimi":        {read("../../../cmd/agent-deck/testdata/kimi-new-line-kept.txt"), "please note bsl2z ends here", " │   ", read("../../../cmd/agent-deck/testdata/kimi-sent.txt")},
		"antigravity": {read("antigravity-1.6.3/own-text.txt"), "say direct1-end", "", read("antigravity-1.6.3/rest.txt")},
		"pi":          {pi[:row] + "say hello to the list" + pi[border:], "say hello to the list", "", pi},
	} {
		at := strings.LastIndex(tc.screen, tc.text)
		if at < 0 {
			t.Fatalf("%s: the screen does not show the text", tool)
		}
		with := func(text string) string {
			return tc.screen[:at] + text + "\n" + tc.indent + tc.screen[at+len(tc.text):]
		}
		long := "the second half of a longer one"
		for name, row := range map[string]struct {
			message, screen string
			kept            bool
		}{
			"new line":       {tc.text + `\`, with(tc.text), true},
			"short new line": {`ls \`, with("ls"), true},
			"short":          {"ok", tc.screen[:at] + "ok" + tc.screen[at+len(tc.text):], true},
			"short, sent":    {`ls`, tc.empty, false},
			"gone":           {tc.text + `\`, tc.empty, false},
			"a piece":        {"the first half and " + long + ", and its end", with(long), true},
			"other text":     {"please look at the notes", with(tc.text), false},
		} {
			if name == "a piece" && tool == "pi" {
				continue
			}
			rows.Go(func() {
				target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{row.screen}}
				delivery, err := verifyContentArrival(target, row.message, sendRetryOptions{tool: tool, maxRetries: 3}, sendArrivalBaseline{paneOK: true, statusOK: true}, false)
				if delivery != deliveryUnverified || (err != nil) != row.kept {
					t.Errorf("%s, %s: %s, %v; want the error %v", tool, name, delivery, err, row.kept)
				}
				// The same for the default send, --no-wait, and the start of a session.
				for _, noWait := range []bool{false, true} {
					pane := &boxAfterEnter{before: tc.empty, typed: tc.screen[:at] + row.message + tc.screen[at+len(tc.text):], after: row.screen}
					res, err := executeSend(pane, tool, row.message, noWait, sendExecTuning{retry: sendRetryOptions{tool: tool, maxRetries: 3, checkDelay: time.Millisecond}})
					if pane.enters != 1 {
						t.Errorf("%s, %s, no wait %v: %d Enters, %v", tool, name, noWait, pane.enters, err)
					} else if row.kept && (res.delivery != deliveryUnverified || err == nil || !strings.Contains(err.Error(), "Enter was pressed, but the message is not confirmed")) {
						t.Errorf("%s, %s, no wait %v: %s, %v; want the message not confirmed", tool, name, noWait, res.delivery, err)
					} else if !row.kept && err != nil {
						t.Errorf("%s, %s, no wait %v: %v", tool, name, noWait, err)
					}
				}
			})
		}
	}
}

// Claude's text that still stands after the Enter is no delivery, whether its input
// box is on the screen or only the line with the text.
func TestAClaudeTextThatStaysIsNotADelivery(t *testing.T) {
	defer func(d time.Duration) { boxKeptWait = d }(boxKeptWait)
	boxKeptWait = 300 * time.Millisecond
	rule := strings.Repeat("─", 60)
	box := func(text string) string {
		return "⏺ done\n\n" + rule + "\n❯ " + text + "\n" + rule + "\n  ? for shortcuts\n"
	}
	line := func(text string) string { return "⏺ done\n\n❯ " + text + "\n" }
	for _, msg := range []string{`please list the files in x \`, `ls \`, "please list the files"} {
		text := strings.TrimSuffix(msg, `\`)
		for name, tc := range map[string]struct{ before, typed, after string }{
			"line, new line":     {line(""), line(msg), line(text + "\n  ")},
			"line, unchanged":    {line(""), line(msg), line(msg)},
			"line, box after it": {line(""), line(msg), box(text + "\n  ")},
			"box, new line":      {box(""), box(msg), box(text + "\n  ")},
			"box, unchanged":     {box(""), box(msg), box(msg)},
		} {
			for _, noWait := range []bool{false, true} {
				pane := &boxAfterEnter{before: tc.before, typed: tc.typed, after: tc.after}
				retry := defaultSendOptions()
				if noWait {
					retry = noWaitSendOptions()
				}
				retry.tool, retry.checkDelay = "claude", time.Millisecond
				tun := sendExecTuning{retry: retry}
				res, err := executeSend(pane, "claude", msg, noWait, tun)
				if pane.enters != 1 || err == nil || res.delivery != deliveryUnverified {
					t.Errorf("%q, %s, no wait %v: %d Enters, %s, %v; want one Enter and the message not confirmed", msg, name, noWait, pane.enters, res.delivery, err)
				}
			}
		}
	}
}

// unreadBefore is boxAfterEnter whose screen could not be read before the message,
// and, with after "", neither after its Enter.
type unreadBefore struct{ boxAfterEnter }

func (p *unreadBefore) CapturePaneFresh() (string, error) {
	if p.enters > 0 && p.after == "" {
		return "", errors.New("no screen")
	}
	return p.boxAfterEnter.CapturePaneFresh()
}

// Without a screen from before the message the box is looked at all the same: a text
// that stands there, or a screen nobody can read, is no delivery.
func TestAMessageWithoutAScreenBeforeIt(t *testing.T) {
	defer func(d time.Duration) { boxKeptWait = d }(boxKeptWait)
	boxKeptWait = 300 * time.Millisecond
	read := func(name string) string {
		b, err := os.ReadFile("../../internal/send/testdata/input_boxes/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const message = "say hello to the list"
	for _, tool := range []string{"gemini", "copilot"} {
		rest, typed := read(tool+"-80-rest.txt"), read(tool+"-80-rest-text.txt")
		for name, tc := range map[string]struct {
			after, want string
			fails       bool
		}{
			"it stands there":  {typed, deliveryUnverified, true},
			"no screen at all": {"", deliveryUnverified, true},
			"it is gone":       {rest, deliveryDelivered, false},
		} {
			pane := &unreadBefore{boxAfterEnter{before: rest, typed: typed, after: tc.after}}
			target := session.GatedPane(pane, tool)
			if err := target.SendKeysAndEnter(message); err != nil || pane.enters != 1 {
				t.Fatalf("%s, %s: %d Enters, %v", tool, name, pane.enters, err)
			}
			delivery, err := verifyContentArrival(target, message, sendRetryOptions{tool: tool, maxRetries: 3}, sendArrivalBaseline{statusOK: true}, false)
			if delivery != tc.want || (err != nil) != tc.fails || err != nil && !strings.Contains(err.Error(), "Enter was pressed, but the message is not confirmed") {
				t.Errorf("%s, %s: %s, %v; want %s", tool, name, delivery, err, tc.want)
			}
		}
	}
}
