package send

import (
	"fmt"
	"strings"
	"testing"
)

const (
	tallRule  = "────────────────\n"
	tallTasks = "  ● [16:57:58] 25m timer running\n" + tallRule
)

// tallMenu is an Antigravity pane with a menu of n options in the composer
// frame, the cursor on option cursor (from 0).
func tallMenu(n, cursor int, title, under, footer string) string {
	var b strings.Builder
	b.WriteString(tallRule + title)
	for i := 0; i < n; i++ {
		glyph := "  "
		if i == cursor {
			glyph = "> "
		}
		fmt.Fprintf(&b, "%sProject %d\n", glyph, i)
	}
	return b.String() + tallRule + under + footer
}

// A menu in the composer frame is refused at every height and cursor
// position, also when it is taller than bottomFrame's 16-row scan.
func TestAntigravityTallMenuRefused(t *testing.T) {
	const plain = "? for shortcuts\n"
	queued := "esc to cancel\nworking\nPress up to edit queued messages\n? for shortcuts\ntip\ntip\ntip\n"
	for _, title := range []string{"", "> \n", ">\nChoose a workspace:\n"} {
		for _, under := range []string{"", tallTasks} {
			for _, footer := range []string{plain, queued} {
				for _, n := range []int{2, 5, 9, 10, 11, 12, 13, 14, 16, 20, 30} {
					for cursor := 0; cursor < n; cursor++ {
						if ComposerAtInput(GateAntigravity, tallMenu(n, cursor, title, under, footer)) {
							t.Errorf("reads as an input prompt: %d options, cursor %d, title %q, timer %v, footer %q", n, cursor, title, under != "", footer)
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
		for _, n := range []int{11, 14} {
			for _, cursor := range []int{0, n / 2, n - 1} {
				for _, under := range []string{"", tallTasks} {
					p := &flipPane{status: []string{"active", "waiting"}, frame: f.frame, flipOnPaste: true,
						menu: tallMenu(n, cursor, ">\nChoose a workspace:\n", under, "? for shortcuts\n")}
					err := launchSend(t, f, p, nil, "run the tests")
					if _, enters, _ := p.counts(); enters != 0 {
						t.Errorf("%d options, cursor %d, timer %v: enters=%d err=%v", n, cursor, under != "", enters, err)
					}
				}
			}
		}
		msg := "the menu said:" + strings.Repeat("\n  Project\n  > Project", 12)
		p := &flipPane{status: []string{"active", "waiting"}, frame: func(in string) string { return f.frame(indentRest(in, "  ")) }}
		if err := launchSend(t, f, p, nil, msg); err != nil {
			t.Errorf("a tall message is refused: %v", err)
		}
		if typed, enters, _ := p.counts(); typed != 1 || enters == 0 {
			t.Errorf("a tall message: typed=%d enters=%d", typed, enters)
		}
	}
}
