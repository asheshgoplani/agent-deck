package send

import (
	"errors"
	"strings"
	"testing"
)

type fakeDraftNoFGTransport struct {
	pane   string
	pasted bool
}

func (f *fakeDraftNoFGTransport) CapturePaneFresh() (string, error) { return f.pane, nil }
func (f *fakeDraftNoFGTransport) SendDraftChecked(_ string, before func() error) error {
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	f.pasted = true
	return nil
}

// TestGatedPane_SendDraftFailsClosedWithoutForegroundVerifier ensures that if
// a transport cannot verify the pane's live foreground process, SendDraft
// refuses fail-closed without pasting a single byte.
func TestGatedPane_SendDraftFailsClosedWithoutForegroundVerifier(t *testing.T) {
	fake := &fakeDraftNoFGTransport{
		pane: "────────────────────────────────────────\n❯ \n────────────────────────────────────────\n",
	}
	err := Gated(fake, GateClaude).SendDraft("line 1\nline 2")
	if err == nil {
		t.Fatal("expected refusal when transport lacks VerifyDraftForegroundAgent")
	}
	if fake.pasted {
		t.Fatal("draft was pasted despite missing foreground verifier")
	}
	var boundary *InputBoundaryError
	if !errors.As(err, &boundary) || boundary.Typed {
		t.Fatalf("err = %v, want untyped InputBoundaryError", err)
	}
	if !strings.Contains(err.Error(), "cannot verify pane foreground process") {
		t.Fatalf("unexpected refusal wording: %v", err)
	}
}
