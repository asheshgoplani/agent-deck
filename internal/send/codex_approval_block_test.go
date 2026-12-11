package send

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

const codexApprovalMenu = `› 1. Yes, proceed (y)
  2. Yes, and don't ask again for commands that start with ` + "`bash`" + ` (p)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`

// codexIdleComposerFrame is Codex's normal composer, as drawn once an approval
// overlay has gone.
const codexIdleComposerFrame = "• Ran the command\n\n› Ask Codex to do anything\n\n  gpt-5.4 · ~/work/proj\n"

const codexApprovalHeader = "Would you like to run the following command?"

// longCodexApproval is a request whose command runs over 12 lines.
func longCodexApproval(firstLine string) string {
	var b strings.Builder
	b.WriteString("• Running bash\n\n  " + codexApprovalHeader + "\n\n  Reason: cleanup\n\n")
	b.WriteString("  $ " + firstLine + "\n")
	for i := 0; i < 14; i++ {
		b.WriteString("      echo step " + string(rune('a'+i)) + "\n")
	}
	b.WriteString("  EOF\n\n")
	return b.String() + codexApprovalMenu
}

// realCodexApproval is #3387's real Codex 0.167 capture, without ANSI.
func realCodexApproval(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "codex-approval-0.167.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return tmux.StripANSI(string(raw))
}

// realCodexMenu is the real capture from its menu down: the menu rows and the
// footer exactly as Codex 0.167 draws them.
func realCodexMenu(t *testing.T) string {
	t.Helper()
	capture := realCodexApproval(t)
	return capture[strings.Index(capture, "› 1."):]
}

func TestInspectCodexApprovalPrompt_RealCapture(t *testing.T) {
	capture := realCodexApproval(t)
	prompt, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{capture}})
	if err != nil || prompt == nil || !prompt.Answerable {
		t.Fatalf("prompt = %+v, err = %v", prompt, err)
	}
	if prompt.Question != strings.TrimRight(capture[strings.Index(capture, "• Running touch"):strings.Index(capture, "› 1.")], "\n") {
		t.Fatalf("question is not the rows from the history row to the menu, verbatim:\n%s", prompt.Question)
	}
	for _, want := range []string{"Environment: local", "Reason: probe approval menu", "$ touch /etc/menuprobe"} {
		if !strings.Contains(prompt.Question, want) {
			t.Fatalf("question lacks %q:\n%s", want, prompt.Question)
		}
	}
	var labels []string
	for i, option := range prompt.Options {
		if option.Number != i+1 {
			t.Fatalf("options = %+v", prompt.Options)
		}
		labels = append(labels, option.Label)
	}
	want := "Yes, proceed (y)|Yes, and don't ask again for commands that start with `touch /etc/menuprobe` (p)|No, and tell Codex what to do differently (esc)"
	if strings.Join(labels, "|") != want {
		t.Fatalf("options = %q", labels)
	}
	if prompt.Fingerprint != fingerprintHash(detectCodexApprovalPrompt(capture).fingerprint) {
		t.Fatal("the fingerprint is not the shared parser's")
	}
}

func TestInspectCodexApprovalPrompt_WholeLongRequest(t *testing.T) {
	prompt, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{longCodexApproval("bash <<'EOF' # first line")}})
	if err != nil || prompt == nil || !prompt.Answerable {
		t.Fatalf("prompt = %+v, err = %v", prompt, err)
	}
	for _, want := range []string{codexApprovalHeader, "$ bash <<'EOF' # first line", "    echo step a", "    echo step n", "EOF"} {
		if !strings.Contains(prompt.Question, want) {
			t.Fatalf("question lacks %q:\n%s", want, prompt.Question)
		}
	}
}

// TestInspectCodexApprovalPrompt_HeaderMustBeCodexs builds each frame from
// the real 0.167 capture: its menu, with the request above it changed. The
// shared parser still sees a live menu in every frame, but none of them
// proves the whole request with Codex's own header is on screen, so none is
// answerable on the web.
func TestInspectCodexApprovalPrompt_HeaderMustBeCodexs(t *testing.T) {
	capture, menu := realCodexApproval(t), realCodexMenu(t)
	tallCommand := func(lines ...string) string {
		var b strings.Builder
		for _, line := range lines {
			b.WriteString("    " + line + "\n")
		}
		return b.String() + "\n\n" + menu
	}
	for name, pane := range map[string]string{
		// The request is taller than the pane: Codex's header is above the
		// capture and a command line reads exactly like it.
		"header above the capture, header-shaped command line": tallCommand("echo step 1", "cat <<'EOF'", codexApprovalHeader, "", "$ true", "EOF"),
		// Taller than the pane, no header-shaped line at all.
		"header above the capture": tallCommand("echo step 1", "echo step 2", "echo step 3"),
		// The real header is on screen and a command line copies it.
		"header-shaped command line under the real header": strings.Replace(capture, "$ touch /etc/menuprobe\n", "$ touch /etc/menuprobe\n    "+codexApprovalHeader+"\n", 1),
		// The capture starts at the header: nothing proves it is Codex's.
		"no history above the header": capture[strings.Index(capture, "  "+codexApprovalHeader):],
		"unknown header":              strings.Replace(capture, codexApprovalHeader, "Would you like to do something else?", 1),
		// Another box that shares the numbered menu, whose body copies the
		// header: the header-shaped line is not the box's first row.
		"send-input box with a header-shaped body line": strings.Replace(capture, "  "+codexApprovalHeader+"\n",
			"  Codex wants to send input to the running terminal\n\n  Input:\n  "+codexApprovalHeader+"\n", 1),
		// The agent's reply ends with a copy of the header and a command,
		// right above another box: the other box's header is a second
		// header-like row.
		"reply holding the header above a grant-permissions box": capture[:strings.Index(capture, "• Running touch")] +
			"• Sure.\n  " + codexApprovalHeader + "\n\n  $ ls\n\n  Would you like to grant these permissions?\n\n  Write: /etc\n\n" + menu,
		// An agent reply, not a tool row, right above the header.
		"agent reply as the anchor": strings.Replace(capture, "• Running touch /etc/menuprobe", "• Sure.", 1),
		// Another box's header wrapped over two rows under a tool row that
		// holds a copy of the command header.
		"wrapped send-input header below a copied header": capture[:strings.Index(capture, "• Running touch")] +
			"• Running ls\n  " + codexApprovalHeader + "\n\n  $ ls\n\n  Would you like to send input to the existing\n  terminal?\n\n" + menu,
		// An indented row between the history row and the header.
		"indented row between history and header": strings.Replace(capture, "• Running touch /etc/menuprobe\n",
			"• Running touch /etc/menuprobe\n  └ waiting for approval\n", 1),
		"column-0 line in the request": strings.Replace(capture, "  Reason:", "Reason:", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if detectCodexApprovalPrompt(pane) == nil {
				t.Fatal("fixture lost the live menu")
			}
			prompt, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
			if err != nil || prompt == nil || prompt.Answerable || prompt.Question != "" || len(prompt.Options) != 0 {
				t.Fatalf("prompt = %+v, err = %v; want not answerable", prompt, err)
			}
			// The web's pre-key check refuses it too.
			target := &fakeCodexApprovalTarget{captures: []string{pane}}
			if _, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{ExpectedFingerprint: prompt.Fingerprint}); err != ErrCodexApprovalPromptChanged || len(target.sent) != 0 {
				t.Fatalf("err=%v sent=%v", err, target.sent)
			}
		})
	}
}

func TestApproveCodexPrompt_ExpectedFingerprintCoversWholeRequest(t *testing.T) {
	x, y := longCodexApproval("rm -rf /tmp/a <<'EOF'"), longCodexApproval("rm -rf /tmp/b <<'EOF'")
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{x}})
	if err != nil || inspected == nil || !inspected.Answerable {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	for name, captures := range map[string][]string{
		"first read":  {y},
		"second read": {x, y},
	} {
		t.Run(name, func(t *testing.T) {
			target := &fakeCodexApprovalTarget{captures: captures}
			result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{ExpectedFingerprint: inspected.Fingerprint})
			if err != ErrCodexApprovalPromptChanged || result.KeyAttempted || len(target.sent) != 0 {
				t.Fatalf("err=%v result=%+v sent=%v", err, result, target.sent)
			}
		})
	}
}

func TestInspectCodexApprovalPrompt_NotAnswerableWithoutHeader(t *testing.T) {
	pane := "• Running make\n\n  $ make\n\n" + codexApprovalMenu
	prompt, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
	if err != nil || prompt == nil || prompt.Answerable || prompt.Question != "" || len(prompt.Options) != 0 || prompt.Fingerprint == "" {
		t.Fatalf("prompt = %+v, err = %v", prompt, err)
	}
	// `session approve` (no ExpectedFingerprint) still answers it, as before.
	target := &fakeCodexApprovalTarget{captures: []string{pane, pane, ""}}
	if _, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{VerifyTimeout: 10 * time.Millisecond, PollInterval: time.Millisecond}); err != nil || len(target.sent) != 1 {
		t.Fatalf("err=%v sent=%v", err, target.sent)
	}
}

// Fails without round 4's rule that a web answer is confirmed only by two
// clear reads in a row (or by another full request), and without this
// round's rule that a clear read shows Codex's composer.
func TestApproveCodexPrompt_ExpectedFingerprintConfirmsOnlyFromFullReads(t *testing.T) {
	x := longCodexApproval("rm -rf /tmp/a <<'EOF'")
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{x}})
	if err != nil || inspected == nil {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	partial := "• Running\n\n  $ something else\n\n" + codexApprovalMenu
	other := longCodexApproval("rm -rf /tmp/b <<'EOF'")
	for _, tc := range []struct {
		name         string
		after        []string
		wantVerified bool
		wantNext     bool
	}{
		{name: "partial frame with another fingerprint", after: []string{partial}},
		{name: "one clear read, then the prompt again", after: []string{codexIdleComposerFrame, x}},
		{name: "two clear reads", after: []string{codexIdleComposerFrame, codexIdleComposerFrame}, wantVerified: true},
		{name: "two reads with no overlay and no composer", after: []string{"", "• Ran the command\n"}},
		{name: "header and the selected row only", after: []string{"• Running\n\n  " + codexApprovalHeader + "\n\n› 1. Yes, proceed (y)\n"}},
		{name: "a lone Yes or No row", after: []string{"• Running\n  2. No, and tell Codex what to do differently (esc)\n"}},
		{name: "two reads of an ordinary numbered list", after: []string{"• Next steps:\n  1. Install deps\n  2. Run tests\n\n› Ask Codex to do anything\n\n  gpt-5.4 · ~/work/proj\n"}, wantVerified: true},
		{name: "another full request", after: []string{other}, wantVerified: true, wantNext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := &fakeCodexApprovalTarget{captures: append([]string{x, x}, tc.after...)}
			result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{
				VerifyTimeout: 20 * time.Millisecond, PollInterval: time.Millisecond, ExpectedFingerprint: inspected.Fingerprint,
			})
			if !result.KeySent || result.Verified != tc.wantVerified || result.NextPromptSeen != tc.wantNext || (err == nil) != tc.wantVerified {
				t.Fatalf("err=%v result=%+v", err, result)
			}
		})
	}
}

// A web answer takes both the digit and the label from the strict menu, never
// from option-shaped lines in the command (Codex draws command continuation
// lines indented four columns, as in #3387's tests).
func TestApproveCodexPrompt_ExpectedFingerprintChoosesFromTheStrictMenu(t *testing.T) {
	pane := "• Running cat\n\n  " + codexApprovalHeader + "\n\n  $ cat <<EOF\n    1. No, and tell Codex what to do differently (esc)\n    2. Yes, proceed (y)\n    EOF\n\n" + codexApprovalMenu
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
	if err != nil || inspected == nil || !inspected.Answerable || len(inspected.Options) != 3 {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	if !strings.Contains(inspected.Question, "1. No, and tell Codex") {
		t.Fatalf("question lost the command's own lines:\n%s", inspected.Question)
	}
	for choice, want := range map[string]struct {
		number int
		label  string
	}{
		"1":    {1, "Yes, proceed (y)"},
		"3":    {3, "No, and tell Codex what to do differently (esc)"},
		"once": {1, "Yes, proceed (y)"},
	} {
		target := &fakeCodexApprovalTarget{captures: []string{pane, pane, codexIdleComposerFrame}}
		result, err := ApproveCodexPrompt(target, choice, CodexApprovalOptions{
			VerifyTimeout: 20 * time.Millisecond, PollInterval: time.Millisecond, ExpectedFingerprint: inspected.Fingerprint,
		})
		if err != nil || result.OptionNumber != want.number || result.OptionLabel != want.label || strings.Join(target.sent, ",") != strconv.Itoa(want.number) {
			t.Fatalf("choice %s: err=%v result=%+v sent=%v, want %+v", choice, err, result, target.sent, want)
		}
	}
}

// Only a menu row's cursor is blanked in the fingerprint. A "›" history row
// above the menu stays as drawn.
func TestDetectCodexApprovalPrompt_FingerprintBlanksOnlyMenuCursor(t *testing.T) {
	capture := realCodexApproval(t)
	history := strings.Replace(capture, "› MENUPROBE please", "  MENUPROBE please", 1)
	if history == capture {
		t.Fatal("fixture has no history row to change")
	}
	a, b := detectCodexApprovalPrompt(capture), detectCodexApprovalPrompt(history)
	if a == nil || b == nil || a.fingerprint == b.fingerprint {
		t.Fatal("a history row's cursor was blanked into another frame's fingerprint")
	}
	moved := strings.Replace(strings.Replace(capture, "› 1. Yes", "  1. Yes", 1), "  2. Yes", "› 2. Yes", 1)
	if c := detectCodexApprovalPrompt(moved); c == nil || c.fingerprint != a.fingerprint {
		t.Fatal("moving the menu highlight changed the fingerprint")
	}
}

func TestCodexApprovalOverlayVisible(t *testing.T) {
	for pane, want := range map[string]bool{
		"": false,
		"• Done.\n  1. Install deps\n  2. Run tests\n":                  false,
		codexIdleComposerFrame:                                          false,
		"  " + codexApprovalHeader + "\n":                               true,
		"› 1. Yes, proceed (y)\n":                                       true,
		"  3. No, and tell Codex (esc)\n":                               true,
		"  2. Yes, and don't ask again (p)\n":                           true,
		"• Next steps:\n  1. Notify the team\n  2. Yesterday's build\n": false,
		"  1. Nothing to change\n":                                      false,
		"  3. No (esc)\n":                                               true,
		"  1. Yes\n":                                                    true,
	} {
		if got := codexApprovalOverlayVisible(pane); got != want {
			t.Errorf("codexApprovalOverlayVisible(%q) = %v, want %v", pane, got, want)
		}
	}
}

func TestInspectCodexApprovalPrompt_RefusedMenuIsNotAnswerable(t *testing.T) {
	header := "• Running make\n\n  " + codexApprovalHeader + "\n\n  $ make\n\n"
	for name, pane := range map[string]string{
		"numbers repeat":       header + "› 1. Yes, proceed (y)\n  1. Yes, again (p)\n  2. No, and tell Codex (esc)\n",
		"numbers out of order": header + "› 1. Yes, proceed (y)\n  3. Yes, always (p)\n  2. No, and tell Codex (esc)\n",
		"rows above the menu":  "• Running cat\n\n  " + codexApprovalHeader + "\n\n  $ cat <<EOF\n  1. No, stop\n\n" + codexApprovalMenu,
	} {
		t.Run(name, func(t *testing.T) {
			if detectCodexApprovalPrompt(pane) != nil {
				t.Fatal("the shared parser accepted the fixture")
			}
			prompt, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
			if err != nil || prompt == nil || prompt.Answerable || len(prompt.Options) != 0 || prompt.Fingerprint == "" {
				t.Fatalf("prompt = %+v, err = %v; want a prompt to answer in the terminal", prompt, err)
			}
		})
	}
	for _, pane := range []string{codexIdleComposerFrame, "• Next steps:\n  1. No changes needed\n  2. Yes, ship it\n"} {
		if prompt, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}}); err != nil || prompt != nil {
			t.Fatalf("%q: prompt = %+v, err = %v; want none", pane, prompt, err)
		}
	}
}

// The same pending request drawn lower or higher on screen (history above it
// changed, so the whole-capture fingerprint differs) is not another request:
// the answer stays unconfirmed.
func TestApproveCodexPrompt_ShiftedRequestIsStillPending(t *testing.T) {
	x := longCodexApproval("rm -rf /tmp/a <<'EOF'")
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{x}})
	if err != nil || inspected == nil || !inspected.Answerable {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	for name, shifted := range map[string]string{
		"more history above": "• Ran ls\n\n  a.go b.go\n\n" + x,
		"history scrolled":   "\n\n\n" + strings.Replace(x, "• Running bash", "• Running bash now", 1),
	} {
		t.Run(name, func(t *testing.T) {
			p, _, err := ReadCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{shifted}})
			if err != nil || p == nil || !p.Answerable || p.Fingerprint == inspected.Fingerprint || p.RequestKey != inspected.RequestKey {
				t.Fatalf("fixture must be the same request at another place: %+v", p)
			}
			target := &fakeCodexApprovalTarget{captures: []string{x, x, shifted}}
			result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{
				VerifyTimeout: 20 * time.Millisecond, PollInterval: time.Millisecond, ExpectedFingerprint: inspected.Fingerprint,
			})
			if err == nil || !result.KeySent || result.Verified || result.NextPromptSeen {
				t.Fatalf("a shifted pending request confirmed the answer: err=%v result=%+v", err, result)
			}
		})
	}
}

func TestReadCodexApprovalPrompt_ReportsClearReads(t *testing.T) {
	for pane, wantClear := range map[string]bool{
		codexIdleComposerFrame: true,
		"• Next steps:\n  1. Notify the team\n\n› Ask Codex to do anything\n\n  gpt-5.4 · ~/work/proj\n": true,
		"• Ran\n\n› old message\n\n• Working (3s • esc to interrupt)\n":                                  false,
		"• Ran\n\n› old message\n":                                          false,
		"• Running\n  3. No, and tell Codex what to do differently (esc)\n": false,
		"": false,
		"• Working (12s • esc to interrupt)\n": false,
	} {
		prompt, clearRead, err := ReadCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
		if err != nil || prompt != nil || clearRead != wantClear {
			t.Errorf("%q: prompt=%+v clear=%v err=%v, want clear=%v", pane, prompt, clearRead, err, wantClear)
		}
	}
}

func TestCodexLiveComposer(t *testing.T) {
	for pane, want := range map[string]bool{
		codexIdleComposerFrame:           true,
		"› \n  gpt-5.4 · /tmp/project\n": true,
		"• Ran\n\n› old message\n\n• Working (3s • esc to interrupt)\n": false,
		"• Ran\n\n› old message\n":                                      false,
		"":                                                              false,
	} {
		if got := codexLiveComposer(pane); got != want {
			t.Errorf("codexLiveComposer(%q) = %v, want %v", pane, got, want)
		}
	}
}

// The same request after a resize: Codex rewraps the reason and an option
// label, so the request text and the whole-capture fingerprint change, but it
// is still the pending request and does not confirm the answer.
func TestApproveCodexPrompt_RewrappedRequestIsStillPending(t *testing.T) {
	capture := realCodexApproval(t)
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{capture}})
	if err != nil || inspected == nil || !inspected.Answerable {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	narrow := strings.Replace(capture, "  Reason: probe approval menu\n", "  Reason: probe approval\n  menu\n", 1)
	narrow = strings.Replace(narrow, "start with `touch /etc/menuprobe` (p)", "start with `touch\n     /etc/menuprobe` (p)", 1)
	p, _, err := ReadCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{narrow}})
	if err != nil || p == nil || !p.Answerable || p.Fingerprint == inspected.Fingerprint || p.Question == inspected.Question {
		t.Fatalf("fixture must be the same request rewrapped: %+v", p)
	}
	target := &fakeCodexApprovalTarget{captures: []string{capture, capture, narrow}}
	result, err := ApproveCodexPrompt(target, "1", CodexApprovalOptions{
		VerifyTimeout: 20 * time.Millisecond, PollInterval: time.Millisecond, ExpectedFingerprint: inspected.Fingerprint,
	})
	if err == nil || !result.KeySent || result.Verified || result.NextPromptSeen {
		t.Fatalf("a rewrapped pending request confirmed the answer: err=%v result=%+v", err, result)
	}
}

// Each check of codexApprovalRequest refuses one shape on its own: in every
// case below all the other checks pass, so dropping the named check makes
// the case answerable. The base box is answerable. Built from the real
// Codex 0.167 capture's history and menu.
func TestCodexApprovalRequest_EachCheckRefusesAlone(t *testing.T) {
	capture := realCodexApproval(t)
	history := capture[:strings.Index(capture, "• Running touch")]
	menu := realCodexMenu(t)
	box := func(anchor, between, afterCommand, menu string) string {
		return history + anchor + "\n\n  " + codexApprovalHeader + "\n\n" + between + "  $ ls\n\n" + afterCommand + menu
	}
	networkMenu := "› 1. Yes, just this once (y)\n  2. Yes, and allow this host for this conversation (a)\n" +
		"  3. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel\n"
	if p, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{box("• Running ls", "  Reason: list files\n\n", "", menu)}}); err != nil || p == nil || !p.Answerable {
		t.Fatalf("base box = %+v, %v; want answerable", p, err)
	}
	for name, pane := range map[string]string{
		// codexApprovalToolRows: an agent reply above the header.
		"tool row": box("• Sure.", "", "", menu),
		// codexCommandMenu: a network box's menu under the command header.
		"command menu": box("• Running ls", "", "", networkMenu),
		// codexCommandBoxRows: a row the command box never draws before "$ ".
		"command box rows": box("• Running ls", "  Server: docs-server\n\n", "", menu),
		// The header-like row count: a second "Do you want to" row.
		"second header-like row": box("• Running ls", "", "  Do you want to proceed?\n\n", menu),
		// codexApprovalForeignRow: Codex clipped the box, the rest of the
		// command is not on screen.
		"clipped box": box("• Running ls", "", "  echo step 1\n  [… 60 lines] ctrl + t view all\n\n", menu),
		// codexApprovalForeignRow: an agent question's progress row between
		// the command and a menu that copies the command menu.
		"question progress row": box("• Running ls", "", "  Question 1/1\n\n", menu),
		// codexApprovalForeignRow: an MCP form's progress row.
		"form progress row": box("• Running ls", "", "  Field 1/2 (1 required unanswered)\n\n", menu),
		// codexApprovalOtherBoxTitles on one row.
		"other box title": box("• Running ls", "", "  docs-server needs your approval.\n\n", menu),
		// codexApprovalOtherBoxTitles only after joining rows: no single row
		// holds the title.
		"other box title wrapped": box("• Running ls", "", "  docs-server needs your\n  approval.\n\n", menu),
	} {
		t.Run(name, func(t *testing.T) {
			if detectCodexApprovalPrompt(pane) == nil {
				t.Fatal("fixture lost the live menu")
			}
			p, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
			if err != nil || p == nil || p.Answerable {
				t.Fatalf("prompt = %+v, err = %v; want not answerable", p, err)
			}
		})
	}
}

func TestCodexApprovalOtherBoxTitles(t *testing.T) {
	for text, want := range map[string]bool{
		"would you like to send input to the existing terminal?":  true,
		"would you like to send input to terminal 42?":            true,
		`do you want to approve network access to "example.com"?`: true,
		"would you like to grant these permissions?":              true,
		"would you like to make the following edits?":             true,
		"docs-server needs your approval.":                        true,
		"would you like to run the following command?":            false,
		"$ ls -la": false,
	} {
		if got := codexApprovalOtherBox(text); got != want {
			t.Errorf("codexApprovalOtherBox(%q) = %v, want %v", text, got, want)
		}
	}
}

// TestCodexOverlayTitlesAreRefused reads every numbered-menu overlay of
// Codex rust-v0.167.2 (testdata/codex-overlays-0.167.2.txt) and checks that
// only the command box is answerable. Every other overlay is drawn in the
// worst place: right below a "• Running ..." row holding a copy of the
// command header and a command, with its own title and menu. It must not be
// answerable. An overlay whose menu the command box could also draw can only
// be told apart by its title, so that title must be in
// codexApprovalOtherBoxTitles: a regenerated list with a new such box fails
// here until the title is added.
func TestCodexOverlayTitlesAreRefused(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "codex-overlays-0.167.2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	capture := realCodexApproval(t)
	history := capture[:strings.Index(capture, "• Running touch")]
	placeholder := regexp.MustCompile(`\{[^{}]*\}`)
	menuRows := func(labels []string) string {
		var b strings.Builder
		for i, label := range labels {
			cursor := "  "
			if i == 0 {
				cursor = "› "
			}
			b.WriteString(cursor + strconv.Itoa(i+1) + ". " + label + "\n")
		}
		return b.String() + "\n  Press enter to confirm or esc to cancel\n"
	}
	commandSeen, entries := false, 0
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			t.Fatalf("malformed line %q", line)
		}
		entries++
		title := placeholder.ReplaceAllString(fields[1], "sample")
		labels := strings.Split(fields[2], " | ")
		options := make([]codexApprovalOption, len(labels))
		for i, label := range labels {
			options[i] = codexApprovalOption{number: i + 1, label: label}
		}
		t.Run(fields[0]+" "+fields[1], func(t *testing.T) {
			if fields[1] == codexApprovalHeader {
				commandSeen = true
				pane := history + "• Running ls\n\n  " + title + "\n\n  $ ls\n\n" + menuRows(labels)
				if p, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}}); err != nil || p == nil || !p.Answerable {
					t.Fatalf("the command box = %+v, %v; want answerable", p, err)
				}
				return
			}
			pane := history + "• Running ls\n  " + codexApprovalHeader + "\n\n  $ ls\n\n  " + title + "\n\n" + menuRows(labels)
			if p, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}}); err != nil || (p != nil && p.Answerable) {
				t.Fatalf("overlay below a copied command header = %+v, %v; want not answerable", p, err)
			}
			if codexCommandMenu(options) && !codexApprovalOtherBox(strings.ToLower(title)) {
				t.Fatalf("%q has a menu the command box draws; add its title to codexApprovalOtherBoxTitles", fields[1])
			}
		})
	}
	if !commandSeen || entries < 2 {
		t.Fatalf("overlay list has no command box or too few entries (%d)", entries)
	}
}
