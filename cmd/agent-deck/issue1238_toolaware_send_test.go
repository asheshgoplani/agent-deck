package main

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// #1238: the #876 delivery-verify keys off Claude-specific signals (an "active"
// transition, composer glyph, unsent-paste markers). Non-Claude tools
// (codewhale, gemini, codex) never surface those, so a *delivered* message gets
// reported as "dropped silently". The fix routes the post-send verify through
// session.UsesClaudeDeliveryVerify(tool): Claude tools keep the verify, all
// non-Claude tools skip it — the general superset of #1228's codex-only skip.

// nonClaudeShapedTarget returns a mock in the shape that breaks the verifier:
// status stays "waiting" and the pane never renders a Claude composer/paste
// marker, even though (in the real world) the inner agent is processing.
func nonClaudeShapedTarget() *mockSendRetryTarget {
	return &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{""}}
}

// TestSend_NonClaudeTool_NotReportedDropped is the issue #1238 regression: a
// successful send to a non-Claude tool must NOT return the "dropped silently"
// error, for every non-Claude tool — not just codex (#1205).
func TestSend_NonClaudeTool_NotReportedDropped(t *testing.T) {
	for _, tool := range []string{"codex", "codewhale", "gemini", "opencode"} {
		t.Run(tool, func(t *testing.T) {
			mock := nonClaudeShapedTarget()
			_, err := sendWithRetryTarget(mock, "do the multi-line task please", skipClaudeDeliveryVerify(tool), sendRetryOptions{
				maxRetries: 50, checkDelay: 0, verifyDelivery: true,
			})
			if err != nil {
				t.Fatalf("%s: delivered send must not be reported dropped, got: %v", tool, err)
			}
			if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 1 {
				t.Fatalf("%s: expected exactly 1 atomic send, got %d", tool, got)
			}
			if got := atomic.LoadInt32(&mock.sendCtrlCCalls); got != 0 {
				t.Fatalf("%s: must never receive destructive Ctrl+C recovery, got %d", tool, got)
			}
			if got := atomic.LoadInt32(&mock.sendEnterCalls); got != 0 {
				t.Fatalf("%s: must not Enter-spam a non-Claude composer, got %d", tool, got)
			}
		})
	}
}

func TestSend_PiComposerDistinguishesSubmittedFromTyped(t *testing.T) {
	defer func(d time.Duration) { boxKeptWait = d }(boxKeptWait)
	boxKeptWait = 300 * time.Millisecond
	const ordinaryMessage = "Reply with exactly this text and nothing else"
	border := strings.Repeat("─", 40)
	cases := []struct {
		name, message, pane, status, want string
		wantErr                           bool
	}{
		{
			name: "submitted", message: ordinaryMessage,
			pane: "transcript\n" + ordinaryMessage + "\n\nHello, world!\n" + border + "\n  \n" + border + "\n~/src/project",
			want: deliverySubmitted,
		},
		{
			name: "still in composer", message: ordinaryMessage,
			pane: "transcript\n" + border + "\n" + ordinaryMessage + "\n" + border + "\n~/src/project",
			want: deliveryUnverified, wantErr: true,
		},
		{
			name: "unsent divider tail", message: ordinaryMessage + "\n" + border,
			pane: "transcript\n" + border + "\n" + ordinaryMessage + "\n" + border + "\n" + border + "\n~/src/project",
			want: deliveryDelivered,
		},
		{
			name: "unsent divider and blank tail", message: ordinaryMessage + "\n" + border + "\n  ",
			pane: "transcript\n" + border + "\n" + ordinaryMessage + "\n" + border + "\n  \n" + border + "\n~/src/project",
			want: deliveryDelivered,
		},
		{
			name: "ambiguous accepted divider requires evidence", message: ordinaryMessage + "\n" + border,
			pane: "transcript\n" + ordinaryMessage + "\n" + border + "\nanswer\n" + border + "\n  \n" + border + "\n~/src/project",
			want: deliveryDelivered,
		},
		{
			name: "transcript divider is not payload", message: ordinaryMessage,
			pane: "earlier transcript\n" + border + "\n" + ordinaryMessage + "\nanswer\n" + border + "\n  \n" + border,
			want: deliverySubmitted,
		},
		{
			name: "missing editor border", message: ordinaryMessage,
			pane: ordinaryMessage + "\n" + border,
			want: deliveryDelivered,
		},
		{
			name: "narrow editor", message: ordinaryMessage,
			pane: ordinaryMessage + "\n" + strings.Repeat("─", 19) + "\n  \n" + strings.Repeat("─", 19),
			want: deliveryDelivered,
		},
		{
			name: "divider with activity evidence", message: ordinaryMessage + "\n" + border,
			pane:   "transcript\n" + ordinaryMessage + "\n" + border,
			status: "active", want: deliverySubmitted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			statuses := []string{"waiting"}
			if tc.status != "" {
				statuses = append(statuses, tc.status)
			}
			mock := &piTarget{mockSendRetryTarget: mockSendRetryTarget{statuses: statuses}, after: tc.pane}
			res, err := executeSend(mock, "pi", tc.message, false, sendExecTuning{
				retry: sendRetryOptions{maxRetries: 1, checkDelay: 0, verifyDelivery: true},
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if res.delivery != tc.want {
				t.Fatalf("delivery = %q, want %q", res.delivery, tc.want)
			}
		})
	}
}

// TestSend_ClaudeTool_VerifyPreserved guards against over-skipping: Claude tools
// must still run the #876 verify, so a genuinely silent drop (no markers, never
// active) is still surfaced as an error.
func TestSend_ClaudeTool_VerifyPreserved(t *testing.T) {
	mock := nonClaudeShapedTarget()
	_, err := sendWithRetryTarget(mock, "do the multi-line task please", skipClaudeDeliveryVerify("claude"), sendRetryOptions{
		maxRetries: 12, checkDelay: 0, verifyDelivery: true,
	})
	if err == nil {
		t.Fatal("claude must keep the #876 verify: a silent drop should still error")
	}
	if !strings.Contains(err.Error(), "dropped silently") {
		t.Fatalf("expected #876 silent-drop error, got: %v", err)
	}
}

// piTarget is a pi whose box is empty until a message is typed, holds it until
// the Enter, and shows after from then on.
type piTarget struct {
	mockSendRetryTarget
	screen, after string
}

func (p *piTarget) CapturePaneFresh() (string, error) {
	if p.screen == "" {
		return piFrame(""), nil
	}
	return p.screen, nil
}

func (p *piTarget) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.screen = piFrame(keys)
	if check != nil {
		if ok, err := check(capture()); !ok {
			return err
		}
	}
	p.screen = p.after
	return nil
}

func (p *piTarget) SendKeysAndEnter(keys string) error {
	return p.SendKeysAndEnterChecked(keys, p.CapturePaneFresh, nil)
}

// piFrame is pi's input box holding draft, with its status line under it.
func piFrame(draft string) string {
	border := strings.Repeat("─", 40)
	return "transcript\n" + border + "\n" + draft + "\n" + border + "\n~/src/project • work\n↑5.9k ↓77 R5.5k CH96.6% $0.017\n"
}
