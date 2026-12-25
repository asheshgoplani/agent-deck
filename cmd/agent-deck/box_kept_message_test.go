package main

import (
	"os"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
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
		"dialog":        {"zqround6 please look", deliveryTypedNotSubmitted, []string{dialog}, "opencode"},
		"list":          {atEnd, deliveryTypedNotSubmitted, []string{list}, "opencode"},
		"taken up late": {atEnd, deliveryDelivered, []string{list, list, list, list, sent}, "opencode"},
		"sent":          {atEnd, deliveryDelivered, []string{sent}, "opencode"},
		"kimi, kept":    {"say xqboxfirst", deliveryTypedNotSubmitted, []string{kimiKept}, "kimi"},
	} {
		target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: tc.panes}
		delivery, err := verifyContentArrival(target, tc.message, sendRetryOptions{tool: tc.tool, maxRetries: 3}, sendArrivalBaseline{paneOK: true, statusOK: true}, false)
		if delivery != tc.want || (err != nil) != (tc.want == deliveryTypedNotSubmitted) {
			t.Errorf("%s: %s, %v; want %s", name, delivery, err, tc.want)
		}
	}
}
