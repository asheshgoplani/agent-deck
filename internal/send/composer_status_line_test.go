package send

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A custom status line may start with the prompt marker ("❯ ~/proj main").
// It sits in the footer under a real composer and must not make that
// composer read as a fake frame: the box is empty and takes the send.
func TestComposerFrame_StatusLineStartingWithMarker(t *testing.T) {
	for _, status := range []string{
		"  ❯ ~/proj  main",
		"❯ ~/proj  main",
		"  › opus-5.5 · 40k",
		"  ❯ 40k | ~/proj | Opus 5.5",
	} {
		raw := "⏺ ok\n\n" + fakeFrameRule + "\n❯ \n" + fakeFrameRule + "\n" + status + "\n  ⏵⏵ bypass permissions on\n"
		if ComposerFrameRejected(raw) {
			t.Errorf("status %q: real composer rejected", status)
		}
		if r := ClaudeComposerReady(raw); !r.Ready {
			t.Errorf("status %q: ClaudeComposerReady = %+v, want ready", status, r)
		}
		if r := ComposerEmptyWhileBusy(raw); !r.Ready {
			t.Errorf("status %q: ComposerEmptyWhileBusy = %+v, want ready", status, r)
		}
		if !composerProvenanceFree(raw, tmux.StripANSI, ComposerDraft) {
			t.Errorf("status %q: draft guard refuses an empty composer", status)
		}
	}
}

// A dialog's highlighted numbered option under a frame still rejects the
// frame: that row owns the keyboard, not the box above it.
func TestComposerFrame_NumberedOptionBelowStillRejects(t *testing.T) {
	for _, opt := range []string{" ❯ 1. Yes", "❯ 2. No", "  › 1. Approve"} {
		raw := "⏺ ok\n\n" + fakeFrameRule + "\n❯ \n" + fakeFrameRule + "\n Do you want to proceed?\n" + opt + "\n   3. No\n"
		if !ComposerFrameRejected(raw) {
			t.Errorf("option %q below the frame: frame accepted", strings.TrimSpace(opt))
		}
	}
}

// An unnumbered picker (the /resume list) under a frame also rejects it: its
// highlighted row has sibling options aligned under its text.
func TestComposerFrame_UnnumberedPickerBelowStillRejects(t *testing.T) {
	picker := "❯ Fix the flaky login test          2 hours ago · 31 messages · main\n  Another session title              1 day ago · 4 messages · main\n  Third                              3 days ago · 9 messages · dev\n"
	frame := "──────────\n❯ \x1b[2mrun it again\x1b[0m\n──────────\n"
	for _, raw := range []string{
		frame + "Resume Session\n\n⌕ Search…\n\n" + picker,
		"Resume Session\n\n⌕ Search…\n\n" + frame + picker,
	} {
		if !ComposerFrameRejected(tmux.StripANSI(raw)) {
			t.Errorf("frame over the /resume picker accepted:\n%s", raw)
		}
		if composerProvenanceFree(raw, tmux.StripANSI, ComposerDraft) {
			t.Errorf("draft guard would type over the /resume picker:\n%s", raw)
		}
	}
}

// A dialog's empty text field under a frame, and a prompt echoed in the
// transcript far above the pane's bottom, are not a status line.
func TestComposerFrame_InputRowOrTranscriptBelowStillRejects(t *testing.T) {
	frame := "──────────\n❯ \x1b[2mrun it again\x1b[0m\n"
	tr := "❯ run the tests\n\n⏺ All 42 tests pass.\n\n✻ Brewed for 6s\n\n"
	for name, raw := range map[string]string{
		"freeform text field": tr + fakeFrameRule + "\n❯ \x1b[2mrun it again\x1b[0m\n" + fakeFrameRule + "\n The server asks for input\n\n API token:\n ❯ \n\n",
		"transcript echo":     frame + "──────────\n" + tr + " Status\n\n   Version: 2.1.352\n   Account: user\n\n Press any key\n",
	} {
		if !ComposerFrameRejected(tmux.StripANSI(raw)) {
			t.Errorf("%s: frame accepted", name)
		}
		if composerProvenanceFree(raw, tmux.StripANSI, ComposerDraft) {
			t.Errorf("%s: draft guard would type", name)
		}
	}
}

// A status line of two rows, the second indented under the first one's
// text, is still the footer of a real composer, not a picker (#3660).
func TestComposerFrame_TwoRowStatusLineStartingWithMarker(t *testing.T) {
	for _, status := range []string{
		"  ❯ ~/proj  main\n    opus 5.5 · 40k",
		"❯ ~/proj  main\n  opus 5.5 · 40k",
		"  ❯ ~/proj  main\n    opus 5.5 · 40k\n  ⏵⏵ bypass permissions on",
	} {
		raw := "⏺ ok\n\n" + fakeFrameRule + "\n❯ \n" + fakeFrameRule + "\n" + status + "\n"
		if ComposerFrameRejected(raw) {
			t.Errorf("status %q: real composer rejected", status)
		}
		if r := ClaudeComposerReady(raw); !r.Ready {
			t.Errorf("status %q: ClaudeComposerReady = %+v, want ready", status, r)
		}
		if !composerProvenanceFree(raw, tmux.StripANSI, ComposerDraft) {
			t.Errorf("status %q: draft guard refuses an empty composer", status)
		}
	}
}

// A two-entry picker away from the frame's bottom border keeps the single
// aligned-sibling rule; one drawn right under it needs two siblings, which
// the /resume list has.
func TestComposerFrame_ShortPickerBelowStillRejects(t *testing.T) {
	frame := "──────────\n❯ \x1b[2mrun it again\x1b[0m\n──────────\n"
	for _, raw := range []string{
		frame + "Resume Session\n\n❯ Fix the flaky login test     2 hours ago\n  Another session title        1 day ago\n",
		// Folder trust, right under the frame: one sibling and a key hint.
		frame + " ❯ No, exit\n   Yes, I trust this folder\n Enter to confirm · Esc to cancel\n",
	} {
		if !ComposerFrameRejected(tmux.StripANSI(raw)) {
			t.Errorf("frame over a two-entry picker accepted:\n%s", raw)
		}
		if composerProvenanceFree(raw, tmux.StripANSI, ComposerDraft) {
			t.Errorf("draft guard would type over a two-entry picker:\n%s", raw)
		}
	}
}
