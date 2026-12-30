package ui

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestMF1_UnknownTextTellsUserToCheckRemoteSession verifies that unknown
// outcomes (timeout or ambiguous error) for o/Q and x instruct the user to
// check the remote session before sending again.
func TestMF1_UnknownTextTellsUserToCheckRemoteSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		isDraft bool
		res     remotechat.DeliveryResult
	}{
		{"o/Q timeout", false, remotechat.DeliveryResult{State: remotechat.DeliveryUnknown, Err: context.DeadlineExceeded}},
		{"x timeout", true, remotechat.DeliveryResult{State: remotechat.DeliveryUnknown, Err: context.DeadlineExceeded}},
		{"o/Q ambiguous", false, remotechat.DeliveryResult{State: remotechat.DeliveryUnknown, Detail: "cut reply"}},
		{"x ambiguous", true, remotechat.DeliveryResult{State: remotechat.DeliveryUnknown, Detail: "cut reply"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := formatRemoteDeliveryOutcome("box", "worker", tc.isDraft, tc.res)
			if err == nil {
				t.Fatal("expected error for unknown delivery")
			}
			msg := strings.ToLower(err.Error())
			if !strings.Contains(msg, "box") || !strings.Contains(msg, "may or may not have arrived") || !strings.Contains(msg, "remote session") {
				t.Fatalf("unknown wording = %q, want remote name, uncertainty, and advice to check remote session before sending again", err.Error())
			}
		})
	}
}

// TestSendOutput_TruncatesAt500KiBOnUTF8Boundary verifies that truncating
// source output at 500 KiB never splits a multi-byte UTF-8 rune.
func TestSendOutput_TruncatesAt500KiBOnUTF8Boundary(t *testing.T) {
	// Place a 4-byte rune (😀 = f0 9f 98 80) starting at byte maxTransferSize-1
	// so a naive byte slice at maxTransferSize splits it into an invalid byte.
	payload := strings.Repeat("a", maxTransferSize-1) + "😀trailing"

	origFetch := fetchRemoteOutputContent
	origDraft := sendRemoteDraft
	t.Cleanup(func() {
		fetchRemoteOutputContent = origFetch
		sendRemoteDraft = origDraft
	})
	fetchRemoteOutputContent = func(string, string) (string, error) { return payload, nil }

	var gotText string
	sendRemoteDraft = func(_, _, _, text string) error {
		gotText = text
		return nil
	}

	h := NewHome()
	out := h.sendOutputToEndpoint(
		remoteOutputEndpoint("box", &session.RemoteSessionInfo{ID: "r1", Title: "src", Tool: "claude", Status: "running"}),
		remoteOutputEndpoint("lab", &session.RemoteSessionInfo{ID: "r2", Title: "dst", Tool: "claude", Status: "waiting"}),
	)().(sendOutputResultMsg)
	if out.err != nil {
		t.Fatalf("sendOutputToEndpoint error: %v", out.err)
	}
	if !strings.Contains(gotText, "[Truncated at 500KB]") {
		t.Fatalf("expected truncation marker in %d-byte draft", len(gotText))
	}
	if !utf8.ValidString(gotText) {
		t.Fatal("truncated output split a multi-byte UTF-8 character")
	}
}

// TestDeliveredNotConfirmed_ShowsNoticeNotError verifies the review note:
// when `o` exits 0 with delivery=delivered / confirmation=unknown, the footer
// shows a non-error notice ("sent, not confirmed"), not an error.
func TestDeliveredNotConfirmed_ShowsNoticeNotError(t *testing.T) {
	notice, err := formatRemoteDeliveryOutcome("box", "worker", false, remotechat.DeliveryResult{
		State:       remotechat.DeliverySent,
		Unconfirmed: true,
	})
	if err != nil {
		t.Fatalf("expected non-error notice for delivered/unconfirmed, got err=%v", err)
	}
	lower := strings.ToLower(notice)
	if !strings.Contains(lower, "sent") || !strings.Contains(lower, "not confirmed") || !strings.Contains(lower, "box") {
		t.Fatalf("notice = %q, want sent + not confirmed + remote name", notice)
	}
}
