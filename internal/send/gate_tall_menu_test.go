package send

import (
	"fmt"
	"strings"
	"testing"
	"time"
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
// takes, with separators or columns, with a blank row between options, wrapped
// to column 0 at the pane edge, and as a radio list.
var tallLabels = []string{
	"Project %d",
	"/home/trader/worktrees/fix-agent-deck-antigravity-readiness-%d",
	"/home/trader/" + strings.Repeat("long-directory-name/", 5) + "%d",
	"Model %d · fast",
	"project-%d      main      2 days ago",
	"Project %d\n",
	"/home/trader/long-directory-name/long-directory-name/\nwrapped-at-the-pane-edge-%d",
	"( ) Project %d",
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

// tallOwn is the own text after message was typed into an empty composer.
func tallOwn(draft, message string) *ownText {
	return newOwnText(GateAntigravity, trimmedLines("Working 1\n"+tallRule+"> "+draft+"\n"+tallRule+tallPlain), nil, message)
}

// Panes no menu shape covers: every one must refuse before and after typing.
func TestAntigravityFrameNotOurs(t *testing.T) {
	const long = "/home/trader/worktrees/fix-agent-deck-antigravity-readiness-"
	trust := "Trust this folder?\n> Yes, trust this folder\n  No, exit\n"
	for name, c := range map[string]struct{ message, pane string }{
		"trailing rule under the footer": {"run the tests", tallRule + ">\n" + trust + tallRule + tallTasks + tallPlain + tallRule},
		"quoted, blank row between":      {"Can you explain this prompt?\nYes, trust this folder\n> No, exit", tallRule + ">\n  Yes, trust this folder\n\n> No, exit\n" + tallRule + tallPlain},
		"quoted, long, cursor last":      {"pick one:\n" + long + "1\n> " + long + "2", tallRule + ">\n  " + long + "1\n> " + long + "2\n" + tallRule + tallPlain},
		"quoted, long, cursor first":     {"pick one:\n> " + long + "1\n" + long + "2", tallRule + "> " + long + "1\n  " + long + "2\n" + tallRule + tallPlain},
		"the whole message is the menu":  {"pick:\n  " + long + "1\n> " + long + "2", tallRule + ">\npick:\n  " + long + "1\n> " + long + "2\n" + tallRule + tallPlain},
		"a draft of two rows":            {"run the tests", tallRule + "> fix this first please\n  and then that\n" + tallRule + tallPlain},
		"wrapped option under footer":    {"run the tests", tallRule + ">\n" + tallRule + tallPlain + "> " + long + "\nwrapped\n  No\n"},
	} {
		if ComposerAtInput(GateAntigravity, c.pane) {
			t.Errorf("%s: reads as an input prompt", name)
		}
		if composerAtInput(GateAntigravity, "Working 1\n"+c.pane, nil, tallOwn("", c.message)) {
			t.Errorf("%s: gets the Enter", name)
		}
	}
}

// A picker that replaced the composer, its rows the end of our message and its
// cursor on the first, is not our scrolled text.
func TestAntigravityQuotedPickerGetsNoEnter(t *testing.T) {
	message := "Review these worktrees:"
	for i := 0; i < 4; i++ {
		message += "\n" + fmt.Sprintf(strings.TrimSpace(tallLabels[1]), i)
	}
	for _, tasks := range []string{"", tallTasks} {
		pane := "Choose a workspace:\n" + tallMenu(tallLabels[1], 4, 0, "", tasks, tallPlain)
		if composerAtInput(GateAntigravity, pane, nil, tallOwn("", message)) {
			t.Errorf("tasks %q: gets the Enter", tasks)
		}
	}
}

// Our own text still gets its Enter, whatever it says and however it wraps,
// also when the row above the composer changes (a spinner).
func TestAntigravityOwnTextSubmitted(t *testing.T) {
	path := "/home/trader/tandr-worktrees/fix-agent-deck-ag-readiness"
	var tall []string
	for i := 0; i < 25; i++ {
		tall = append(tall, fmt.Sprintf("line %d of an ordinary report that is longer than a menu option", i))
	}
	for name, c := range map[string]struct{ draft, message, shown string }{
		"two rows":          {"", "Review this\n" + path, "Review this\n  " + path},
		"wrapped":           {"", "Review " + path + " and report", "Review /home/trader/tandr-work\n  trees/fix-agent-deck-ag-readiness and\n  report"},
		"a box table":       {"", "Please check this table:\n│ col1 │ col2 │", "Please check this table:\n  │ col1 │ col2 │"},
		"a whole box":       {"", "Check this table:\n┌───────┐\n│ a     │\n└───────┘", "Check this table:\n  ┌───────┐\n  │ a     │\n  └───────┘"},
		"a file tree":       {"", "Files:\n├── a.go\n└── b.go\ndone", "Files:\n  ├── a.go\n  └── b.go\n  done"},
		"a heavy rule":      {"", "Summary of the work:\n━━━━━━━━━━\nAll green", "Summary of the work:\n  ━━━━━━━━━━\n  All green"},
		"a quote":           {"", "> what I said\nand my answer to it", "> what I said\n  and my answer to it"},
		"25 rows":           {"", strings.Join(tall, "\n"), strings.Join(tall, "\n  ")},
		"scrolled":          {"", strings.Join(tall, "\n"), strings.Join(tall[15:], "\n  ")},
		"after a draft":     {"one moment", "Review this\n" + path, "one momentReview this\n  " + path},
		"paste placeholder": {"", strings.Join(tall, "\n"), "[Pasted text #1 +25 lines]"},
	} {
		for _, above := range []string{"Working 1\n", "Working 2\n"} {
			if above == "Working 2\n" && (name == "wrapped" || name == "a quote") {
				// Not new: a short second row reads as an option
				// (approvalPanel) once the row above has changed.
				continue
			}
			if above == "Working 2\n" && name == "scrolled" {
				// On purpose: TestAntigravityQuotedPickerGetsNoEnter.
				continue
			}
			pane := above + tallRule + "> " + c.shown + "\n" + tallRule + tallPlain
			if !composerAtInput(GateAntigravity, pane, nil, tallOwn(c.draft, c.message)) {
				t.Errorf("%s, %q above: the Enter is withheld", name, above)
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

// Final check of round 3 (CODE-15 rest, CODE-18, CODE-19 / NEON-R4-1).
func TestAntigravityScrolledTextAnchor(t *testing.T) {
	message := "Review these worktrees:"
	for i := 0; i < 4; i++ {
		message += "\n" + fmt.Sprintf(strings.TrimSpace(tallLabels[1]), i)
	}
	var tall []string
	for i := 0; i < 25; i++ {
		tall = append(tall, fmt.Sprintf("line %d of an ordinary report that is longer than a menu option", i))
	}
	toast := "╭── Update ──╮\n│ restart me │\n╰────────────╯\n"
	picker := "╭── Choose model ──╮\n│ > Auto    Manual │\n╰──────────────────╯\n"
	own := func(before, message string) *ownText {
		return newOwnText(GateAntigravity, trimmedLines(before), nil, message)
	}
	idle := tallRule + ">\n" + tallRule
	for _, tasks := range []string{"", tallTasks} {
		pane := "Choose a workspace:\n" + tallMenu(tallLabels[1], 4, 0, "", tasks, tallPlain)
		if composerAtInput(GateAntigravity, pane, nil, own(idle+tallPlain, message)) {
			t.Errorf("CODE-15, composer at the top of the pane, tasks %q: gets the Enter", tasks)
		}
	}
	if ComposerAtInput(GateAntigravity, "Working 1\n"+idle+tallPlain+picker) {
		t.Error("CODE-18: a boxed picker under the footer reads as an input prompt")
	}
	if !ComposerAtInput(GateAntigravity, "Working 1\n"+idle+tallPlain+toast) {
		t.Error("control: a boxed toast under the footer is refused")
	}
	for name, footer := range map[string]string{"plain": tallPlain, "queued": tallQueued, "toast": tallPlain + toast} {
		pane := "Working 1\n" + tallRule + "> " + strings.Join(tall[15:], "\n  ") + "\n" + tallRule + footer
		if !composerAtInput(GateAntigravity, pane, nil, own("Working 1\n"+idle+footer, strings.Join(tall, "\n"))) {
			t.Errorf("CODE-19, %s footer: the Enter of a scrolled text is withheld", name)
		}
	}
}

// An idle Antigravity (agy 1.6.1, captured live) hides "? for shortcuts" while
// its composer holds text, so the Enter of every message was withheld.
func TestAntigravityDraftFooter(t *testing.T) {
	const status = "                    auto · Gemini Neon · high"
	const timers = "  ● [14:23:13] 26m timer running\n  ● [14:23:13] 25m timer running\n" + tallRule
	idle := "banner\n esc to dismiss\n" + tallRule + "> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n" + tallRule + "? for shortcuts" + status + "\n"
	pane := func(composer, under string) string {
		return "banner\n esc to dismiss\n" + tallRule + "> " + composer + "\n" + tallRule + under
	}
	message := "Harmless test, no tools please.\nline 2 of it\n> a quoted last line"
	own := newOwnText(GateAntigravity, trimmedLines(idle), nil, message)
	if !ComposerAtInput(GateAntigravity, idle) {
		t.Fatal("control: the idle pane is not ready")
	}
	for name, composer := range map[string]string{
		"wrapped":      "Harmless test, no tools\n  please.\n  line 2 of it\n  > a quoted last line",
		"quote":        "Harmless test, no tools please.\n  line 2 of it\n  > a quoted last line",
		"folded paste": "[Pasted text #1 +26 lines]",
		"folded row":   "[Pasted text #1 6674 chars]",
	} {
		for _, under := range []string{status + "\n", timers + status + " · 2 task(s) · /tasks\n"} {
			// The footer before typing: the same one, with the hint.
			// Its trailing blanks do not count (OPS-R7-1).
			before := strings.Replace(under, status, "? for shortcuts"+status, 1)
			before = strings.TrimSuffix(before, "\n") + "  \n"
			own := newOwnText(GateAntigravity, trimmedLines(inputSurface(GateAntigravity, pane("", before))), nil, message)
			if !composerAtInput(GateAntigravity, pane(composer, under), nil, own) {
				t.Errorf("%s, under %q: the Enter of our own text is withheld", name, under)
			}
			if ComposerAtInput(GateAntigravity, pane(composer, under)) {
				t.Errorf("%s, under %q: a draft that is not ours reads as ready", name, under)
			}
		}
	}
	whole := strings.ReplaceAll(message, "\n", "\n  ")
	for name, p := range map[string]string{
		"still drawing":           pane("Harmless test, no tools please.", status+"\n"),
		"choice bar for a status": pane(whole, "                    ● Allow once · ○ Deny\n"),
		"other status":            pane(whole, "                    auto · Other Model · high\n"),
		"whole, menu for status":  pane(whole, "> Yes\n  No\n"),
		"whole, menu under it":    pane(whole, status+"\n> Yes\n  No\n"),
		"whole, no footer":        pane(whole, ""),
		"someone else's text":     pane("rm -rf build", status+"\n"),
		"one option":              pane("Auto", status+"\n"),
		"menu in the frame":       pane("\nChoose:\n> Yes\n  No", status+"\n"),
		"text, then menu":         pane("Harmless test, no tools please.\nTrust this folder?\n> Yes\n  No", status+"\n"),
		"menu under the status":   pane("Harmless test, no tools please.", status+"\n> Yes\n  No\n"),
		"menu for the status":     pane("Harmless test, no tools please.", "> Yes\n  No\n"),
		"option row for a status": pane("Harmless test, no tools please.", "  Model 1 · fast\n"),
		"trust menu":              pane("Harmless test, no tools please.", "Trust this folder?\n"+status+"\n"),
		"no footer":               pane("Harmless test, no tools please.", ""),
		"empty composer":          pane("", status+"\n"),
	} {
		if composerAtInput(GateAntigravity, p, nil, own) {
			t.Errorf("%s: gets the Enter", name)
		}
	}
	// CODE-R7-2: a message of control characters only leaves nothing to compare.
	if composerAtInput(GateAntigravity, pane("Auto", status+"\n"), nil, newOwnText(GateAntigravity, trimmedLines(idle), nil, "\x1b[0m ")) {
		t.Error("an option gets the Enter of a message without text")
	}
	// CODE-R6-1: a one-option picker whose label starts the message.
	auto := newOwnText(GateAntigravity, trimmedLines(idle), nil, "Automate the build")
	if composerAtInput(GateAntigravity, pane("Auto", status+"\n"), nil, auto) {
		t.Error("an option that starts our message gets the Enter")
	}
	if !composerAtInput(GateAntigravity, pane("Automate the build", status+"\n"), nil, auto) {
		t.Error("the whole one-row message: the Enter is withheld")
	}
}

// drawingPane shows the next of frames at every capture, then the last one.
type drawingPane struct {
	frames []string
	reads  int
}

func (p *drawingPane) CapturePaneFresh() (string, error) {
	f := p.frames[minInt(p.reads, len(p.frames)-1)]
	p.reads++
	return f, nil
}

// A message still being drawn is read again, never submitted half drawn; a
// menu that replaced the composer is never submitted.
func TestAntigravityDrawingIsReadAgain(t *testing.T) {
	const message = "Yes, I trust this folder\nNo, exit\nWhich option is safer?"
	const status = "                    auto · Gemini Neon · high\n"
	frame := func(above, composer, footer string) string {
		return "banner\n> essay\n" + above + "\n" + tallRule + composer + tallRule + footer
	}
	const some, all = "> Yes, I trust this folder\n  No, exit\n", "> Yes, I trust this folder\n  No, exit\n  Which option is safer?\n"
	for name, c := range map[string]struct{ above, ticked, before, after string }{
		"idle": {"Done.", "Done.", "? for shortcuts" + status, status},
		"busy": {"⣷  Generating...", "⣯  Generating...", "esc to cancel" + status, "esc to cancel" + status},
	} {
		for _, done := range []bool{true, false} {
			frames := []string{frame(c.ticked, some, c.after), frame(c.above, some, c.after)}
			if done {
				frames = append(frames, frame(c.ticked, all, c.after))
			}
			p := &drawingPane{frames: frames}
			g := &GatedPane{tool: GateAntigravity, message: message, typed: 1,
				own: newOwnText(GateAntigravity, trimmedLines(frame(c.above, ">\n", c.before)), nil, message)}
			g.SetEchoWait(300 * time.Millisecond)
			err := g.judge(rawTransport{raw: p}, stageEnter)
			// CODE-R7-1: the spinner is back at its first glyph, so the rows
			// above are the ones from before typing.
			if !done && composerAtInput(GateAntigravity, frame(c.above, some, c.after), nil, g.own) {
				t.Errorf("%s: a menu that starts our message gets the Enter", name)
			}
			if (err == nil) != done {
				t.Errorf("%s, drawn to the end %v: err = %v after %d reads", name, done, err, p.reads)
			}
		}
	}
}

// A working Antigravity animates a spinner right above its composer (agy 1.6.1,
// captured live). Every tick made a message with short lines read as a menu.
func TestAntigravitySpinnerTicks(t *testing.T) {
	const message = "line 1 of a report\nline 2 of a report\nline 3 of a report\n> a quoted last line"
	const typed = "> line 1 of a report\n  line 2 of a report\n  line 3 of a report\n  > a quoted last line\n"
	const footer = "esc to cancel                    auto · Gemini Neon · high\n"
	pane := func(above, composer string) string {
		return "banner\n> essay\n" + above + "\n" + tallRule + composer + tallRule + footer
	}
	own := newOwnText(GateAntigravity, trimmedLines(pane("⣷  Generating...", ">\n")), nil, message)
	for _, above := range []string{"⣷  Generating...", "⣯  Generating...", "⡿  Drafting the fourth paragraph"} {
		if !composerAtInput(GateAntigravity, pane(above, typed), nil, own) {
			t.Errorf("under %q: the Enter of our own text is withheld", above)
		}
	}
	const menu = "> Yes, I trust this folder\n  No, exit\n"
	for name, p := range map[string]string{
		"menu under a tick":            pane("⣯  Generating...", menu),
		"our text, then a menu":        pane("⣯  Generating...", "> line 1 of a report\n  line 2 of a report\n  Trust it?\n  > Yes\n    No\n"),
		"another row above":            pane("Choose a line:", typed),
		"spinner words without a tick": pane("Generating...", typed),
	} {
		if composerAtInput(GateAntigravity, p, nil, own) {
			t.Errorf("%s: gets the Enter", name)
		}
	}
	// A quoted picker of four rows equals the end of the message: not ours
	// once anything above it has changed, a spinner included.
	const picker = "> /srv/worktrees/project-one\n  /srv/worktrees/project-two\n  /srv/worktrees/project-three\n  /srv/worktrees/project-four\n"
	quoted := newOwnText(GateAntigravity, trimmedLines(pane("⣷  Generating...", ">\n")), nil, "It asks me this:\n"+strings.TrimPrefix(picker, "> "))
	if composerAtInput(GateAntigravity, pane("⣯  Generating...", picker), nil, quoted) {
		t.Error("a quoted picker under a tick gets the Enter")
	}
	// CODE-R6-2: a menu whose labels are the first 24 runes of the message.
	labels := newOwnText(GateAntigravity, trimmedLines(pane("⣷  Generating...", ">\n")), nil, "Yes, I trust this folder\nNo, exit\nWhich option is safer?")
	if composerAtInput(GateAntigravity, pane("⣯  Generating...", menu), nil, labels) {
		t.Error("a menu that starts our message gets the Enter under a tick")
	}
}

// Chunked fallback sends >4096-byte messages across multiple stageType batches.
// A partial chunk already in the composer must allow the next stageType batch
// (so the remaining chunks can be sent), while stageEnter still refuses until
// the complete message is shown and menus remain refused at both stages.
func TestAntigravityChunkedFallbackAllowsPartialTypeBlocksPartialEnter(t *testing.T) {
	const status = "                    auto · Gemini Neon · high\n"
	frame := func(above, composer, footer string) string {
		return "banner\n> essay\n" + above + "\n" + tallRule + composer + tallRule + footer
	}
	chunkA := strings.Repeat("a", 80) + "\n" + strings.Repeat("a", 80) + "\n" + strings.Repeat("a", 80)
	chunkB := strings.Repeat("b", 80) + "\n" + strings.Repeat("b", 80)
	fullMsg := chunkA + "\n" + chunkB
	partialWrapped := "> " + strings.ReplaceAll(chunkA, "\n", "\n  ") + "\n"
	fullWrapped := "> " + strings.ReplaceAll(fullMsg, "\n", "\n  ") + "\n"

	for name, c := range map[string]struct{ above, before, after string }{
		"busy": {"⣷  Generating...", "esc to cancel" + status, "esc to cancel" + status},
		"idle": {"Done.", "? for shortcuts" + status, status},
	} {
		t.Run(name, func(t *testing.T) {
			initial := frame(c.above, ">\n", c.before)
			newGate := func() *GatedPane {
				g := &GatedPane{
					tool:    GateAntigravity,
					message: fullMsg,
					typed:   1,
					own:     newOwnText(GateAntigravity, trimmedLines(initial), nil, fullMsg),
				}
				g.SetEchoWait(150 * time.Millisecond)
				return g
			}
			partialPane := frame(c.above, partialWrapped, c.after)
			if err := newGate().judge(rawTransport{raw: &drawingPane{frames: []string{partialPane}}}, stageType); err != nil {
				t.Fatalf("second chunk blocked before stageType: %v", err)
			}
			if err := newGate().judge(rawTransport{raw: &drawingPane{frames: []string{partialPane}}}, stageEnter); err == nil {
				t.Fatal("partial chunk passed stageEnter; Enter must wait for complete message")
			}
			fullPane := frame(c.above, fullWrapped, c.after)
			if err := newGate().judge(rawTransport{raw: &drawingPane{frames: []string{fullPane}}}, stageEnter); err != nil {
				t.Fatalf("complete message blocked before stageEnter: %v", err)
			}
			menuPane := frame(c.above, "> Trust this folder?\n  > Yes\n    No\n", c.after)
			if err := newGate().judge(rawTransport{raw: &drawingPane{frames: []string{menuPane}}}, stageType); err == nil {
				t.Fatal("approval menu passed stageType between chunks")
			}
		})
	}

	// Scrolled chunk: the composer displays only the middle rows of chunk 0
	// (neither prefix nor suffix of fullMsg), with unchanged rows above.
	var lines []string
	for i := 1; i <= 12; i++ {
		lines = append(lines, "chunk "+string(rune('A'+i-1))+": "+strings.Repeat(string(rune('a'+i-1)), 75)+".")
	}
	scrolledFull := strings.Join(lines, "\n")
	scrolledInitial := frame("Done.", ">\n", "? for shortcuts"+status)
	scrolledVisible := "> " + lines[3] + "\n  " + lines[4] + "\n  " + lines[5] + "\n  " + lines[6] + "\n"
	scrolledPane := frame("Done.", scrolledVisible, status)
	g := &GatedPane{
		tool:    GateAntigravity,
		message: scrolledFull,
		typed:   1,
		own:     newOwnText(GateAntigravity, trimmedLines(scrolledInitial), nil, scrolledFull),
	}
	g.SetEchoWait(150 * time.Millisecond)
	if err := g.judge(rawTransport{raw: &drawingPane{frames: []string{scrolledPane}}}, stageType); err != nil {
		t.Fatalf("scrolled chunk blocked before stageType: %v", err)
	}
	g.typed = 1
	if err := g.judge(rawTransport{raw: &drawingPane{frames: []string{scrolledPane}}}, stageEnter); err == nil {
		t.Fatal("scrolled partial chunk passed stageEnter")
	}
}
