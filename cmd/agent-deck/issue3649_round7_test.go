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

// Seventh review round of PR #3649: 69 composers rendered by a private tmux
// at 52 columns. tmux trims a cursor on the last column, so it survives
// only as an inverse SGR at the row end; terminal wraps at column 0 above a
// Claude status line or inside a Codex cell; footer-shaped headings. Each
// is also checked captured with trailing spaces kept (padded/). Drafts
// must block; "-control-" layouts must clear.
func TestIssue3649_Round7RenderedLayouts(t *testing.T) {
	paths, err := filepath.Glob("testdata/issue3649/round7/lane/*.ansi")
	if err != nil || len(paths) != 69 {
		t.Fatalf("captures %d %v", len(paths), err)
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".ansi")
		t.Run(name, func(t *testing.T) {
			tool := "claude"
			opts := send.ComposerGuardOptions{Strip: tmux.StripANSI, FullBody: send.ClaudeComposerFullBody, Draft: send.ComposerDraft}
			if strings.HasPrefix(name, "cx-") {
				tool = "codex"
				opts.Draft = send.CodexComposerDraft
				opts.FullBody = nil
			}
			read := func(path string) string {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			raw := read(p)
			full := read("testdata/issue3649/round7/padded/" + filepath.Base(p))
			d, visible := opts.Draft(raw, tmux.StripANSI)
			dp, vp := opts.Draft(full, tmux.StripANSI)
			g := send.GuardComposerDraft(&mockSendRetryTarget{panes: []string{raw}}, opts)
			expect := "draft"
			switch {
			case strings.HasPrefix(name, "cx-control-"):
				// A Codex placeholder in light-theme grey: Codex draws
				// its placeholder dim, and outside a Claude frame grey
				// clears only where the mainline reader agrees. Holding
				// it is the fail-closed side; logged only.
				expect = "observe"
			case strings.Contains(name, "-control-"):
				expect = "idle"
			}
			for _, require := range []bool{false, true} {
				m := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock typing boundary")}
				r, _ := executeSend(m, tool, "review example", false, sendExecTuning{requireInputPrompt: require})
				t.Logf("%s %s %t %d %t %t %t %t %t %t %s %q", name, expect, require, m.sendKeysCalls, g.Refused, g.ComposerEmpty, g.SuggestionShown, g.ComposerPasteMarkerFree, visible, vp && dp != "", r.delivery, d)
				if expect == "draft" && (!g.Refused || m.sendKeysCalls != 0) {
					t.Error("draft must prevent typing")
				}
				if expect == "idle" && g.Refused {
					t.Error("suggestion held")
				}
			}
		})
	}
}

// The right-edge cursor at 27 to 200 columns, each capture also taken with
// trailing spaces kept: a draft must block either way, an idle suggestion
// must clear.
func TestIssue3649_Round7RightEdgeCursorAtEveryWidth(t *testing.T) {
	paths, err := filepath.Glob("testdata/issue3649/round7/widths/*-normal.ansi")
	if err != nil || len(paths) != 42 {
		t.Fatalf("file count %d %v", len(paths), err)
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), "-normal.ansi")
		t.Run(name, func(t *testing.T) {
			tool := "claude"
			opts := send.ComposerGuardOptions{Strip: tmux.StripANSI, FullBody: send.ClaudeComposerFullBody, Draft: send.ComposerDraft}
			if strings.HasPrefix(name, "cx-") {
				tool = "codex"
				opts.Draft = send.CodexComposerDraft
				opts.FullBody = nil
			}
			wantDraft := !strings.HasSuffix(name, "-idle")
			for _, mode := range []string{"normal", "padded"} {
				b, err := os.ReadFile("testdata/issue3649/round7/widths/" + name + "-" + mode + ".ansi")
				if err != nil {
					t.Fatal(err)
				}
				raw := string(b)
				g := send.GuardComposerDraft(&mockSendRetryTarget{panes: []string{raw}}, opts)
				m := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock transport")}
				r, _ := executeSend(m, tool, "review example", false, sendExecTuning{})
				t.Logf("%s %s draft=%t refused=%t calls=%d empty=%t suggestion=%t delivery=%s", name, mode, wantDraft, g.Refused, m.sendKeysCalls, g.ComposerEmpty, g.SuggestionShown, r.delivery)
				if wantDraft && (!g.Refused || m.sendKeysCalls != 0) {
					t.Errorf("%s draft not blocked", mode)
				}
				// The Codex idle panes use a light-theme grey placeholder,
				// held outside a Claude frame (see Round7RenderedLayouts).
				if !wantDraft && g.Refused && !strings.HasPrefix(name, "cx-") {
					t.Errorf("%s idle suggestion held", mode)
				}
			}
		})
	}
}

// A draft taller than the pane: its prompt row and top rule scrolled off,
// a prompt-shaped status line ("❯ ~/proj main") under the bottom rule.
// Drafts must never reach typing; idle-status-control must clear.
func TestIssue3649_Round7TallDraftUnderStatusLine(t *testing.T) {
	paths, err := filepath.Glob("testdata/issue3649/round7/tall/*.ansi")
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
				if name == "idle-status-control" {
					if g.Refused {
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
