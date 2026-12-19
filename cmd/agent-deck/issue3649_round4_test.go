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

// Fourth review round of PR #3649. The captures are synthetic composers
// rendered by a private tmux: a colour set before the prompt glyph, a line
// break before hint text, Codex rows that only resemble a footer. The only
// transport is the package test double, which returns an error at the first
// typing call. Every one holds operator input and must block.
func TestIssue3649_Round4RenderedDraftsBlock(t *testing.T) {
	files, err := filepath.Glob("testdata/issue3649/round4/*.ansi")
	if err != nil || len(files) != 14 {
		t.Fatalf("captures: %v %v", files, err)
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".ansi")
		tool := "claude"
		if strings.HasPrefix(name, "cx-") {
			tool = "codex"
		}
		t.Run(name, func(t *testing.T) { issue3649CheckBlocked(t, name, tool, string(b)) })
	}
}

func issue3649CheckBlocked(t *testing.T, name, tool, raw string) {
	t.Helper()
	target := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock transport")}
	opts := send.ComposerGuardOptions{Strip: tmux.StripANSI, FullBody: send.ClaudeComposerFullBody, Draft: send.ComposerDraft}
	if tool == "codex" {
		opts.FullBody = nil
		opts.Draft = send.CodexComposerDraft
	}
	g := send.GuardComposerDraft(target, opts)
	d, visible := opts.Draft(raw, tmux.StripANSI)
	for _, require := range []bool{false, true} {
		tr := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock transport")}
		res, _ := executeSend(tr, tool, "review example", false, sendExecTuning{requireInputPrompt: require})
		t.Logf("%s prompt=%v calls=%d result=%s refused=%v empty=%v suggest=%v pasteFree=%v visible=%v draft=%q", name, require, tr.sendKeysCalls, res.delivery, g.Refused, g.ComposerEmpty, g.SuggestionShown, g.ComposerPasteMarkerFree, visible, d)
		if tr.sendKeysCalls != 0 || !g.Refused || (!require && res.delivery != deliveryComposerBlocked) {
			t.Error("expected refusal on visible draft")
		}
	}
}

// The same layouts planted as the composer row of otherwise unchanged real
// panes (Claude 2.1.296, Codex 0.167 Terra draft).
func TestIssue3649_Round4RealPaneDraftsBlock(t *testing.T) {
	const grey = "\x1b[38;5;240m"
	const normal = "\x1b[0m"
	const red = "\x1b[31m"
	const inv = "\x1b[7m"
	const cursor = inv + " " + normal
	const cl = "\x1b[39m❯\u00a0\x1b[2madd a subtract function\x1b[0m"
	const cx = "\x1b[1m›\x1b[0m half typed operator draft"
	for _, tc := range []struct{ name, tool, repl string }{
		{"framed-red", "claude", red + "❯\u00a0界" + grey + "notes" + normal},
		{"framed-reset", "claude", "❯\u00a0" + red + "界" + grey + "notes" + normal},
		{"framed-cursor", "claude", red + "❯\u00a0" + inv + "界" + normal + grey + "notes" + normal},
		{"framed-break", "claude", "❯\u00a0\n  Try \"launch\""},
		{"framed-break-focused", "claude", "❯\u00a0\n  " + inv + "T" + normal + "ry \"launch\""},
		{"framed-break-queued", "claude", "❯\u00a0\n  " + send.ClaudeQueuedHint},
		{"framed-two-parts", "claude", "❯\u00a0Try \"fix\n\n  broken tests\""},
		{"framed-hint-control", "claude", "❯\u00a0Try \"fix\n\n  broken tests\"" + cursor},
		{"framed-chip", "claude", "❯\u00a0" + grey + "[Im\n  age #3]" + normal},
		{"framed-wide-plain", "claude", "❯\u00a0" + grey + "notes" + normal + "🪴" + grey + "again" + normal},
		{"terra-red", "codex", red + "› 界" + grey + "notes" + normal},
		{"terra-reset", "codex", "› " + red + "界" + grey + "notes" + normal},
		{"terra-plain", "codex", "› \n  Update the docs for agents" + cursor},
		{"terra-chip", "codex", "› " + grey + "[Pasted Content 4112 chars]" + normal},
		{"terra-cursor", "codex", "› " + grey + "wrap" + normal + "\n  " + cursor},
		{"terra-gap", "codex", "› " + grey + "notes" + normal + "\n\n  review · ~/work/changes" + cursor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, orig := "../../internal/send/testdata/ghost-2.1.296.ansi", cl
			if tc.tool == "codex" {
				path, orig = "testdata/issue3085/terra-draft.txt", cx
			}
			b, err := os.ReadFile(path)
			if err != nil || strings.Count(string(b), orig) != 1 {
				t.Fatal("missing source row", err)
			}
			issue3649CheckBlocked(t, tc.name, tc.tool, strings.Replace(string(b), orig, tc.repl, 1))
		})
	}
}
