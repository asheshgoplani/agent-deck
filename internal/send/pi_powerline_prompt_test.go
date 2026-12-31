package send

import "testing"

func TestPiPowerlinePromptGate(t *testing.T) {
	fastInput(t)
	const rule = "────────────────────────────────────────"
	frame := func(body string) string {
		return rule + "\n" + body + "\n" + rule + "\nmodel | Session $0.00\nbranch | 0/1.0M (0.0%) | MCP: 2 servers enabled\n"
	}
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"empty marker", ">", true},
		{"blank", "", true},
		{"draft", "> unsent draft", false},
		{"two markers are a draft", ">❯", false},
		{"question", "Which option?\n> 1. Yes\n  2. No\nEnter to select", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := &boxPane{before: frame(tc.body), after: frame("> ordinary message")}
			err := sendTo(pane, "pi", "ordinary message")
			if tc.want {
				if err != nil || len(pane.sent) != 2 || pane.sent[0] != "ordinary message" || pane.sent[1] != "Enter" {
					t.Fatalf("sent=%q error=%v", pane.sent, err)
				}
			} else if err == nil || len(pane.sent) != 0 {
				t.Fatalf("sent=%q error=%v; expected refusal before typing", pane.sent, err)
			}
		})
	}
}

func TestPiDraftBeforeRuleRefusesBeforeTyping(t *testing.T) {
	fastInput(t)
	const rule = "──────────────────────────────────────────"
	for name, footer := range map[string]string{
		"stock":     "~/project\n0.0%/1.0M (auto)",
		"powerline": "branch | 0/1.0M (0.0%) | MCP: 2 servers enabled",
	} {
		for kind, top := range map[string]string{
			"plain": rule, "scrolled": "──────────────── ↑ 3 more ────────────────",
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				frame := func(body string) string {
					return top + "\nold unsent draft\n" + rule + "\n" + body + "\n" + rule + "\n" + footer + "\n"
				}
				pane := &boxPane{before: frame(""), after: frame("ordinary message")}
				if err := sendTo(pane, "pi", "ordinary message"); err == nil || len(pane.sent) != 0 {
					t.Fatalf("sent=%q error=%v; expected refusal before typing", pane.sent, err)
				}
			})
		}
	}
}

func TestPiScrolledBlankDraftRefusesBeforeTyping(t *testing.T) {
	fastInput(t)
	const rule = "──────────────────────────────────────────"
	for name, footer := range map[string]string{
		"stock":     "~/project\n0.0%/1.0M (auto)",
		"powerline": "branch | 0/1.0M (0.0%) | MCP: 2 servers enabled",
	} {
		for scroll, borders := range map[string][2]string{
			"top":    {"──────────────── ↑ 3 more ────────────────", rule},
			"bottom": {rule, "↓──────────────────────────────────────────"},
		} {
			t.Run(name+"/"+scroll, func(t *testing.T) {
				frame := func(body string) string {
					return borders[0] + "\n\n\n" + body + "\n" + borders[1] + "\n" + footer + "\n"
				}
				pane := &boxPane{before: frame(""), after: frame("ordinary message")}
				if err := sendTo(pane, "pi", "ordinary message"); err == nil || len(pane.sent) != 0 {
					t.Fatalf("sent=%q error=%v; expected refusal before typing", pane.sent, err)
				}
			})
		}
	}
}
