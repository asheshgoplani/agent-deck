package send

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PR #3469 review F1: WaitForAgentReady is shared by the launch kickoff and
// `session send`. The launch kickoff waits for a Codex dialog to clear (issue
// #3463), but a guarded send (--require-input-prompt) must not: before #3463
// it passed readiness at an open Codex menu and the prompt guard refused at
// once with menu_open / "no keys typed". With PromptGates.RefuseOpenMenu the
// readiness wait itself refuses with ErrMenuOpen as soon as the status says
// the session would have been ready, instead of waiting out the timeout.

// issue3469ApprovalPicker is a Codex 0.167 command approval picker (#3085).
const issue3469ApprovalPicker = "• I'll list the files.\n" +
	"  Would you like to run the following command?\n" +
	"  $ ls -la\n" +
	"› 1. Yes, proceed (y)\n" +
	"  2. No, and tell Codex what to do differently (esc)\n" +
	"\n" +
	"  Press enter to confirm or esc to cancel\n"

// issue3469Composer is an idle Codex composer.
const issue3469Composer = "• Worked for 1m 2s · done 5:01 PM\n" +
	"› Ask Codex to do anything\n" +
	"  gpt-6-sol · /work/sb · Context 100% left · weekly 87% left\n"

// issue3469ModelPickerUnderBanner is the model-switch picker drawn under a
// usage-limit banner (review F4): the banner outranks the menu in the
// substate, so the substate alone reads it as no menu.
const issue3469ModelPickerUnderBanner = "■ You've hit your usage limit. To continue using Codex, start a free\n" +
	"trial of Plus today (https://chatgpt.com/explore/plus), or try again at Oct 10th, 2026 8:03 AM.\n" +
	"› Ask Codex to do anything\n" +
	"  Your current model is rate limited for this account.\n" +
	"› 1. Switch to gpt-5.6-luna                 Fast and affordable agentic coding model.\n" +
	"  2. Keep current model\n" +
	"  Press enter to confirm or esc to go back\n"

func issue3469Dialogs(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join("..", "tmux", "testdata", "issue3463")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	panes := map[string]string{
		"approval picker":           issue3469ApprovalPicker,
		"model picker under banner": issue3469ModelPickerUnderBanner,
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read fixture %s: %v", e.Name(), err)
		}
		panes[strings.TrimSuffix(e.Name(), ".txt")] = string(raw)
	}
	if len(panes) < 9 {
		t.Fatalf("expected the 7 issue3463 dialogs plus 2 pickers, got %d", len(panes))
	}
	return panes
}

// seqReadyChecker serves panes (and capture errors) in order, repeating the
// last one, so a test can play a dialog that clears into the composer.
type seqReadyChecker struct {
	statuses []string
	statusIx atomic.Int64
	panes    []string
	errs     []error
	paneIx   atomic.Int64
}

func (m *seqReadyChecker) GetStatus() (string, error) {
	i := int(m.statusIx.Add(1)) - 1
	if i >= len(m.statuses) {
		i = len(m.statuses) - 1
	}
	return m.statuses[i], nil
}

func (m *seqReadyChecker) CapturePaneFresh() (string, error) {
	i := int(m.paneIx.Add(1)) - 1
	var err error
	if i < len(m.errs) {
		err = m.errs[i]
	}
	if i >= len(m.panes) {
		i = len(m.panes) - 1
	}
	return m.panes[i], err
}

// Guarded send at each Codex dialog: an immediate ErrMenuOpen on every
// readiness path, not a readiness timeout.
func TestIssue3469_GuardedSendRefusesCodexMenuAtOnce(t *testing.T) {
	for name, pane := range issue3469Dialogs(t) {
		for _, statuses := range [][]string{{"starting"}, {"active", "waiting"}, {"idle"}} {
			t.Run(name+"/"+statuses[len(statuses)-1], func(t *testing.T) {
				t.Parallel()
				mock := &mockReadyChecker{statuses: statuses, pane: pane}
				start := time.Now()
				err := WaitForAgentReady(mock, "codex", time.Minute, PromptGates{CodexPrompt: true, RefuseOpenMenu: true})
				if !errors.Is(err, ErrMenuOpen) {
					t.Fatalf("err=%v, want ErrMenuOpen", err)
				}
				if !strings.Contains(err.Error(), "no keys typed") {
					t.Fatalf("err=%q does not say nothing was typed", err)
				}
				if elapsed := time.Since(start); elapsed > 6*time.Second {
					t.Fatalf("refused after %s; a guarded send must refuse at once, not wait for the dialog", elapsed)
				}
			})
		}
	}
}

// The guard only refuses menus: a guarded send to an idle composer is ready.
func TestIssue3469_GuardedSendAtComposerIsReady(t *testing.T) {
	mock := &mockReadyChecker{statuses: []string{"active", "waiting"}, pane: issue3469Composer}
	if err := WaitForAgentReady(mock, "codex", 5*time.Second, PromptGates{CodexPrompt: true, RefuseOpenMenu: true}); err != nil {
		t.Fatalf("idle composer refused: %v", err)
	}
}

// Launch kickoff (no RefuseOpenMenu): it waits while the dialog is up, never
// reports ErrMenuOpen, and is ready exactly once, after the composer appears.
func TestIssue3469_LaunchKickoffWaitsForDialogThenReadyOnce(t *testing.T) {
	for name, dialog := range issue3469Dialogs(t) {
		for _, statuses := range [][]string{{"starting"}, {"active", "waiting"}, {"idle"}} {
			t.Run(name+"/"+statuses[len(statuses)-1], func(t *testing.T) {
				t.Parallel()
				const dialogFrames = 30
				panes := make([]string, 0, dialogFrames+1)
				for range dialogFrames {
					panes = append(panes, dialog)
				}
				panes = append(panes, issue3469Composer)
				mock := &seqReadyChecker{statuses: statuses, panes: panes}
				ready := 0
				var err error
				for attempt := 0; attempt < 2 && ready == 0; attempt++ {
					// The launch caller types the kickoff once per nil return.
					if err = WaitForAgentReady(mock, "codex", 30*time.Second, PromptGates{CodexPrompt: true}); err == nil {
						ready++
					}
				}
				if err != nil || ready != 1 {
					t.Fatalf("ready=%d err=%v, want one ready after the dialog cleared", ready, err)
				}
				if seen := int(mock.paneIx.Load()); seen <= dialogFrames {
					t.Fatalf("ready after %d captures, before the dialog (%d frames) cleared", seen, dialogFrames)
				}
			})
		}
	}
}

// Launch kickoff at a dialog nobody answers: a plain readiness timeout, never
// ErrMenuOpen.
func TestIssue3469_LaunchKickoffDialogNeverAnsweredTimesOut(t *testing.T) {
	mock := &mockReadyChecker{statuses: []string{"active", "waiting"}, pane: issue3469ApprovalPicker}
	err := WaitForAgentReady(mock, "codex", 2*time.Second, PromptGates{CodexPrompt: true})
	if err == nil || errors.Is(err, ErrMenuOpen) {
		t.Fatalf("err=%v, want a readiness timeout", err)
	}
}

// Review F2: one torn frame (the dialog without its footer row, as a capture
// mid-redraw reads) must not count as ready on the waiting/idle path.
func TestIssue3469_TornDialogFrameIsNotReady(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "tmux", "testdata", "issue3463", "codex-0.162.1-hooks-review-w120.txt"))
	if err != nil {
		t.Fatal(err)
	}
	dialog := tmux.StripANSI(string(raw))
	// The torn frame is the dialog with its bottom (footer) row not drawn yet.
	lines := strings.Split(strings.TrimRight(dialog, "\n \t"), "\n")
	torn := strings.Join(lines[:len(lines)-1], "\n")
	if codexComposerReady(dialog) || !codexComposerReady(torn) {
		t.Fatal("fixture premise: the full dialog is a menu and the torn frame reads as a composer")
	}
	for _, statuses := range [][]string{{"active", "waiting"}, {"idle"}} {
		t.Run(statuses[len(statuses)-1], func(t *testing.T) {
			// Few enough lead frames that the idle path (which starts
			// capturing only after ~3 s) still reaches the torn one.
			panes := make([]string, 0, 26)
			for range 5 {
				panes = append(panes, dialog)
			}
			panes = append(panes, torn)
			for range 20 {
				panes = append(panes, dialog)
			}
			mock := &seqReadyChecker{statuses: statuses, panes: panes}
			if err := WaitForAgentReady(mock, "codex", 6*time.Second, PromptGates{CodexPrompt: true}); err == nil {
				t.Fatal("one torn dialog frame read as a ready composer")
			}
		})
	}
}

// Review F3: a failed capture on the waiting/idle path is not a ready composer.
func TestIssue3469_CodexCaptureErrorIsNotReady(t *testing.T) {
	errs := make([]error, 100)
	for i := range errs {
		errs[i] = errors.New("capture failed")
	}
	mock := &seqReadyChecker{statuses: []string{"active", "waiting"}, panes: []string{issue3469Composer}, errs: errs}
	if err := WaitForAgentReady(mock, "codex", 2*time.Second, PromptGates{CodexPrompt: true}); err == nil {
		t.Fatal("an unreadable pane counted as a ready composer")
	}
}

// Review F4: a usage-limit banner above the model picker must not hide it.
func TestIssue3469_BannerDoesNotHideCodexMenu(t *testing.T) {
	if codexComposerReady(issue3469ModelPickerUnderBanner) {
		t.Fatal("model picker under a usage-limit banner read as a ready composer")
	}
}
