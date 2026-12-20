package send

import (
	"fmt"
	"strings"
	"testing"
)

const (
	tallRule  = "────────────────\n"
	tallTasks = "  ● [16:57:58] 25m timer running\n" + tallRule
	tallPlain = "? for shortcuts\n"
	// The queued hint on the fourth of seven footer rows, the highest the
	// detector reads as ready.
	tallQueued = "esc to cancel\nworking\nworking\nPress up to edit queued messages\n? for shortcuts\ntip\ntip\n"
)

// tallLabels are the ways an option may read: short, longer than optionLabel
// takes, with separators or columns, and with a blank row between options.
var tallLabels = []string{
	"Project %d",
	"/home/trader/worktrees/fix-agent-deck-antigravity-readiness-%d",
	"/home/trader/" + strings.Repeat("long-directory-name/", 5) + "%d",
	"Model %d · fast",
	"project-%d      main      2 days ago",
	"Project %d\n",
}

// tallMenu is an Antigravity pane with a menu of n options in the composer
// frame, the cursor on option cursor (from 0). label is a tallLabels entry.
func tallMenu(label string, n, cursor int, title, under, footer string) string {
	var b strings.Builder
	b.WriteString(tallRule + title)
	for i := 0; i < n; i++ {
		glyph := "  "
		if i == cursor {
			glyph = "> "
		}
		b.WriteString(glyph + strings.ReplaceAll(label, "%d", fmt.Sprint(i)) + "\n")
	}
	return b.String() + tallRule + under + footer
}

// A menu in the composer frame is refused at every height and cursor
// position, also when it is taller than bottomFrame's 16-row scan.
func TestAntigravityTallMenuRefused(t *testing.T) {
	for _, under := range []string{"", tallTasks} {
		for _, footer := range []string{tallPlain, tallQueued} {
			// The frame and footer alone are ready, so the refusals below
			// are not the footer's.
			if !ComposerAtInput(GateAntigravity, tallRule+">\n"+tallRule+under+footer) {
				t.Fatalf("an empty composer is refused: timer %v, footer %q", under != "", footer)
			}
			for _, label := range tallLabels {
				// Under the footer, where only three rows still read as ready.
				for n := 2; n <= 3; n++ {
					for cursor := 0; cursor < n; cursor++ {
						menu := strings.ReplaceAll(tallMenu(label, n, cursor, "", "", ""), tallRule, "")
						if ComposerAtInput(GateAntigravity, tallRule+">\n"+tallRule+under+tallPlain+menu) {
							t.Errorf("reads as an input prompt under the footer: label %q, %d options, cursor %d, timer %v", label, n, cursor, under != "")
						}
					}
				}
				for _, title := range []string{"", "> \n", ">\nChoose a workspace:\n"} {
					for _, n := range []int{2, 5, 9, 10, 11, 12, 13, 14, 16, 20, 30} {
						for cursor := 0; cursor < n; cursor++ {
							if ComposerAtInput(GateAntigravity, tallMenu(label, n, cursor, title, under, footer)) {
								t.Errorf("reads as an input prompt: label %q, %d options, cursor %d, title %q, timer %v, footer %q", label, n, cursor, title, under != "", footer)
							}
						}
					}
				}
			}
		}
	}
}

// The same menu opening after the paste gets no Enter, and a message as tall
// as such a menu is still submitted.
func TestAntigravityTallMenuAfterPaste(t *testing.T) {
	for _, f := range gateFamilies() {
		if f.tool != "antigravity" {
			continue
		}
		for _, label := range tallLabels {
			for _, cursor := range []int{0, 13} {
				for _, below := range []string{tallPlain, tallTasks + tallQueued} {
					p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, flipOnPaste: true,
						menu: tallMenu(label, 14, cursor, ">\nChoose a workspace:\n", "", below)}
					err := launchSend(t, f, p, nil, "run the tests")
					if _, enters, _ := p.counts(); enters != 0 {
						t.Errorf("label %q, cursor %d, below %q: enters=%d err=%v", label, cursor, below, enters, err)
					}
				}
			}
		}
		for _, msg := range []string{
			"the menu said:" + strings.Repeat("\n  Project\n  > Project", 12),
			"> a quoted line\n" + strings.Repeat("then a line of ordinary text that is longer than an option label\n\n", 12) + "end",
		} {
			p := &flipPane{status: []string{"active", "waiting"}, frame: func(in string) string { return f.frame(indentRest(in, "  ")) }}
			if err := launchSend(t, f, p, nil, msg); err != nil {
				t.Errorf("a tall message is refused: %v", err)
			}
			if typed, enters, _ := p.counts(); typed != 1 || enters == 0 {
				t.Errorf("a tall message: typed=%d enters=%d", typed, enters)
			}
		}
	}
}
