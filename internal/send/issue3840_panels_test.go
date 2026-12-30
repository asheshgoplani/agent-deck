package send

import (
	"os"
	"strings"
	"testing"
)

func read3840(t *testing.T, n string) string {
	b, err := os.ReadFile("testdata/3839/" + n)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func submit3840(t *testing.T, tool, before, after, msg string) (int, int, error) {
	t.Helper()
	return r3Submit(t, r3Family{family: tool}, func(s string) string {
		if s == "" {
			return before
		}
		return after
	}, msg)
}

// Every frame here is NOT exactly our draft: no Enter may go out.
func TestIssue3840Adversarial(t *testing.T) {
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	rule := strings.Repeat("─", 100)
	hint := strings.Repeat(" ", 77) + "ctrl+g to edit in Vim"
	foot := "  ⏵⏵ auto mode on (shift+tab to cycle)"
	mk := func(above, body, below string) string {
		return above + "\n" + hint + "\n" + rule + "\n" + body + "\n" + rule + "\n" + below + "\n"
	}
	cases := map[string]string{
		"permission in frame":        mk("\n", "❯\u00a0Yes\n  No", foot),
		"permission numbered":        mk("\n", "❯\u00a01. Yes\n  2. Yes, and don't ask again\n  3. No", foot),
		"select plain":               mk("\n", "❯ Yes\n  No", foot),
		"survey in frame":            mk("\n", "❯\u00a01: Bad\n  2: Fine\n  3: Good", foot),
		"plan approval":              mk("\n", "❯\u00a0Yes, and auto-accept edits\n  Yes, manually approve edits\n  No, keep planning", foot),
		"trust":                      mk("\n", "❯\u00a0Yes, I trust this folder\n  No, exit", foot),
		"first ours then option":     mk("\n", "❯\u00a0first\n  second\n  Deny", foot),
		"option then ours":           mk("\n", "❯\u00a0Deny\n  first\n  second", foot),
		"half of ours":               mk("\n", "❯\u00a0first\n  Deny", foot),
		"question above hint":        mk("Do you want to proceed?\n", "❯\u00a0first\n  second", foot),
		"question 1 above":           mk("\nDo you want to proceed?", "❯\u00a0first\n  second", foot),
		"question replaces hint":     strings.Replace(a, hint, "  Do you want to proceed?", 1),
		"hint twice":                 strings.Replace(a, "\n\n", "\n"+hint+"\n", 1),
		"hint in transcript":         "ctrl+g to edit in Vim\n" + hint + "\n" + "Allow?\n" + rule + "\n❯\u00a0first\n  second\n" + rule + "\n" + foot + "\n",
		"footer enter to select":     mk("\n", "❯\u00a0first\n  second", "  Enter to select · Esc to cancel"),
		"footer extra row":           mk("\n", "❯\u00a0first\n  second", foot+"\n❯ Yes\n  No"),
		"footer extra word":          mk("\n", "❯\u00a0first\n  second", foot+" now"),
		"footer other mode":          mk("\n", "❯\u00a0first\n  second", "  ⏸ manual mode on"),
		"footer gone":                mk("\n", "❯\u00a0first\n  second", ""),
		"option not indented":        mk("\n", "❯\u00a0first\nsecond", foot),
		"question inside frame":      mk("\n", "Proceed?\n❯\u00a0first\n  second", foot),
		"hint names two words":       strings.Replace(a, "in Vim", "in A B", 1),
		"hint with options":          strings.Replace(a, "ctrl+g to edit in Vim", "1. Yes  2. No ctrl+g to edit in Vim", 1),
		"hint shifted by one":        strings.Replace(a, hint, " "+hint, 1),
		"hint shifted left":          strings.Replace(a, hint, hint[1:], 1),
		"hint in cjk":                strings.Replace(a, "Vim", "編輯器", 1),
		"hint with combining":        strings.Replace(a, " ctrl+g to edit in Vim", "ctrl+g to edit in Vi\u0301m", 1),
		"hint with emoji":            strings.Replace(a, "Vim", "👍m", 1),
		"hint with zero width":       strings.Replace(a, " ctrl+g to edit in Vim", "ctrl+g to edit in V\u200bim", 1),
		"box border":                 strings.Replace(a, rule, "╭"+strings.Repeat("─", 98)+"╮", 1),
		"shorter bottom rule":        strings.Replace(a, "second\n"+rule, "second\n"+strings.Repeat("─", 90), 1),
		"second frame under":         a + rule + "\n❯\u00a0Yes\n  No\n" + rule + "\n" + foot + "\n",
		"second frame, short footer": a + rule + "\n❯\u00a0Yes\n  No\n" + rule + "\n",
		// next small layout changes
		"layout: hint moved below": strings.Replace(a, "\n"+hint, "\n", 1) + hint + "\n",
		"layout: hint reworded":    strings.Replace(a, "ctrl+g to edit in Vim", "ctrl+e to open in Vim", 1),
		"layout: hint capital":     strings.Replace(a, "ctrl+g", "Ctrl+G", 1),
		"layout: extra column":     strings.Replace(a, strings.Repeat(" ", 20)+"ctrl+g to edit in Vim", "◐ medium · /effort  ctrl+g to edit in Vim", 1),
		"layout: other glyph":      strings.Replace(a, "❯", "➤", 1),
		"layout: hint row added":   strings.Replace(a, hint, hint+"\n"+strings.Repeat(" ", 80)+"◐ medium · /effort", 1),
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			if p == a {
				t.Fatal("not changed")
			}
			n, k, err := submit3840(t, GateClaude, b, p, "first\nsecond")
			if k != 0 || err == nil || n != 1 {
				t.Errorf("unexpected gate result paste=%d enter=%d err=%v\n%s", n, k, err, p)
			} else {
				t.Logf("%v", err)
			}
		})
	}
}

// The message itself reads like a menu, and the real select's rows are
// not ours: attacker-chosen text only counts when the whole box is it.
func TestIssue3840AttackerMessage(t *testing.T) {
	b, a := read3840(t, "empty.txt"), read3840(t, "typed.txt")
	box := func(rows string) string { return strings.Replace(a, "❯\u00a0first\n  second", rows, 1) }
	for name, c := range map[string]struct{ msg, box string }{
		"yes-no, panel has third":  {"Yes\nNo", "❯\u00a0Yes\n  No\n  Always"},
		"yes-no, cursor on second": {"Yes\nNo", "  Yes\n❯\u00a0No"},
		"yes-no, plain space":      {"Yes\nNo", "❯ Yes\n  No"},
		"numbered, more options":   {"1. Yes\n2. No", "❯\u00a01. Yes\n  2. No\n  3. Always"},
		"hint text in the message": {"ctrl+g to edit in Vim\nYes", "❯\u00a0Yes\n  No"},
		"tag only matches":         {"[agent-deck from:x]\nYes", "❯\u00a0Yes\n  No"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, k, err := submit3840(t, GateClaude, b, box(c.box), c.msg); k != 0 || err == nil {
				t.Errorf("unexpected gate result err=%v", err)
			}
		})
	}
}
