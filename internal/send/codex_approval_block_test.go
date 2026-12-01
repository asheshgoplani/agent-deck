package send

import (
	"os"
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

// longCodexApproval is a request whose command runs over 12 lines, so its
// first line is outside the detector's 12-line context window.
func longCodexApproval(firstLine string) string {
	var b strings.Builder
	b.WriteString("• Running bash\n\n  Would you like to run the following command?\n\n  Reason: cleanup\n\n")
	b.WriteString("  $ " + firstLine + "\n")
	for i := 0; i < 14; i++ {
		b.WriteString("      echo step " + string(rune('a'+i)) + "\n")
	}
	b.WriteString("  EOF\n\n")
	return b.String() + codexApprovalMenu
}

func TestParseCodexApprovalBlock(t *testing.T) {
	fixture, err := os.ReadFile("../../cmd/agent-deck/testdata/issue3085/terra-approval.txt")
	if err != nil {
		t.Fatal(err)
	}
	injected := "  Would you like to run the following command?\n\n  $ cat <<EOF\n  1. No, and tell Codex what to do differently (esc)\n  2. Yes, proceed (y)\n  EOF\n\n" + codexApprovalMenu
	for _, tc := range []struct {
		name         string
		pane         string
		wantQuestion []string
		wantOptions  []string
	}{
		{
			name:         "real Codex 0.167 capture",
			pane:         tmux.StripANSI(string(fixture)),
			wantQuestion: []string{"Would you like to run the following command?", "Environment: local", "Reason: probe approval menu", "$ touch /etc/menuprobe"},
			wantOptions:  []string{"Yes, proceed (y)", "Yes, and don't ask again for commands that start with `touch /etc/menuprobe` (p)", "No, and tell Codex what to do differently (esc)"},
		},
		{
			name:         "command over 12 lines",
			pane:         longCodexApproval("bash <<'EOF' # first line"),
			wantQuestion: []string{"Would you like to run the following command?", "$ bash <<'EOF' # first line", "    echo step a", "    echo step n", "EOF"},
			wantOptions:  []string{"Yes, proceed (y)", "Yes, and don't ask again for commands that start with `bash` (p)", "No, and tell Codex what to do differently (esc)"},
		},
		{
			name:         "command lines that look like options",
			pane:         injected,
			wantQuestion: []string{"$ cat <<EOF", "1. No, and tell Codex what to do differently (esc)", "2. Yes, proceed (y)"},
			wantOptions:  []string{"Yes, proceed (y)", "Yes, and don't ask again for commands that start with `bash` (p)", "No, and tell Codex what to do differently (esc)"},
		},
		{
			name:        "wrapped option label",
			pane:        "  Would you like to make the following edits?\n\n  M src/a.go\n\n› 1. Yes, proceed (y)\n  2. Yes, and don't ask again for these\n     files (a)\n  3. No, and tell Codex what to do differently (esc)\n",
			wantOptions: []string{"Yes, proceed (y)", "Yes, and don't ask again for these files (a)", "No, and tell Codex what to do differently (esc)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := parseCodexApprovalBlock(tc.pane)
			if block == nil {
				t.Fatal("block not read")
			}
			for _, want := range tc.wantQuestion {
				if !strings.Contains(block.question, want) {
					t.Fatalf("question lacks %q:\n%s", want, block.question)
				}
			}
			if !strings.HasPrefix(block.question, "Would you like to") {
				t.Fatalf("question does not start at the header:\n%s", block.question)
			}
			var labels []string
			for i, option := range block.options {
				if option.number != i+1 {
					t.Fatalf("options = %+v", block.options)
				}
				labels = append(labels, option.label)
			}
			if strings.Join(labels, "|") != strings.Join(tc.wantOptions, "|") {
				t.Fatalf("options = %q, want %q", labels, tc.wantOptions)
			}
		})
	}
}

func TestParseCodexApprovalBlockRefuses(t *testing.T) {
	header := "  Would you like to run the following command?\n\n  $ make\n\n"
	for name, pane := range map[string]string{
		"no header":                 "  $ make\n\n" + codexApprovalMenu,
		"unknown header":            "  Would you like to do something else?\n\n  $ make\n\n" + codexApprovalMenu,
		"two headers":               header + "  Would you like to run the following command?\n\n" + codexApprovalMenu,
		"option-like lines abut":    "  Would you like to run the following command?\n\n  $ cat <<EOF\n  1. No, stop\n" + codexApprovalMenu,
		"numbers repeat":            header + "› 1. Yes, proceed (y)\n  1. Yes, again (p)\n  2. No, and tell Codex (esc)\n",
		"numbers out of order":      header + "› 1. Yes, proceed (y)\n  3. Yes, always (p)\n  2. No, and tell Codex (esc)\n",
		"numbers do not start at 1": header + "› 2. Yes, proceed (y)\n  3. No, and tell Codex (esc)\n",
		"no negative option":        header + "› 1. Yes, proceed (y)\n  2. Yes, always (p)\n",
	} {
		t.Run(name, func(t *testing.T) {
			if block := parseCodexApprovalBlock(pane); block != nil {
				t.Fatalf("read %+v, want nothing", block)
			}
		})
	}
}

func TestParseCodexApprovalBlockFingerprintsWholeRequest(t *testing.T) {
	a := parseCodexApprovalBlock(longCodexApproval("rm -rf /tmp/a <<'EOF'"))
	b := parseCodexApprovalBlock(longCodexApproval("rm -rf /tmp/b <<'EOF'"))
	if a == nil || b == nil || a.fingerprint == b.fingerprint {
		t.Fatalf("requests that differ in their first line share a fingerprint: %+v %+v", a, b)
	}
	highlight := strings.Replace(strings.Replace(longCodexApproval("rm -rf /tmp/a <<'EOF'"), "› 1.", "  1.", 1), "  2. Yes, and", "› 2. Yes, and", 1)
	if c := parseCodexApprovalBlock(highlight); c == nil || c.fingerprint != a.fingerprint {
		t.Fatalf("moving the highlight changed the fingerprint: %+v", c)
	}
}

func TestApproveCodexPrompt_ExpectedFingerprintCoversWholeRequest(t *testing.T) {
	x, y := longCodexApproval("rm -rf /tmp/a <<'EOF'"), longCodexApproval("rm -rf /tmp/b <<'EOF'")
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{x}})
	if err != nil || inspected == nil || !inspected.Answerable {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	if detectCodexApprovalPrompt(x).fingerprint != detectCodexApprovalPrompt(y).fingerprint {
		t.Fatal("fixture does not reach past the detector's context window")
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
	pane := "  $ make\n\n" + codexApprovalMenu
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

func TestParseCodexApprovalBlockKeepsInnerWhitespace(t *testing.T) {
	pane := func(command string) string {
		return "  Would you like to run the following command?\n\n  $ " + command + "\n\n" + codexApprovalMenu
	}
	one, two := parseCodexApprovalBlock(pane("printf 'a b'")), parseCodexApprovalBlock(pane("printf 'a  b'"))
	if one == nil || two == nil || one.fingerprint == two.fingerprint {
		t.Fatalf("commands that differ in inner spacing share a fingerprint: %+v %+v", one, two)
	}
	if !strings.Contains(two.question, "$ printf 'a  b'") {
		t.Fatalf("question lost inner spacing:\n%s", two.question)
	}
	indented := "  " + strings.ReplaceAll(pane("printf 'a  b'"), "\n", "\n  ")
	if moved := parseCodexApprovalBlock(indented); moved == nil || moved.fingerprint != two.fingerprint {
		t.Fatalf("the overlay's own indent changed the fingerprint: %+v", moved)
	}
}

func TestApproveCodexPrompt_ExpectedFingerprintConfirmsOnlyFromFullReads(t *testing.T) {
	x := longCodexApproval("rm -rf /tmp/a <<'EOF'")
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{x}})
	if err != nil || inspected == nil {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	partial := "  $ something else\n\n" + codexApprovalMenu
	other := longCodexApproval("rm -rf /tmp/b <<'EOF'")
	for _, tc := range []struct {
		name         string
		after        []string
		wantVerified bool
		wantNext     bool
	}{
		{name: "partial frame with another detector fingerprint", after: []string{partial}},
		{name: "one empty read, then the prompt again", after: []string{"", x}},
		{name: "two empty reads", after: []string{"", ""}, wantVerified: true},
		{name: "header and the selected row only", after: []string{"  Would you like to run the following command?\n\n› 1. Yes, proceed (y)\n"}},
		{name: "a lone Yes or No row", after: []string{"  2. No, and tell Codex what to do differently (esc)\n"}},
		{name: "two reads of an ordinary numbered list", after: []string{"• Next steps:\n  1. Install deps\n  2. Run tests\n"}, wantVerified: true},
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

func TestApproveCodexPrompt_ExpectedFingerprintChoosesFromTheStrictMenu(t *testing.T) {
	pane := "  Would you like to run the following command?\n\n  $ cat <<EOF\n  1. No, and tell Codex what to do differently (esc)\n  2. Yes, proceed (y)\n  EOF\n\n" + codexApprovalMenu
	inspected, err := InspectCodexApprovalPrompt(&fakeCodexApprovalTarget{captures: []string{pane}})
	if err != nil || inspected == nil || !inspected.Answerable {
		t.Fatalf("inspect: %+v %v", inspected, err)
	}
	for choice, want := range map[string]struct {
		number int
		label  string
	}{
		"1":    {1, "Yes, proceed (y)"},
		"3":    {3, "No, and tell Codex what to do differently (esc)"},
		"once": {1, "Yes, proceed (y)"},
	} {
		target := &fakeCodexApprovalTarget{captures: []string{pane, pane, ""}}
		result, err := ApproveCodexPrompt(target, choice, CodexApprovalOptions{
			VerifyTimeout: 20 * time.Millisecond, PollInterval: time.Millisecond, ExpectedFingerprint: inspected.Fingerprint,
		})
		if err != nil || result.OptionNumber != want.number || result.OptionLabel != want.label || strings.Join(target.sent, ",") != strconv.Itoa(want.number) {
			t.Fatalf("choice %s: err=%v result=%+v sent=%v, want %+v", choice, err, result, target.sent, want)
		}
	}
}

func TestCodexApprovalOverlayVisible(t *testing.T) {
	for pane, want := range map[string]bool{
		"": false,
		"• Done.\n  1. Install deps\n  2. Run tests\n":     false,
		"› \n  gpt-5.4 · /tmp/project\n":                   false,
		"  Would you like to run the following command?\n": true,
		"› 1. Yes, proceed (y)\n":                          true,
		"  3. No, and tell Codex (esc)\n":                  true,
		"  2. Yes, and don't ask again (p)\n":              true,
	} {
		if got := codexApprovalOverlayVisible(pane); got != want {
			t.Errorf("codexApprovalOverlayVisible(%q) = %v, want %v", pane, got, want)
		}
	}
}
