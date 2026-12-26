package main

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// hermesScreen is a Hermes at rest: it shows typed once the text is in its box
// and after once the Enter came.
type hermesScreen struct {
	mockSendRetryTarget
	rest, typed, after string
	text, enter        bool
	last               string    // the screen some time after the Enter, "" for the same
	since              time.Time // the Enter
}

func (h *hermesScreen) CapturePaneFresh() (string, error) {
	switch {
	case h.enter && h.last != "" && time.Since(h.since) > 600*time.Millisecond:
		return h.last, nil
	case h.enter:
		return h.after, nil
	case h.text:
		return h.typed, nil
	}
	return h.rest, nil
}

func (h *hermesScreen) SendKeysAndEnterChecked(_ string, capture func() (string, error), check tmux.PostPasteCheck) error {
	h.text = true
	pane, captureErr := capture()
	if ok, err := check(pane, captureErr); !ok {
		return err
	}
	h.enter, h.since = true, time.Now()
	return nil
}

// What a send to Hermes says when the conversation shows nothing of the
// message: it arrived if the box held it and is empty now, and it was not
// submitted if the box holds it still. A screen without the box says neither:
// one that stays leaves the message unverified. Screens of Hermes 0.21.7.
func TestHermesSendAnswer(t *testing.T) {
	defer func(a, b time.Duration) { boxKeptWait, boxUnsureWait = a, b }(boxKeptWait, boxUnsureWait)
	boxKeptWait, boxUnsureWait = 300*time.Millisecond, 1200*time.Millisecond
	raw, err := os.ReadFile("../../internal/send/testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	at := strings.LastIndex(rest, "❯")
	const message = "please run the tests"
	typed := rest[:at] + "❯ " + message + rest[at+strings.Index(rest[at:], "\n"):]
	// What stands there while Hermes draws its screen anew.
	redraw := "────────────────\n● an earlier message\n────────────────\n\n  ┊ preparing terminal…\n"
	noLines := "Welcome to Hermes Agent!\n\n❯ " + message + "\n"
	var rows sync.WaitGroup // each row looks at its own pane for a while, all at once
	defer rows.Wait()
	for name, tc := range map[string]struct {
		after, last, want string
		fails             bool
	}{
		"box empty again":             {rest, "", deliveryDelivered, false},
		"still in it":                 {typed, "", deliveryUnverified, true},
		"line break":                  {strings.Replace(typed, message+"\n", message+"\n  \n", 1), "", deliveryUnverified, true},
		"no box, then empty":          {redraw, rest, deliveryDelivered, false},
		"no box, then still in it":    {redraw, typed, deliveryUnverified, true},
		"no box for good":             {redraw, "", deliveryUnverified, false},
		"text, no lines, then empty":  {noLines, rest, deliverySubmitted, false},
		"text and no lines, for good": {noLines, "", deliveryUnverified, false},
		"text, no lines, still in it": {noLines, typed, deliveryUnverified, true},
	} {
		rows.Go(func() {
			pane := &hermesScreen{rest: rest, typed: typed, after: tc.after, last: tc.last}
			pane.statuses = []string{"waiting"}
			res, err := executeSend(pane, "hermes", message, true, testGuardTuning(sendRetryOptions{maxRetries: 3, checkDelay: time.Millisecond}))
			if !pane.enter || res.delivery != tc.want || (err != nil) != tc.fails {
				t.Errorf("%s: Enter %v, delivery %q, error %v; want %q", name, pane.enter, res.delivery, err, tc.want)
			}
		})
	}
}
