package modelchecktest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/slashcmd"
)

type entry struct {
	label   string
	version string
	desc    string
}

var claude21355Picker = []entry{
	{"Default (recommended)", "Opus 5.6 (default)", "Use the default model (currently Opus 5.6) · $4/$20 per Mtok"},
	{"Opus", "Opus 5.6", "Opus 5.6 · For complex work and everyday tasks · $4/$20 per Mtok"},
	{"Fable", "Fable 5.2", "Fable 5.2 · For your toughest challenges · $8/$40 per Mtok"},
	{"Sonnet", "Sonnet 5.6", "Sonnet 5.6 · Most efficient for simpler tasks · $2/$10 per Mtok"},
	{"Haiku", "Haiku 5.5", "Haiku 5.5 · Fastest for quick answers · $0.10/$0.50 per Mtok"},
}

// claude21355Pane simulates Claude Code 2.1.355's family-only /model picker
// and versioned session-only confirmation echo using only the exported
// slashcmd.Pane surface present on main.
type claude21355Pane struct {
	composer   string
	transcript []string
	picker     bool
	pickerSel  int
	model      string
}

func (p *claude21355Pane) CapturePaneFresh() (string, error) {
	div := strings.Repeat("─", 120)
	lines := []string{
		"\x1b[38;5;174m ▐\x1b[48;5;16m▛███▛█\x1b[39m\x1b[49m   \x1b[1mClaude\x1b[0m \x1b[1mCode\x1b[0m \x1b[38;5;248mv2.1.355\x1b[39m",
		fmt.Sprintf("\x1b[38;5;174m▝▜\x1b[48;5;16m█████\x1b[49m█▀\x1b[39m  \x1b[38;5;248m%s · API Usage Billing\x1b[39m", p.model),
		"\x1b[38;5;174m ▝▝\x1b[39m   \x1b[38;5;174m▝▝\x1b[39m   \x1b[38;5;248m/work\x1b[39m",
	}
	lines = append(lines, p.transcript...)
	if p.picker {
		lines = append(lines,
			"\x1b[49m"+div,
			"  \x1b[1mSelect model\x1b[0m",
			"  \x1b[38;5;248mYour pick is the default for new sessions. For other models, use --model.\x1b[39m",
		)
		for i, e := range claude21355Picker {
			prefix := "    "
			if i == p.pickerSel {
				prefix = "  \x1b[38;5;153m❯\x1b[39m "
			}
			label := e.label
			if i == 0 {
				label += " \x1b[38;5;114m✔\x1b[39m"
			}
			pad := "  "
			if n := 25 - len(e.label); n > 2 {
				pad = strings.Repeat(" ", n)
			}
			lines = append(lines, fmt.Sprintf("%s\x1b[38;5;248m%d. \x1b[39m%s%s\x1b[38;5;248m%s\x1b[39m", prefix, i+1, label, pad, e.desc))
		}
		lines = append(lines,
			"  \x1b[38;5;248m↑/↓ to navigate · s to use this session only · enter to save · esc to cancel\x1b[39m",
		)
		return strings.Join(lines, "\n"), nil
	}
	lines = append(lines,
		"\x1b[38;5;244m"+div,
		"\x1b[39m❯\u00a0"+p.composer,
		"\x1b[38;5;244m"+div,
		"\x1b[39m  \x1b[38;5;220m⏵⏵ auto mode on\x1b[38;5;248m (shift+tab to cycle)\x1b[39m",
	)
	return strings.Join(lines, "\n"), nil
}

func (p *claude21355Pane) SendKeys(text string) error {
	if p.picker && text == "s" {
		p.picker = false
		chosen := claude21355Picker[p.pickerSel]
		p.model = chosen.version
		p.transcript = append(p.transcript,
			fmt.Sprintf("\x1b[38;5;248m\x1b[49m  ⎿ \u00a0\x1b[39mSet model to \x1b[38;5;153m%s\x1b[39m for this session only", chosen.version))
		return nil
	}
	p.composer += text
	return nil
}

func (p *claude21355Pane) SendNamedKey(key string) error {
	switch key {
	case "Down":
		if p.picker {
			p.pickerSel = (p.pickerSel + 1) % len(claude21355Picker)
		}
	case "Up":
		if p.picker {
			p.pickerSel = (p.pickerSel + len(claude21355Picker) - 1) % len(claude21355Picker)
		}
	case "Escape":
		p.picker = false
	case "C-u":
		p.composer = ""
	case "Enter":
		if strings.TrimSpace(p.composer) == "/model" {
			p.composer = ""
			p.transcript = append(p.transcript, "\x1b[38;5;248m\x1b[48;5;236m❯\x1b[39m \x1b[38;5;231m/model\x1b[39m")
			p.picker = true
			p.pickerSel = 0
		}
	}
	return nil
}

// TestSlashcmdClaude21355FamilyOnlyPickerModelSwitch verifies that /model opus
// (and the other family aliases) succeeds against Claude Code 2.1.355's
// family-only picker labels when Claude echoes the resolved version.
func TestSlashcmdClaude21355FamilyOnlyPickerModelSwitch(t *testing.T) {
	opts := slashcmd.Options{
		Timeout:  2 * time.Second,
		TypeWait: 20 * time.Millisecond,
		Poll:     time.Millisecond,
		Settle:   time.Millisecond,
	}
	for _, tc := range []struct {
		arg       string
		wantAfter string
	}{
		{"opus", "Opus 5.6"},
		{"fable", "Fable 5.2"},
		{"sonnet", "Sonnet 5.6"},
		{"haiku", "Haiku 5.5"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			pane := &claude21355Pane{model: "Opus 5.6"}
			cmd, err := slashcmd.Parse("/model " + tc.arg)
			if err != nil {
				t.Fatalf("Parse(/model %s): %v", tc.arg, err)
			}
			res := slashcmd.Run(pane, cmd, opts)
			if !res.OK || res.After != tc.wantAfter {
				t.Fatalf("/model %s: want OK=true After=%q, got OK=%v Code=%q After=%q Error=%q Evidence=%v",
					tc.arg, tc.wantAfter, res.OK, res.Code, res.After, res.Error, res.Evidence)
			}
			if !strings.Contains(strings.Join(res.Evidence, " "), "for this session only") {
				t.Fatalf("/model %s: missing session-only evidence: %v", tc.arg, res.Evidence)
			}
		})
	}
}
