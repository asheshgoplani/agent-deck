package main

import (
	"os"
	"testing"
)

// A question that opens between the typed text and its submit key takes the
// input box away, and the key does nothing to it. Screens of agy 1.6.3: in one
// the message went out before the question, in the other nobody can tell.
func TestAntigravityQuestionBeforeTheSubmitKeyIsNotADelivery(t *testing.T) {
	for _, tc := range []struct {
		screen, message, want string
		fails                 bool
	}{
		{"agy-question-sent.txt", "say xj17-end", deliveryDelivered, false},
		{"agy-question-lost.txt", "say xj19-end", deliveryUnverified, true},
	} {
		question, err := os.ReadFile("testdata/" + tc.screen)
		if err != nil {
			t.Fatal(err)
		}
		target := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{"> " + tc.message + "\n? for shortcuts\n", string(question)}}
		delivery, err := verifyContentArrival(target, tc.message, sendRetryOptions{tool: "antigravity", maxRetries: 3}, sendArrivalBaseline{paneOK: true, statusOK: true}, false)
		if delivery != tc.want || (err != nil) != tc.fails {
			t.Errorf("%s: %s, %v; want %s", tc.screen, delivery, err, tc.want)
		}
	}
}
