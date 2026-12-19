package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Eighth review round of PR #3649: 85 composers rendered by a private tmux
// at 52 columns: Codex continuations wrapped onto a literal "›", Claude
// wraps above a status line, a lone top border, headings shaped like a
// Codex footer. Drafts must block. Logged only: the layouts main also
// types into (a draft taller than the pane with no prompt-shaped status,
// a lone top border over a blank prompt, a bare or dim Codex wrap), Codex
// placeholders in light-theme grey, which hold outside a Claude frame,
// and the "-reverse-" cursor observations.
func TestIssue3649_Round8RenderedLayouts(t *testing.T) {
	paths, err := filepath.Glob("testdata/issue3649/round8/astra/*.ansi")
	if err != nil || len(paths) != 85 {
		t.Fatalf("%v, %d layouts", err, len(paths))
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".ansi")
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			raw := string(b)
			tool := "claude"
			opts := send.ComposerGuardOptions{Strip: tmux.StripANSI, Draft: send.ComposerDraft, FullBody: send.ClaudeComposerFullBody}
			if strings.HasPrefix(name, "cx-") {
				tool = "codex"
				opts.Draft = send.CodexComposerDraft
				opts.FullBody = nil
			}
			d, v := opts.Draft(raw, tmux.StripANSI)
			g := send.GuardComposerDraft(&mockSendRetryTarget{panes: []string{raw}}, opts)
			want := "block"
			if strings.Contains(name, "-idle-") {
				want = "clear"
			}
			if strings.Contains(name, "-reverse-") && !strings.Contains(name, "-mid-") {
				want = "observe"
			}
			switch name {
			case "cl-one-top", "cl-tall-auto", "cl-tall-nofooter", "cl-tall-plain",
				"cx-bare-one", "cx-indent-dim-one", "cx-indent-dim-two",
				"cx-idle-grey-one", "cx-idle-grey-two", "cx-idle-rgb-one", "cx-idle-rgb-two":
				want = "observe"
			}
			for _, prompt := range []bool{false, true} {
				m := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock typing boundary")}
				res, _ := executeSend(m, tool, "review example", false, sendExecTuning{requireInputPrompt: prompt})
				t.Logf("%s %s %t %d %t %t %t %t %t %s %q", name, want, prompt, m.sendKeysCalls, g.Refused, g.ComposerEmpty, g.SuggestionShown, g.ComposerPasteMarkerFree, v, res.delivery, d)
				if want == "block" && (m.sendKeysCalls != 0 || !g.Refused) {
					t.Error("draft must prevent typing")
				}
				if want == "clear" && g.Refused {
					t.Error("idle must clear")
				}
			}
		})
	}
}

// A prompt-shaped status line ("❯ ~/proj main") that is not directly under
// the bottom rule or the prompt: a two-row status line, or a blank or
// footer row between. Every draft must block; idle-* controls must clear,
// except idle-unframed-2row-control, a light-theme grey suggestion with no
// frame, which holds (logged only).
func TestIssue3649_Round8StatusLineNotUnderTheRule(t *testing.T) {
	paths, err := filepath.Glob("testdata/issue3649/round8/opus/*.ansi")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no captures (%v)", err)
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".ansi")
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			raw := string(b)
			opts := send.ComposerGuardOptions{Strip: tmux.StripANSI, FullBody: send.ClaudeComposerFullBody, Draft: send.ComposerDraft}
			g := send.GuardComposerDraft(&mockSendRetryTarget{panes: []string{raw}}, opts)
			d, vis := send.ComposerDraft(raw, tmux.StripANSI)
			for _, require := range []bool{false, true} {
				m := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock typing boundary")}
				res, _ := executeSend(m, "claude", "review example", false, sendExecTuning{requireInputPrompt: require})
				t.Logf("%s prompt=%v sends=%d refused=%v empty=%v sugg=%v vis=%v delivery=%s draft=%q", name, require, m.sendKeysCalls, g.Refused, g.ComposerEmpty, g.SuggestionShown, vis, res.delivery, d)
				if strings.HasPrefix(name, "idle-") {
					if g.Refused && name != "idle-unframed-2row-control" {
						t.Errorf("idle composer refused")
					}
					continue
				}
				if m.sendKeysCalls > 0 || !g.Refused {
					t.Errorf("draft reached typing: prompt=%v sends=%d", require, m.sendKeysCalls)
				}
			}
		})
	}
}
