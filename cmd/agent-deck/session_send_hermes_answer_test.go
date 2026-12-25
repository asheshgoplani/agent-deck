package main

import (
	"os"
	"strings"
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
}

func (h *hermesScreen) CapturePaneFresh() (string, error) {
	switch {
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
	h.enter = true
	return nil
}

// What a send to Hermes says when the conversation shows nothing of the
// message: it arrived if the box held it and is empty now, and it was not
// submitted if the box holds it still. Screens of Hermes 0.21.7.
func TestHermesSendAnswer(t *testing.T) {
	defer func(d time.Duration) { boxKeptWait = d }(boxKeptWait)
	boxKeptWait = 300 * time.Millisecond
	raw, err := os.ReadFile("../../internal/send/testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	at := strings.LastIndex(rest, "❯")
	const message = "please run the tests"
	typed := rest[:at] + "❯ " + message + rest[at+strings.Index(rest[at:], "\n"):]
	for name, tc := range map[string]struct {
		after, want string
		fails       bool
	}{
		"box empty again": {rest, deliveryDelivered, false},
		"still in it":     {typed, deliveryTypedNotSubmitted, true},
		"line break":      {strings.Replace(typed, message+"\n", message+"\n  \n", 1), deliveryTypedNotSubmitted, true},
	} {
		pane := &hermesScreen{rest: rest, typed: typed, after: tc.after}
		pane.statuses = []string{"waiting"}
		res, err := executeSend(pane, "hermes", message, true, testGuardTuning(sendRetryOptions{maxRetries: 3, checkDelay: time.Millisecond}))
		if !pane.enter || res.delivery != tc.want || (err != nil) != tc.fails {
			t.Errorf("%s: Enter %v, delivery %q, error %v; want %q", name, pane.enter, res.delivery, err, tc.want)
		}
	}
}
