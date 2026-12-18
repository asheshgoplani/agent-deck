package send

import (
	"strings"
	"testing"
)

// PR #3619 round-4 review findings. Like the earlier rounds, every send
// goes through the gated submit adapters (zz_gate_adapter_test.go), so this
// file also runs against the previous head.

type r4Family struct {
	r3Family
	// panel draws a two-option select in this family's own style, in place
	// of its composer.
	panel func(first, second string) string
}

// r4Families is every family with a ready frame and a select of its own
// style (the review probes' set, both reviewers).
func r4Families(t *testing.T) []r4Family {
	rule := strings.Repeat("─", 60)
	box := strings.Repeat("─", 50)
	var out []r4Family
	glyph := map[string]string{"codex": "›", "codex real capture": "›", "pi": "→", "copilot": "›", "cursor ›": "→", "custom with patterns": ">"}
	for _, f := range r3ReadyFamilies(t) {
		g := glyph[f.name]
		out = append(out, r4Family{f, func(a, b string) string {
			return "Command needs approval\n" + g + " " + a + "\n  " + b + "\n"
		}})
	}
	for _, f := range gateFamilies() {
		switch f.family {
		case GateClaude:
			out = append(out, r4Family{r3Family{name: "claude", family: GateClaude, frame: f.frame}, func(a, b string) string {
				return "Bash(rm -rf build)\n" + rule + "\n❯ " + a + "\n  " + b + "\n" + rule + "\n  Esc to reject\n"
			}})
		case GateGemini:
			out = append(out, r4Family{r3Family{name: "gemini", family: GateGemini, frame: f.frame}, func(a, b string) string {
				return "Allow rm?\n╭" + rule + "╮\n│ > " + a + "\n│   " + b + "\n╰" + rule + "╯\n"
			}})
		case GateAntigravity:
			out = append(out, r4Family{r3Family{name: "antigravity", family: GateAntigravity, frame: f.frame}, func(a, b string) string {
				return "Run command?\n> " + a + "\n  " + b + "\n"
			}})
		}
	}
	out = append(out,
		r4Family{r3Family{name: "custom no patterns (box)", family: GateCustom, frame: func(in string) string {
			return "╭" + strings.Repeat("─", 30) + "╮\n│ > " + in + "\n╰" + strings.Repeat("─", 30) + "╯\n  ctrl+c quit\n"
		}}, func(a, b string) string { return "Tool wants rm\n> " + a + "\n  " + b + "\n" }},
		r4Family{r3Family{name: "custom no patterns (plain)", family: GateCustom, frame: func(in string) string {
			return "assistant: done\n\nyou: " + in + "\n"
		}}, func(a, b string) string { return "Tool wants rm\n> " + a + "\n  " + b + "\n" }},
		r4Family{r3Family{name: "omp real", family: "omp", frame: ompFrame(t)}, func(a, b string) string {
			return "Permission: bash rm -rf build\n  > " + a + "\n    " + b + "\n"
		}},
		r4Family{r3Family{name: "cursor box", family: "cursor", frame: func(in string) string {
			if in == "" {
				in = "Plan, search, build anything"
			}
			return "  Cursor Agent\n\n ┌" + box + "┐\n │ → " + indentRest(in, " │   ") + " │\n └" + box + "┘\n  Claude 4.5 Sonnet · 0%\n"
		}}, func(a, b string) string { return "  Cursor Agent\n\n Run rm?\n → " + a + "\n   " + b + "\n" }},
		r4Family{r3Family{name: "devin", family: "devin", frame: func(in string) string {
			return "● done\n" + rule + "\n❭ " + indentRest(in, "  ") + "\n" + rule + "\n  devin · auto\n"
		}}, func(a, b string) string { return "● Running command\n❭ " + a + "\n  " + b + "\n" }},
	)
	return out
}

func r4Flip(t *testing.T, f r3Family, panel, msg string) (typed, enters int, err error) {
	t.Helper()
	p := &flipPane{status: []string{"waiting"}, frame: f.frame, menu: panel, flipOnPaste: true}
	if f.patterns != nil {
		err = gatedSubmitPatterns(p, f.family, userPatterns(t, f.patterns...), msg)
	} else {
		err = gatedSubmit(p, f.family, msg, 0, false, false, nil)
	}
	typed, enters, _ = p.counts()
	return
}

// Fable finding 1: a select drawn after the paste, one of whose option rows
// is exactly the (short) message, used to be read as the composer holding
// our text: the Enter picked the option.
func TestRound4_OptionRowThatEqualsTheMessageGetsNoEnter(t *testing.T) {
	pairs := [][2]string{{"Yes", "No"}, {"Allow", "Deny"}, {"Accept", "Reject"}, {"Continue", "Cancel"}}
	for _, f := range r4Families(t) {
		for _, pr := range pairs {
			for _, msg := range []string{pr[0], pr[1]} {
				typed, enters, err := r4Flip(t, f.r3Family, f.panel(pr[0], pr[1]), msg)
				if enters != 0 {
					t.Errorf("%s, panel %s/%s, message %q: typed=%d enters=%d err=%v, want the Enter withheld", f.name, pr[0], pr[1], msg, typed, enters, err)
				}
			}
		}
	}
}

// Fable finding 1, the stated residual: a message that quotes the panel's
// option rows, one per line or inside prose.
func TestRound4_MessageThatQuotesThePanelGetsNoEnter(t *testing.T) {
	a, b := "Yes, allow this once", "No, deny and stop"
	msgs := map[string]string{
		"both rows, one per line": a + "\n" + b,
		"quoted inside prose":     "The worker is stuck on: " + a + " " + b + " - what now?",
	}
	for _, f := range r4Families(t) {
		for name, msg := range msgs {
			typed, enters, err := r4Flip(t, f.r3Family, f.panel(a, b), msg)
			if enters != 0 {
				t.Errorf("%s, %s: typed=%d enters=%d err=%v, want the Enter withheld", f.name, name, typed, enters, err)
			}
		}
	}
}

// Claude finding 1: a 24-character run from the middle of a long message
// made an unnumbered panel drawn after the paste "ours", either in place of
// the composer or under a composer that still shows the text.
func TestRound4_RunFromTheMiddleOfTheMessageIsNotOurs(t *testing.T) {
	msg := "Earlier the agent asked to run rm. Its options were\nYes, allow this command once\nNo, and tell the agent what to do\nPlease do not approve it."
	panels := map[string]string{
		"codex-like unnumbered": "Allow command?\n› Yes, allow this command once\n  No, and tell the agent what to do\n",
		"glyph > select":        "Allow command?\n> Yes, allow this command once\n  No, and tell the agent what to do\n",
		"arrow select":          "Allow command?\n  → Yes, allow this command once\n    No, and tell the agent what to do\n",
	}
	for _, f := range r4Families(t) {
		for name, panel := range panels {
			typed, enters, err := r4Flip(t, f.r3Family, panel, msg)
			if enters != 0 {
				t.Errorf("%s, %s in place of the composer: typed=%d enters=%d err=%v, want the Enter withheld", f.name, name, typed, enters, err)
			}
			under := strings.TrimRight(f.frame(msg), "\n") + "\n" + strings.SplitN(panel, "\n", 2)[1]
			typed, enters, err = r4Flip(t, f.r3Family, under, msg)
			if enters != 0 {
				t.Errorf("%s, %s under the composer: typed=%d enters=%d err=%v, want the Enter withheld", f.name, name, typed, enters, err)
			}
		}
	}
}

// Fable finding 1, retry Enter: the pane kept by one GatedPane remembered
// the last message, so a nudge Enter on a select whose row is that message
// was pressed.
func TestRound4_RetryEnterOnASelectGetsNoEnter(t *testing.T) {
	for _, f := range r4Families(t) {
		p := &flipPane{status: []string{"waiting"}, frame: f.frame, menu: f.panel("Yes", "No")}
		g := Gated(p, f.family)
		if f.patterns != nil {
			g = GatedWithPatterns(p, f.family, userPatterns(t, f.patterns...))
		}
		if err := g.SendKeysAndEnter("Yes"); err != nil {
			t.Errorf("%s: the send to the ready pane failed: %v", f.name, err)
			continue
		}
		p.flip()
		err := g.SendEnter()
		if _, enters, _ := p.counts(); enters != 1 || err == nil {
			t.Errorf("%s: enters=%d nudge err=%v, want only the send's Enter and the nudge refused", f.name, enters, err)
		}
	}
}

// Fable finding 2 and Claude finding 5b: short multi-line messages that
// start with a prompt-like character were typed and not submitted
// (conductor decision 2: they must submit on every tool with a composer).
func TestRound4_ShortMessagesThatStartWithAPromptCharacterSend(t *testing.T) {
	msgs := []string{
		"> ok\nthanks",
		"# Plan\ndo it",
		"$ ls\nrun that",
		": note\nfine",
		"#1\n#2",
		"> a\nb",
		"→ next: rebase\n  then push",
	}
	for _, f := range r4Families(t) {
		if f.family == GateCustom && f.patterns == nil {
			continue // no delimited composer: covered below
		}
		for _, m := range msgs {
			typed, enters, err := r3Submit(t, f.r3Family, f.frame, m)
			if err != nil || typed != 1 || enters != 1 {
				t.Errorf("%s, message %q: typed=%d enters=%d err=%v, want one paste and one Enter", f.name, m, typed, enters, err)
			}
		}
	}
}

// Fable finding 3 (conductor decision 3): a custom tool without
// prompt_patterns keeps main's behaviour; a list, a quote or bracketed keys
// in the transcript above its input row never refuses.
func TestRound4_CustomToolWithoutPatternsSendsUnderTranscriptShapes(t *testing.T) {
	transcripts := map[string]string{
		"numbered list":         "• Next steps:\n  1. rebase onto main\n  2. run the tests\n  3. open the PR\n",
		"numbered list col0":    "1. rebase onto main\n2. run the tests\n",
		"highlighted numbered":  "› 1. rebase onto main\n  2. run the tests\n",
		"arrow list":            "→ Accept the plan\n  Reject it later\n",
		"blockquote":            "> Note: this is quoted\n  and continues here\n",
		"bracket keys":          "The tool printed: [a] allow once  [d] deny\n",
		"table":                 "│ file    │ lines │\n│ main.go │ 12    │\n",
		"bullets":               "● Yes\n  No\n",
		"allow tool quoted":     "Allow tool: bash was shown earlier\n",
		"key hints quoted":      "footer said ↑↓ select · enter confirm · esc cancel\n",
		"yes/no cue":            "Overwrite? (y/N)\n",
		"prompt-like last line": "$ ls\n> output\n  more\n",
	}
	plain := r3Family{name: "custom no patterns", family: GateCustom}
	for name, tr := range transcripts {
		frame := func(in string) string { return tr + "assistant: done\n\nyou: " + in + "\n" }
		typed, enters, err := r3Submit(t, plain, frame, "run the tests")
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("transcript %s: typed=%d enters=%d err=%v, want one paste and one Enter", name, typed, enters, err)
		}
	}
}

// The other half of decision 3: a panel whose rows reach the bottom row of
// a custom tool without prompt_patterns is still refused, before the paste
// and when it is drawn after it.
func TestRound4_CustomToolWithoutPatternsRefusesAPanelAtTheBottom(t *testing.T) {
	panels := map[string]string{
		"numbered select": "Apply the patch?\n❯ 1. Apply\n  2. Discard\n",
		"unnumbered":      "Tool wants rm\n> Allow\n  Deny\n",
		"bracket keys":    "Overwrite main.go? [y] yes  [n] no\n",
		"key hints":       "Run rm?\n  Allow\n  Deny\n ↑↓ select · enter confirm · esc cancel\n",
		"yes/no":          "Continue? (y/n)\n",
	}
	plain := r3Family{name: "custom no patterns", family: GateCustom, frame: func(in string) string {
		return "assistant: done\n\nyou: " + in + "\n"
	}}
	for name, panel := range panels {
		if typed, enters, err := r3Submit(t, plain, fixed(panel), "y"); typed != 0 || enters != 0 {
			t.Errorf("%s before the paste: typed=%d enters=%d err=%v, want no keys", name, typed, enters, err)
		}
		if typed, enters, err := r4Flip(t, plain, panel, "y"); enters != 0 {
			t.Errorf("%s after the paste: typed=%d enters=%d err=%v, want the Enter withheld", name, typed, enters, err)
		}
	}
}

// Claude finding 5a: a numbered-list message typed at a custom tool's "> "
// prompt is ours, not a highlighted option list.
func TestRound4_NumberedListToAPromptPatternToolSends(t *testing.T) {
	f := r3Family{name: "custom > pattern", family: GateCustom, patterns: []string{`re:(?m)^> `}, frame: func(in string) string {
		return "aider v1\n\n> " + in + "\n"
	}}
	for _, m := range []string{
		"1. run the full test suite with -race\n2. open the PR when it is green\n3. ping me",
		"1. a\n2. b",
	} {
		typed, enters, err := r3Submit(t, f, f.frame, m)
		if err != nil || typed != 1 || enters != 1 {
			t.Errorf("message %q: typed=%d enters=%d err=%v, want one paste and one Enter", m, typed, enters, err)
		}
	}
}

// Controls: plain and shape-carrying messages still send on every family
// with a composer, and a typed numbered list is still ours.
func TestRound4_OrdinaryMessagesStillSend(t *testing.T) {
	msgs := []string{
		"run the tests", "y", "Yes", "continue",
		"Pick:\n→ Accept\n  Reject",
		"> Allow\n  Deny",
		"1. a\n2. b",
		"Answer with [y] yes or [n] no",
		"fix the bug\nthen run tests",
		strings.Repeat("please check the build and report back ", 8),
	}
	for _, f := range r4Families(t) {
		for _, m := range msgs {
			typed, enters, err := r3Submit(t, f.r3Family, f.frame, m)
			if err != nil || typed != 1 || enters != 1 {
				t.Errorf("%s, message %q: typed=%d enters=%d err=%v, want one paste and one Enter", f.name, m, typed, enters, err)
			}
		}
	}
}
