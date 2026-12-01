package send

import (
	"os"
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
