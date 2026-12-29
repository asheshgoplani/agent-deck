package send

import (
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/mattn/go-runewidth"
)

func TestPiSidebarComposer(t *testing.T) {
	fastInput(t)
	rule := strings.Repeat("─", 32)
	row := func(s string) string { return s + strings.Repeat(" ", 32-runewidth.StringWidth(s)) + "│" }
	border := rule + "│"
	box := func(text string) string { return border + "\n" + row(text) + "\n" + border }
	const msg = "check build"
	const footer = "\n~/src/project\n0.0%/128k (auto)\n"
	for name, frame := range map[string]func(string) string{
		"plain":  func(s string) string { return rule + "\n" + s + "\n" + rule },
		"column": box,
	} {
		t.Run(name, func(t *testing.T) {
			pane := &boxPane{before: frame("") + footer, after: frame(msg) + footer}
			if err := sendTo(pane, "pi", msg); err != nil || len(pane.sent) != 2 || pane.sent[1] != "Enter" {
				t.Errorf("send = %v, %v", pane.sent, err)
			}
			if draft, visible := PiComposerDraft(pane.after, nil); !visible || draft != msg {
				t.Errorf("draft = %q, visible = %v", draft, visible)
			}
			if !piStillHolds(pane.after, squash(msg)) || piStillHolds(pane.before, squash(msg)) {
				t.Error("wrong post-Enter state")
			}
			if name == "plain" && !tmux.PiInputHolds(pane.after, func(rows []string) bool { return len(rows) == 1 && strings.TrimSpace(rows[0]) == msg }) {
				t.Error("composer rows missing or include the column")
			}
		})
	}
	for name, frame := range map[string]string{
		"draft":                          box("my draft"),
		"question":                       box("Choose an option"),
		"approval":                       box("Approve? [y/n]"),
		"no box":                         strings.Repeat("Select an option\n", 30),
		"partial":                        border + "\n" + row("") + "\n" + rule,
		"shifted":                        border + "\n │\n" + border,
		"missing divider":                border + "\n\n" + border,
		"sidebar text":                   border + "\n" + row("") + "Approve?\n" + border,
		"decorated box with draft below": box("") + "\n" + row("Approve?"),
		"stale before partial":           rule + "\n\n" + rule + "\n" + border + "\n" + row("Approve?") + "\n" + rule,
		"shifted lower":                  border + "\n" + row("") + "\n" + rule + "─│",
		"sidebar on border":              border + "request\n" + row("") + "\n" + border,
		"stale box":                      rule + "\n\n" + box("draft"),
		"stale before incomplete":        rule + "\n\n" + border + "\n" + row("Approve?"),
	} {
		t.Run(name, func(t *testing.T) {
			pane := &boxPane{before: frame + footer, after: box(msg) + footer}
			if err := sendTo(pane, "pi", msg); err == nil || len(pane.sent) != 0 {
				t.Errorf("typed %v, error %v", pane.sent, err)
			}
		})
	}

	for _, after := range []string{rule + "\n" + msg + "\n" + rule, box("[paste #7]"), box("[paste #1 +99 lines]"), box("checkbuild"), box("changed"), box("Approve?"), box(msg) + "\n" + row("Confirm?")} {
		pane := &boxPane{before: box("") + footer, after: after + footer}
		if err := sendTo(pane, "pi", msg); err == nil || len(pane.sent) != 1 || pane.sent[0] != msg {
			t.Errorf("after %q sent %q, error %v", after, pane.sent, err)
		}
	}
}

func TestPiSidebarRedraw(t *testing.T) {
	fastInput(t)
	const msg = "check build"
	const footer = "\n~/src/project\n0.0%/128k (auto)\n"
	rule := strings.Repeat("─", 32)
	row := func(s string) string { return s + strings.Repeat(" ", 32-runewidth.StringWidth(s)) + "│" }
	b := row(rule)
	box := func(s string) string { return b + "\n" + row(s) + "\n" + b }
	plain := func(s string) string { return rule + "\n" + s + "\n" + rule }
	arrow := strings.Repeat("─", 31)
	for name, frame := range map[string]func(string) string{"plain": plain, "sidebar": box} {
		t.Run("short separator "+name, func(t *testing.T) {
			prefix := strings.Repeat("─", 12) + "\nanswer\n"
			p := &boxPane{before: prefix + frame("") + footer, after: prefix + frame(msg) + footer}
			if err := sendTo(p, "pi", msg); err != nil || len(p.sent) != 2 {
				t.Errorf("send %q err %v", p.sent, err)
			}
		})
	}
	t.Run("quoted paste", func(t *testing.T) {
		p := &boxPane{before: box("") + footer, after: box(">quote") + footer}
		if err := sendTo(p, "pi", ">quote"); err != nil || len(p.sent) != 2 {
			t.Errorf("send %q err %v", p.sent, err)
		}
	})
	for name, makeFrame := range map[string]func(string) string{
		"padded-top":    func(s string) string { return row(strings.Repeat("─", 12)) + "\n" + row(s) + "\n" + b },
		"padded-bottom": func(s string) string { return b + "\n" + row(s) + "\n" + row(strings.Repeat("─", 12)) },
		"padded-both": func(s string) string {
			return row(" ──────────") + "\n" + row(s) + "\n" + row(" ──────────")
		},

		"wide-top":            func(s string) string { return rule + "─\nmy draft\n" + box(s) },
		"wide-scroll":         func(s string) string { return "↑" + rule + "\nmy draft\n" + box(s) },
		"plain-bottom-scroll": func(s string) string { return rule + "\n" + s + "\n↓" + arrow },
		"plain-bottom-suffix": func(s string) string { return rule + "\n\n\n" + strings.TrimPrefix(s, "check ") + "\n↓" + arrow },

		"clipped":            func(s string) string { return row("draft") + "\n" + box(s) },
		"mixed-top":          func(s string) string { return rule + "\nmy draft\n" + box(s) },
		"mixed-bottom":       func(s string) string { return b + "\n" + row("my draft") + "\n" + plain(s) },
		"plain-rule":         func(s string) string { return rule + "\nmy draft\n" + plain(s) },
		"plain-scroll-blank": func(s string) string { return "↑" + arrow + "\n\n\n\n" + rule },
		"marker-draft":       func(s string) string { return box(">" + s) },
		"interior-rule":      func(s string) string { return b + "\n" + row("my draft") + "\n" + box(s) },
		"incomplete":         func(s string) string { return box(s) + "\nmy draft" },
		"unknown":            func(s string) string { return box(s) + "\nunrecognized status" },
		"plain-stale":        func(s string) string { return plain(s) + "\n" + row("my draft") },
		"plain-incomplete":   func(s string) string { return plain(s) + "\nmy draft" },
		"scroll-up":          func(s string) string { return "↑" + arrow + "│\n" + row(s) + "\n" + b },
		"scroll-down":        func(s string) string { return b + "\n" + row(s) + "\n↓" + arrow + "│" },
		"blank-scroll": func(s string) string {
			return "↑" + arrow + "│\n" + row("") + "\n" + row("") + "\n" + row(s) + "\n" + b
		},
		"sidebar-below": func(s string) string { return box(s) + "\n" + row("") + "More" },
	} {
		t.Run(name, func(t *testing.T) {
			// Plain-only frames retain the stock reader's behavior. In
			// every case a change from divided to plain must stop Enter.
			var p *boxPane
			if _, _, stock := tmux.PiInputRows(makeFrame("") + footer); !stock && strings.Contains(makeFrame(""), "│") {
				if draft, ok := PiComposerDraft(makeFrame("")+footer, nil); ok && draft == "" {
					t.Error("ambiguous draft read as empty")
				}
				p = &boxPane{before: makeFrame("") + footer, after: box(msg) + footer}
				if err := sendTo(p, "pi", msg); err == nil || len(p.sent) != 0 {
					t.Errorf("before: sent %q err %v", p.sent, err)
				}
			}
			p = &boxPane{before: box("") + footer, after: makeFrame(msg) + footer}
			if err := sendTo(p, "pi", msg); err == nil || len(p.sent) != 1 || p.sent[0] != msg {
				t.Errorf("after: sent %q err %v", p.sent, err)
			}
		})
	}
	for _, text := range []string{"中文", "e\u0301"} {
		t.Run(text, func(t *testing.T) {
			p := &boxPane{before: box("") + footer, after: box(text) + footer}
			if err := sendTo(p, "pi", text); err != nil || len(p.sent) != 2 || p.sent[1] != "Enter" {
				t.Errorf("aligned: sent %q err %v", p.sent, err)
			}
			p = &boxPane{before: box("") + footer, after: strings.Replace(box(text), " │\n", "│\n", 1) + footer}
			if err := sendTo(p, "pi", text); err == nil || len(p.sent) != 1 {
				t.Errorf("shifted: sent %q err %v", p.sent, err)
			}
		})
	}
}

func TestPiSidebarCompatibility(t *testing.T) {
	fastInput(t)
	data, err := os.ReadFile("../tmux/testdata/pane_status/pi-issue2948-stale-working-banner.txt")
	if err != nil {
		t.Fatal(err)
	}
	rule := strings.Repeat("─", 72)
	const msg = "check build"
	for name, frame := range map[string]func(string) string{
		"stale banner": func(s string) string {
			return strings.Replace(string(data), rule+"\n\n"+rule, rule+"\n"+s+"\n"+rule, 1)
		},
		"table then powerline": func(s string) string {
			return "│ old table │\n Model (Provider) think:med project 0/1.0M (0.0%)\n " + rule + "\n > " + s + "\n " + rule + "\n"
		},
		"widget": func(s string) string {
			return rule + "\n" + s + "\n" + rule + "\n  1 active agent · Async runs 0/∞\n~/work/proj (main)\n↑48k ↓1.9k R310k CH97.1% $0.212 (sub) 6.4%/272k (auto)\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, s := range []string{"", msg} {
				if draft, ok := PiComposerDraft(frame(s), nil); !ok || draft != s {
					t.Errorf("want %q got %q visible=%v", s, draft, ok)
				}
			}
			if name == "table then powerline" {
				// The separate stock prompt gate rejects this custom footer on main.
				// Exercise the readers that support the Powerline marker.
				if ok, _ := piBoxTakes(frame(""), nil); !ok {
					t.Error("empty prompt read as draft")
				}
				if ok, _ := piBoxTakes(frame(msg), &ownText{want: squash(msg)}); !ok {
					t.Error("prompt marker included in paste")
				}
				return
			}
			p := &boxPane{before: frame(""), after: frame(msg)}
			if err := sendTo(p, "pi", msg); err != nil || len(p.sent) != 2 || p.sent[1] != "Enter" {
				t.Errorf("sent %q err %v", p.sent, err)
			}
		})
	}
}

func TestPiPathOnlyFooterAfterEnter(t *testing.T) {
	const msg = "check build"
	rule := strings.Repeat("─", 40)
	for _, divider := range []string{"", "│"} {
		border := rule + divider
		frame := func(text string) string {
			return border + "\n" + text + strings.Repeat(" ", 40-len(text)) + divider + "\n" + border + "\n~/src/project"
		}
		if ok, _ := piBoxTakes(frame(""), nil); divider != "" && ok {
			t.Errorf("path alone authorized typing with divider %q", divider)
		}
		if ok, _ := piBoxTakes(frame(msg), &ownText{text: msg, want: squash(msg)}); divider != "" && ok {
			t.Errorf("path alone authorized Enter with divider %q", divider)
		}
		if _, _, ok := tmux.PiInputRows(frame(msg)); divider != "" && ok {
			t.Errorf("path alone counts as Pi's input box before Enter with divider %q", divider)
		}
		if !piStillHolds(frame(msg), squash(msg)) || piStillHolds(msg+"\n"+frame(""), squash(msg)) {
			t.Errorf("failed to distinguish draft from transcript with divider %q", divider)
		}
	}
}
