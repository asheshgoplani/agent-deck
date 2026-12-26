package send

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Screens of the real Hermes 0.21.7. The Enter goes out when its box begins with
// our whole message, whatever stands behind it: the grey rest of an earlier
// message, a menu, or letters somebody typed in that moment, which go along. A
// box with a text in it before gets nothing.
func TestHermesGetsTheEnterForOurTextOnly(t *testing.T) {
	defer func(d time.Duration) { hermesUnsureWait = d }(hermesUnsureWait)
	hermesUnsureWait = 10 * time.Millisecond
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/hermes_box/" + name + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	rest := read("ready")
	box := func(text string) string {
		at := strings.LastIndex(rest, "❯")
		end := at + strings.Index(rest[at:], "\n")
		return rest[:at] + "❯ " + text + rest[end:]
	}
	raw42, err := os.ReadFile("../tmux/testdata/hermes_hold/width-42-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	narrow := string(raw42)
	below := func(text string) string {
		at := strings.LastIndex(narrow, "❯")
		return narrow[:at] + "❯ " + text + "\n"
	}
	// The row of the prompt without it, and rows more of the same.
	blank := func(text string, more int) string {
		at := strings.LastIndex(rest, "❯")
		end := at + strings.Index(rest[at:], "\n")
		return rest[:strings.LastIndex(rest[:at], "\n")+1] + text + strings.Repeat("\n", more) + rest[end:]
	}
	long := strings.Repeat("please look at change 7 and say what it breaks ", 2)
	for i := 8; i <= 18; i++ {
		long += "please look at change " + string(rune('0'+i/10)) + string(rune('0'+i%10)) + " and say what it breaks "
	}
	long = strings.ReplaceAll(long, "change 0", "change ") + "please look endt90077a49a0b"
	words := ""
	for i := range 98 {
		words += fmt.Sprintf("w%04d ", i)
	}
	for name, tc := range map[string]struct {
		before, after, message string
		keys                   int
	}{
		"our text":                        {rest, box("1"), "1", 2},
		"typed behind it":                 {rest, box("1please run the tests"), "1", 2},
		"typed before it":                 {rest, box("please 1"), "1", 1},
		"another text":                    {rest, box("y"), "1", 1},
		"not drawn yet":                   {rest, rest, "hello", 1},
		"half of it":                      {rest, box("hel"), "hello", 1},
		"several lines":                   {rest, read("stuck-lines"), "first line of it\nsecond line\n\nfourth line after a blank one\n", 2},
		"lines behind it":                 {rest, read("stuck-lines"), "first line of it\nsecond line", 2},
		"a long paste":                    {rest, read("label"), strings.Repeat("a line\n", 9), 2},
		"longer than the box":             {rest, read("typed-900"), long, 2},
		"scrolled, not our text":          {rest, read("typed-900"), "hello", 1},
		"blank row":                       {rest, blank("", 0), "hello", 1},
		"blank row, one letter":           {rest, blank("", 0), "1", 1},
		"blank rows, long text":           {rest, blank("", 2), long, 1},
		"no prompt, not scrolled":         {rest, blank("  hello", 0), "hello", 1},
		"command, menu under it":          {rest, read("slash-menu"), "/help", 2},
		"at rest after a turn":            {read("after-turns"), box("go on"), "go on", 2},
		"somebody's text is there":        {box("a draft"), box("a draft"), "hello", 0},
		"a line in it":                    {rest, box("look\n──────────\nhere"), "look\n──────────\nhere", 2},
		"a line at its end":               {rest, box("look here\n════════"), "look here\n════════", 2},
		"a line across the window":        {rest, box("look\n" + strings.Repeat("─", 80) + "\nhere"), "look\n" + strings.Repeat("─", 80) + "\nhere", 2},
		"other text under a line":         {rest, box("look\n──────────\nhere\nand push"), "look\n──────────\nhere", 2},
		"narrow, a line in it":            {below(""), below("look\n──────────\nhere"), "look\n──────────\nhere", 2},
		"narrow, a line at its end":       {below(""), below("look here\n━━━━━━━━"), "look here\n━━━━━━━━", 2},
		"narrow, other text there":        {below(""), below("look\n──────────\nhere\nand push"), "look\n──────────\nhere", 2},
		"grey rest of an earlier message": {rest, read("grey-rest"), "please go on", 2},
		"the same without colours":        {rest, tmux.StripANSI(read("grey-rest")), "please go on", 2},
		"grey rest of a command":          {rest, read("grey-rest-command"), "/tools", 2},
		"narrow, menu under a text":       {below(""), read("menu-42"), "ask @", 2},
		"scrolled, grey rest":             {rest, read("scrolled-grey-rest"), words + "\nplease go on", 2},
		"scrolled, not to our end":        {rest, read("scrolled-grey-rest"), words + "\nplease go on, then stop", 1},
		"scrolled, one letter alike":      {rest, read("scrolled-grey-rest"), words + " stop", 1},
		"scrolled, text before ours":      {rest, blank("no, please go on", 6), words + "\nplease go on", 1},
		"scrolled, a prompt in our text":  {rest, blank("❯ ls -la\ntotal 8 and\nits end", 5), words + "\n❯ ls -la\ntotal 8 and its end", 1},
		"its last line is a prompt":       {rest, box("what does this mean\n❯"), "what does this mean\n❯", 2},
		"a tab":                           {rest, read("tab"), "name\tvalue of the row", 2},
		"tabs in several lines":           {rest, read("tab-lines"), "please fix this\n\tif x {\n\t\treturn y", 2},
		"only a tab is drawn so":          {rest, box("name^Avalue"), "name\x01value", 1},
	} {
		pane := &boxPane{before: tc.before, after: tc.after}
		gated := Gated(pane, GateCustom).SetHermes().SetEchoWait(time.Millisecond)
		err := gated.SendKeysAndEnter(tc.message)
		if len(pane.sent) != tc.keys || (err == nil) != (tc.keys == 2) {
			t.Errorf("%s: sent %q, error %v; want %d batches", name, pane.sent, err, tc.keys)
		}
		// Text that was in the box before its Enter has arrived, also when the
		// conversation shows none of it; text still in the box has not gone out.
		sent := tc.keys == 2
		if gated.BoxHeldMessage() != sent || BoxStillHolds("hermes", tmux.StripANSI(tc.after), tc.message) != sent || BoxStillHolds("hermes", tmux.StripANSI(tc.before), tc.message) {
			t.Errorf("%s: noted before the Enter %v, held after it %v, held by the box before %v; want %v, %v, false", name, gated.BoxHeldMessage(),
				BoxStillHolds("hermes", tmux.StripANSI(tc.after), tc.message), BoxStillHolds("hermes", tmux.StripANSI(tc.before), tc.message), sent, sent)
		}
	}
}

// hermesLatePane is a Hermes that draws the text late: only the third look shows it.
type hermesLatePane struct {
	boxPane
	then         string // the screen from the look after that one on, "" for the same
	looks        int
	drawn, enter time.Time
}

func (p *hermesLatePane) CapturePaneFresh() (string, error) {
	if len(p.sent) == 0 {
		return p.before, nil
	}
	p.looks++
	switch {
	case p.looks < 3:
		return p.before, nil
	case p.looks == 3:
		p.drawn = time.Now()
	case p.then != "":
		return p.then, nil
	}
	return p.after, nil
}

func (p *hermesLatePane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.sent = append(p.sent, keys)
	if ok, err := check(capture()); !ok {
		return err
	}
	p.enter = time.Now()
	return nil
}

// Hermes takes an Enter within 50 ms of the last change of its box as a line
// break. A text that comes late gets its Enter after that, and none if a
// question is open by then. Letters typed behind it in that time go along.
func TestHermesEnterWaitsForTheText(t *testing.T) {
	raw, err := os.ReadFile("testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	at := strings.LastIndex(rest, "❯")
	box := func(text string) string { return rest[:at] + "❯ " + text + rest[at+strings.Index(rest[at:], "\n"):] }
	question, err := os.ReadFile("../tmux/testdata/hermes_hold/width-80-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		then string
		sent bool
	}{
		"text stays":            {"", true},
		"somebody types behind": {box("hello there"), true},
		"a question opens":      {string(question), false},
	} {
		pane := &hermesLatePane{boxPane: boxPane{before: rest, after: box("hello")}, then: tc.then}
		err := Gated(pane, GateCustom).SetHermes().SendKeysAndEnter("hello")
		if pane.drawn.IsZero() || !pane.enter.IsZero() != tc.sent || (err == nil) != tc.sent {
			t.Errorf("%s: Enter pressed %v, error %v; want Enter %v", name, !pane.enter.IsZero(), err, tc.sent)
		}
		if wait := pane.enter.Sub(pane.drawn); tc.sent && wait < 100*time.Millisecond {
			t.Errorf("%s: Enter %v after the text was drawn, Hermes reads that as a line break", name, wait)
		}
	}
}

// The prompt of each built-in theme of Hermes is one; any other sign is not.
func TestHermesThemesTakeAMessage(t *testing.T) {
	raw, err := os.ReadFile("testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { hermesUnsureWait = d }(hermesUnsureWait)
	hermesUnsureWait = 10 * time.Millisecond
	at := strings.LastIndex(string(raw), "❯")
	for sign, keys := range map[string]int{"❯": 2, "⚔": 2, "Ψ": 2, "◉": 2, "✦": 2, "coder ⚔": 2, "➤": 0} {
		rest := string(raw)[:at] + sign + string(raw)[at+len("❯"):]
		typed := string(raw)[:at] + sign + " hello" + string(raw)[at+strings.Index(string(raw)[at:], "\n"):]
		pane := &boxPane{before: rest, after: typed}
		err := Gated(pane, GateCustom).SetHermes().SetEchoWait(time.Millisecond).SendKeysAndEnter("hello")
		if len(pane.sent) != keys || (err == nil) != (keys == 2) {
			t.Errorf("%s: sent %q, error %v; want %d batches", sign, pane.sent, err, keys)
		}
	}
}

// hermesFilm is a Hermes that shows one screen after the other once the text
// is typed, each for a while and the last one for good.
type hermesFilm struct {
	hermesLatePane
	each   time.Duration
	scenes []string
	typed  time.Time
}

func (p *hermesFilm) CapturePaneFresh() (string, error) {
	if len(p.sent) == 0 {
		return p.before, nil
	}
	if p.typed.IsZero() {
		p.typed = time.Now()
	}
	return p.scenes[min(int(time.Since(p.typed)/p.each), len(p.scenes)-1)], nil
}

// hermesScenes are the screens of a film of the real Hermes, one after the other.
func hermesScenes(t *testing.T, name string) []string {
	raw, err := os.ReadFile("testdata/hermes_box/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	var scenes []string
	for scene := range strings.SplitSeq("\n"+string(raw), "\n##### ") {
		if _, screen, ok := strings.Cut(scene, "\n"); ok && screen != "" {
			scenes = append(scenes, screen)
		}
	}
	return scenes
}

// While Hermes draws its screen anew, before a turn it begins by itself and after
// a change of the window's width, a line of the conversation or the rest of a
// wrapped one stands where its box was. Our text waits, and goes out after that.
func TestHermesEnterWaitsForTheNewScreen(t *testing.T) {
	rest := hermesScenes(t, "film-width-80")[2]
	for name, message := range map[string]string{
		"film-turn-85": "hi GO85hgoNadhx1end", "film-width-80": "hi WD1d0n0end", "film-width-44": "hi WD2d0n0end",
	} {
		scenes := hermesScenes(t, name)
		ready := scenes[0]
		if name != "film-turn-85" {
			ready = scenes[2]
		}
		if !strings.Contains(ready, "❯ "+message) {
			t.Fatalf("%s: no box with the text in %q", name, ready)
		}
		for first := range scenes {
			pane := &hermesFilm{hermesLatePane: hermesLatePane{boxPane: boxPane{before: strings.Replace(rest, "hi WD1d0n0end", "", 1)}}, each: 70 * time.Millisecond, scenes: append(scenes[first:len(scenes):len(scenes)], ready)}
			if err := Gated(pane, GateCustom).SetHermes().SendKeysAndEnter(message); err != nil || pane.enter.IsZero() {
				t.Errorf("%s from screen %d on: Enter pressed %v, error %v", name, first, !pane.enter.IsZero(), err)
			}
		}
	}
}

// Our text waits for its Enter while Hermes draws no lines around it, as after a
// change of the window's width, and while a turn runs that Hermes began by
// itself. A question that opens meanwhile gets none, and the wait has an end.
func TestHermesEnterWaitsForTheBox(t *testing.T) {
	defer func(a, b time.Duration) { hermesUnsureWait, hermesTurnWait = a, b }(hermesUnsureWait, hermesTurnWait)
	hermesUnsureWait, hermesTurnWait = time.Second, 3*time.Second
	raw, err := os.ReadFile("testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	at := strings.LastIndex(rest, "❯")
	end := at + strings.Index(rest[at:], "\n")
	row := strings.LastIndex(rest[:at], "\n") + 1
	typed := rest[:at] + "❯ hello" + rest[end:]
	turn := rest[:row] + "☤ ❯ hello" + rest[end:]
	question := rest[:row] + "⚠ ❯ hello" + rest[end:]
	raw, err = os.ReadFile("../tmux/testdata/hermes_hold/width-80-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Our long text has scrolled the question's icon out of the box.
	long := strings.Repeat("a row of our text\n", 12) + "and its last one"
	hidden := strings.Replace(string(raw), "\n⚠ ❯", strings.Repeat("\na row of our text", 7)+"\nand its last one", 1)
	half := rest[:at] + "❯ hel" + rest[end:]
	list, err := os.ReadFile("../tmux/testdata/hermes_hold/drafts-no-status-80.txt")
	if err != nil {
		t.Fatal(err)
	}
	drafts := strings.Replace(string(list), "❯ Ctrl+S to browse 2 stashed drafts", "❯ hello", 1)
	other := rest[:at] + "❯ no, hello" + rest[end:]
	// A line of our long text that looks like the edge of the box, with rows of the
	// text under it, and the same behind a row like Hermes' status row.
	edge := "\n" + strings.Repeat("─", 80)
	lined := func(s, line string) string {
		at := strings.LastIndex(s, "\na row of our text\na row of our text\na row of our text\nand its last one")
		return s[:at] + line + s[at:]
	}
	status := "\n ☤ lab │ 2s" + edge
	table := "\n  Name   Size\n  ────   ────\n  a.txt  12\n  Name   Size\n────────────\n  a.txt  12"
	noStatus := func(screen string) string {
		var rows []string
		for _, l := range strings.Split(screen, "\n") {
			if !strings.Contains(l, "☤ lab │") || strings.HasSuffix(l, "☤ lab │ 2s") {
				rows = append(rows, l)
			}
		}
		return strings.Join(rows, "\n")
	}
	// After a change of the window's size Hermes draws neither edge nor status row
	// for a moment.
	const short = "\n────────────────────────────────────────────────────────────"
	var noEdges []string
	for _, l := range strings.Split(noStatus(lined(hidden, short)), "\n") {
		if l != edge[1:] {
			noEdges = append(noEdges, l)
		}
	}
	prompt := strings.NewReplacer("\na row of our text\na row of our text\na row of our text\nand", "\n❯ ls -la\na row of our text\na row of our text\nand").Replace
	answered := strings.NewReplacer("  ↑/↓ to select", "↑/↓ to select", "⏱", "⏲").Replace
	free := answered(hidden)
	if free == hidden {
		t.Fatal("no hint in the question's screen")
	}
	// Hermes leaves out both lines and the status row; the text stays.
	var bare []string
	for _, l := range strings.Split(tmux.StripANSI(typed), "\n") {
		if !strings.Contains(l, "☤ ") && strings.Trim(l, "─ ") != "" {
			bare = append(bare, l)
		}
	}
	noBox := strings.Join(bare, "\n")
	// The films run in real time, all at once.
	var films sync.WaitGroup
	defer films.Wait()
	run := func(name, message string, each time.Duration, scenes []string, sent bool) {
		if last := scenes[len(scenes)-1]; message == "hello" && (last == hidden || last == free) {
			message = long
		}
		pane := &hermesFilm{hermesLatePane: hermesLatePane{boxPane: boxPane{before: rest}}, each: each, scenes: scenes}
		films.Go(func() {
			start := time.Now()
			err := Gated(pane, GateCustom).SetHermes().SetEchoWait(300 * time.Millisecond).SendKeysAndEnter(message)
			if !pane.enter.IsZero() != sent || (err == nil) != sent {
				t.Errorf("%s: Enter pressed %v, error %v; want Enter %v", name, !pane.enter.IsZero(), err, sent)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("%s: took %v", name, took)
			}
		})
	}
	for name, tc := range map[string]struct {
		each   time.Duration
		scenes []string
		sent   bool
	}{
		"no lines for a moment":                    {600 * time.Millisecond, []string{noBox, typed}, true},
		"no lines at the second look":              {100 * time.Millisecond, []string{typed, noBox, noBox, noBox, typed}, true},
		"no lines for good":                        {time.Second, []string{noBox}, false},
		"a turn, then rest":                        {1500 * time.Millisecond, []string{turn, typed}, true},
		"a turn at the second look":                {100 * time.Millisecond, []string{typed, turn, turn, turn, turn, turn, typed}, true},
		"a turn, then a question":                  {600 * time.Millisecond, []string{turn, question, typed}, false},
		"a turn, then a question over a long text": {600 * time.Millisecond, []string{turn, hidden}, false},
		"a turn that does not end":                 {time.Second, []string{turn}, false},
		"a turn, then other text is there":         {600 * time.Millisecond, []string{turn, other}, false},
		"other text for a moment":                  {600 * time.Millisecond, []string{other, typed}, true},
		"half the text at the second look":         {100 * time.Millisecond, []string{typed, rest, rest, rest, typed}, true},
		"the text comes slowly, then no lines":     {400 * time.Millisecond, []string{half, half, noBox, noBox, typed}, true},
		"other text for good":                      {time.Second, []string{other}, false},
		"a question between two unsure screens":    {300 * time.Millisecond, []string{noBox, question, noBox, typed}, false},
		"a question at the second look":            {100 * time.Millisecond, []string{typed, question, question, question, typed}, false},
		"a hint row over a long text, for good":    {time.Second, []string{hidden}, false},
		"the list of drafts is open, for good":     {time.Second, []string{drafts}, false},
		"the list of drafts, then it is closed":    {600 * time.Millisecond, []string{drafts, typed}, true},
		"a hint row over a long text, then none":   {600 * time.Millisecond, []string{hidden, free}, true},
	} {
		run(name, "hello", tc.each, tc.scenes, tc.sent)
	}
	for name, tc := range map[string]struct {
		screen, message string
		sent            bool
	}{
		"a question over a line in our text":       {lined(hidden, edge), lined(long, edge), false},
		"the same without a status row":            {noStatus(lined(hidden, edge)), lined(long, edge), false},
		"a question over a status row in our text": {lined(hidden, status), lined(long, status), false},
		"the same, its own is switched off":        {noStatus(lined(hidden, status)), lined(long, status), false},
		"a question over a pasted prompt":          {prompt(hidden), prompt(long), false},
		"the same, it is the box's first row":      {strings.Replace(string(raw), "\n⚠ ❯", "\n❯ ls -la"+strings.Repeat("\na row of our text", 6)+"\nand its last one", 1), strings.Repeat("a row of our text\n", 5) + "❯ ls -la\n" + strings.Repeat("a row of our text\n", 6) + "and its last one", false},
		"a question over a table":                  {lined(hidden, table), lined(long, table), false},
		"a table":                                  {lined(free, table), lined(long, table), true},
		"a table, no status row":                   {noStatus(lined(free, table)), lined(long, table), false},
		"an indented last line":                    {strings.Replace(free, "\nand its last one", "\n    and its last one", 1), long, true},
		"such a last line, no status row":          {strings.Replace(noStatus(free), "\nand its last one", "\n    and its last one", 1), long, false},
		"a question over such a text":              {strings.Replace(hidden, "\nand its last one", "\n    and its last one", 1), long, false},
		"a table in the conversation":              {"a file list:" + table + "\n" + free, long, true},
		"a table there, no status row":             {"a file list:" + table + "\n" + noStatus(free), long, false},
		"a line in our text":                       {lined(free, edge), lined(long, edge), true},
	} {
		run(name, tc.message, time.Second, []string{tc.screen}, tc.sent)
	}
	// Made wider, the box keeps its old edges for a moment.
	const text = "\n────────────────────────────────────────"
	old := strings.ReplaceAll(noStatus(lined(hidden, text)), edge, edge[:1+74*len("─")])
	run("a question, the edges still narrower", lined(long, text), time.Second, []string{old}, false)
	run("a question while the window changes", lined(long, short), 350*time.Millisecond, []string{strings.Join(noEdges, "\n"), lined(hidden, short)}, false)
}

// With Hermes' status row switched off only the prompt in the first row of its box
// shows whether it is working. A message that may push it out is not typed, and a
// text whose prompt is gone gets no Enter.
func TestHermesWithoutStatusRow(t *testing.T) {
	defer func(a, b time.Duration) { hermesUnsureWait, firstInputWait = a, b }(hermesUnsureWait, firstInputWait)
	hermesUnsureWait, firstInputWait = 10*time.Millisecond, time.Millisecond
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/hermes_box/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(raw), "\n")
	}
	const example = "Explain this error and how to fix it"
	rest := read("row-off-ready")
	free := strings.Replace(rest, "❯ "+example, "❯ ", 1)
	edge := strings.Repeat("─", 80)
	if !strings.HasSuffix(free, "\n"+edge+"\n❯ \n"+edge) {
		t.Fatalf("not the box of the screen: %q", free[len(free)-600:])
	}
	box := func(screen, text string) string { return strings.Replace(screen, "❯ \n", "❯ "+text+"\n", 1) }
	on := strings.Replace(free, "\n"+edge+"\n❯ ", "\n ☤ lab │ ⏲ 2s\n"+edge+"\n❯ ", 1)
	quoted := "● what does this line say\n ☤ lab │ ⏲ 2s\n" + edge + "\nand more of it\n" + free
	narrow := strings.ReplaceAll(free, edge, edge[:len(edge)/2])
	long, working := read("row-off-long-text"), read("row-off-long-text-question")
	_, message, _ := strings.Cut(long[:strings.LastIndex(long, "\n")], "\n"+strings.Repeat("─", 40)+"\n❯ ls -la\n")
	message = strings.Repeat("a row before it\n", 3) + strings.Repeat("─", 40) + "\n❯ ls -la\n" + message[strings.LastIndex(message, "LRya"):]
	rows := func(n int) string { return strings.TrimSuffix(strings.Repeat("a row of the text\n", n), "\n") }
	for name, tc := range map[string]struct {
		before, after, message string
		keys                   int
		final                  bool
	}{
		"short":                            {free, box(free, "hello"), "hello", 2, false},
		"eight rows":                       {free, box(free, rows(8)), rows(8), 2, false},
		"nine rows":                        {free, box(free, rows(9)), rows(9), 0, true},
		"400 characters":                   {free, box(free, strings.Repeat("x", 400)), strings.Repeat("x", 400), 2, false},
		"640 characters":                   {free, free, strings.Repeat("x", 640), 0, true},
		"wide letters":                     {free, free, strings.Repeat("漢", 320), 0, true},
		"the same in a narrow window":      {narrow, narrow, strings.Repeat("x", 400), 0, true},
		"a status row in it":               {free, free, "look\n ☤ lab │ 2s", 0, true},
		"a line across the window in it":   {free, free, "look\n" + edge + "\nhere", 0, true},
		"long, the row is on":              {on, box(on, rows(8)), rows(8), 2, false},
		"nine rows, the row is on":         {on, box(on, rows(9)), rows(9), 2, false},
		"a quoted status row above":        {quoted, quoted, rows(9), 0, true},
		"a quoted status row above, short": {quoted, box(quoted, "hello"), "hello", 2, false},
		"the recorded text":                {free, long, message, 0, true},
		"the row goes while we type":       {on, long, message, 1, false},
		"the same, it is working by then":  {on, working, message, 1, false},
		"the row goes, nine rows":          {on, box(free, rows(9)), rows(9), 1, false},
		"the row goes, short":              {on, box(free, "hello"), "hello", 2, false},
		"the window gets smaller, 400":     {free, box(narrow, strings.Repeat("x", 400)), strings.Repeat("x", 400), 1, false},
		"the prompt is gone, a short text": {free, strings.Replace(free, "❯ \n", "hello\n", 1), "hello", 1, false},
	} {
		pane := &boxPane{before: tc.before, after: tc.after}
		err := Gated(pane, GateCustom).SetHermes().SetEchoWait(time.Millisecond).SendKeysAndEnter(tc.message)
		if len(pane.sent) != tc.keys || (err == nil) != (tc.keys == 2) {
			t.Errorf("%s: sent %d batches, error %v; want %d", name, len(pane.sent), err, tc.keys)
		}
		var refused *InputBoundaryError
		if final := errors.As(err, &refused) && refused.Final; final != tc.final || final && err.Error() != hermesRowOffRefusal {
			t.Errorf("%s: error %v, final %v, want %v", name, err, final, tc.final)
		}
	}
}
