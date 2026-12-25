package tmux

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Screens of the real Hermes 0.21.7: a message goes out at rest only.
func TestHermesHold(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("testdata/hermes_hold/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	rest, wide, turn := read("rest-80"), read("rest-200"), read("turn-80")
	// The counters of the status row, as Hermes' own source draws them.
	job := func(count string) string { return strings.Replace(wide, " │ ⏲ ", " │ "+count+" │ ⏲ ", 1) }
	narrow := func(row string) string {
		return "some text\n ☤ lab · 2s\n" + strings.Repeat("─", 50) + "\n" + row + "\n"
	}
	noStatus := read("no-status-80")
	line, sides := strings.Repeat("─", 80), strings.Repeat("─", 78)
	answer := func(rows string) string {
		return "● show me\n" + line + "\n╭─ ☤ Hermes " + strings.Repeat("─", 67) + "╮\n" + rows + "\n╰" + sides + "╯\n" + line + "\n❯ \n" + line + "\n"
	}
	const wideRow = "| one | two |"
	for name, tc := range map[string]struct{ screen, want string }{
		"at rest":                     {rest, ""},
		"at rest, wide":               {wide, ""},
		"at rest after the start":     {read("rest-start-80"), ""},
		"at rest, menu under it":      {read("menu-80"), ""},
		"turn":                        {turn, "a turn is running"},
		"turn, only the clock shows":  {strings.Replace(turn, "☤ ❯", "text", 1), "a turn is running"},
		"question":                    {read("question-200"), "it is waiting for you"},
		"/bg task":                    {job("▶ 1"), "a background task is running"},
		"process":                     {job("⚙ 2"), ""},
		"process and /bg task":        {job("▶ 1 │ ⚙ 2"), "a background task is running"},
		"sub-agent":                   {job("⛓ 1"), ""},
		"password":                    {strings.Replace(rest, "\n❯", "\n🔐 ❯", 1), "it is waiting for you"},
		"slow command":                {strings.Replace(rest, "\n❯", "\n⠹ ❯", 1), "a command is running"},
		"named profile":               {strings.Replace(rest, "\n❯", "\ncoder ❯", 1), ""},
		"narrow, at rest":             {narrow("❯ "), ""},
		"narrow, turn":                {narrow("☤ msg=interrupt"), "a turn is running"},
		"narrow, question":            {narrow("⚠ "), "it is waiting for you"},
		"no status row":               {"text\n" + strings.Repeat("─", 80) + "\n☤ ❯ msg\n" + strings.Repeat("─", 80) + "\n", "a turn is running"},
		"no input row":                {"Traceback (most recent call last):\n$ ", "its input row is not on the screen"},
		"no status row, at rest":      {noStatus, ""},
		"bare table over the box":     {"│ one │ two │\n├─────┼─────┤\n│ 1   │ 2   │\n" + line + "\n❯ \n" + line + "\n", ""},
		"no status row, question":     {strings.Replace(noStatus, "\n❯", "\n⚠ ❯", 1), "it is waiting for you"},
		"theme ares":                  {read("theme-ares-80"), ""},
		"theme sisyphus":              {read("theme-sisyphus-80"), ""},
		"theme, question":             {strings.Replace(read("theme-ares-80"), "\n⚔", "\n⚠ ⚔", 1), "it is waiting for you"},
		"theme, turn":                 {strings.Replace(read("theme-sisyphus-80"), "\n◉", "\n☤ ◉", 1), "a turn is running"},
		"voice is being read":         {strings.Replace(rest, "\n❯", "\n◉ ❯", 1), "it is busy"},
		"model picker":                {read("model-picker-81"), "it is waiting for you"},
		"command palette":             {read("palette-81"), "it is waiting for you"},
		"drafts, no status row":       {read("drafts-no-status-80"), "its list of parked drafts is open"},
		"drafts, narrow":              {strings.Replace(read("drafts-no-status-80"), "╭─ 📌 Stash (2 items) ", "╭─ 📌 2 ", 1), "its list of parked drafts is open"},
		"drafts over a status row":    {strings.Replace(read("drafts-80"), "◷", "⏲", 1), "its list of parked drafts is open"},
		"drafts, our text in the box": {read("drafts-typed-no-status-92"), "its list of parked drafts is open"},
		"the same with a status row":  {strings.Replace(read("drafts-typed-90"), "⏱", "⏲", 1), "its list of parked drafts is open"},
		"the same during a turn":      {read("drafts-typed-90"), "a turn is running"},
		"drafts, closed again":        {strings.Replace(read("drafts-no-status-80"), "╭─ 📌 Stash", "╭─ Stash", 1), ""},
		"answer ends in a table":      {answer("│ one │ two │\n├─────┼─────┤\n│ 1   │ 2   │"), ""},
		"palette, its head is gone":   {strings.Join(strings.Split(read("palette-81"), "\n")[5:], "\n"), "it is waiting for you"},
		"answer ends in a frame":      {answer("╭───────╮\n│ hello │\n╰───────╯"), ""},
		"answer ends in a plain one":  {answer(wideRow + "\n│ hello │"), ""},
		"long text, a sign first":     {strings.Replace(wide, "\n❯", "\n⚠ look at this", 1), ""},
		"empty":                       {"", "its input row is not on the screen"},
	} {
		if got := HermesHold(tc.screen); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Hermes started at each width: its question holds a message back whatever the
// height, and its box at rest takes one.
func TestHermesHoldAtAnyWindowSize(t *testing.T) {
	for _, width := range []string{"100", "80", "60", "42", "30"} {
		read := func(state string) string {
			b, err := os.ReadFile("testdata/hermes_hold/width-" + width + "-" + state + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimRight(string(b), " \n")
		}
		if got := HermesHold(read("rest")); got != "" {
			t.Errorf("%s columns, at rest: %q", width, got)
		}
		lines := strings.Split(read("question"), "\n")
		for height := 4; height <= len(lines); height++ {
			if got := HermesHold(strings.Join(lines[len(lines)-height:], "\n")); got != "it is waiting for you" {
				t.Errorf("%s columns, the last %d rows of a question: %q", width, height, got)
			}
		}
		// A long text in the box has scrolled the question's icon away.
		for i := range lines {
			if strings.HasPrefix(lines[i], "⚠") {
				lines[i] = "seventh row of our text\nand its last one"
			}
		}
		for _, hint := range []string{"", "  ↑/↓ zum Auswählen  (296s)"} {
			for i := range lines {
				if hint != "" && strings.Contains(lines[i], "to select, Enter") {
					lines[i] = hint
				}
			}
			if got := HermesHold(strings.Join(lines, "\n")); got != "it may be waiting for you" || HermesAsks(got) {
				t.Errorf("%s columns, a question over a long text, hint %q: %q", width, hint, got)
			}
		}
	}
}

// Only a screen that shows the box from its first row on says what is in it.
func TestHermesBoxSure(t *testing.T) {
	line := strings.Repeat("─", 80) + "\n"
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"at rest":                         {" ☤ lab │ ⏲ 0s\n" + line + "❯ \n" + line, true},
		"no status row":                   {"text\n" + line + "❯ hello\n" + line, true},
		"a turn":                          {" ☤ lab │ ⏱ 1s\n" + line + "☤ ❯ \n" + line, true},
		"narrow, a turn":                  {" ☤ lab\n" + line[:44*3] + "\n☤\n", true},
		"a question":                      {" ☤ lab │ ⏱ 1s\n" + line + "⚠ ❯\n" + line, true},
		"a wrapped line":                  {" ☤ lab │ ⏲ 0s\n" + line + "─\n❯ hello\n" + line + "─\n", false},
		"the lines of the conversation":   {line + "● please run it\n" + line + "\nLAB-OK\n", false},
		"a message as the last":           {"text\n" + line + "● please run it\n", false},
		"no lines":                        {"Welcome\n\n❯ hello\n", false},
		"a long text, its prompt is gone": {" ☤ lab │ ⏲ 0s\n" + line + "and its last row\n" + line, false},
		"empty":                           {"", false},
	} {
		if got := HermesBoxSure(tc.screen); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// Hermes' box is found at any width, with and without its status row. A table is
// no edge of the box, wherever it stands, and the row of hints over the real edge
// is found all the same.
func TestHermesHint(t *testing.T) {
	const table = "  Name   Size\n  ────   ────\n  a.txt  12\n  Name   Size\n────────────\n  a.txt  12\n"
	line := regexp.MustCompile(`(?m)^─{8,}$`)
	for _, width := range []int{30, 42, 60, 64, 80, 100, 120} {
		for kind, want := range map[string]bool{"rest": false, "question": true} {
			// No recording has 64 or 120 columns: there the lines of another one have that width.
			recorded := map[int]int{64: 80, 120: 100}[width]
			if recorded == 0 {
				recorded = width
			}
			b, err := os.ReadFile(fmt.Sprintf("testdata/hermes_hold/width-%d-%s.txt", recorded, kind))
			if err != nil {
				t.Fatal(err)
			}
			screen := strings.TrimRight(string(b), "\n")
			if width != recorded {
				screen = line.ReplaceAllString(screen, strings.Repeat("─", width))
			}
			var rows []string
			for _, row := range strings.Split(screen, "\n") {
				if !strings.HasPrefix(row, " ☤ ") {
					rows = append(rows, row)
				}
			}
			for status, screen := range map[string]string{"status row": screen, "no status row": strings.Join(rows, "\n")} {
				at := strings.LastIndex(screen, "❯")
				end := len(screen)
				if i := strings.Index(screen[at:], "\n"); i >= 0 {
					end = at + i
				}
				for name, s := range map[string]string{
					"as recorded":                 screen,
					"a table in the conversation": "a file list:\n" + table + screen,
					"a table in the text":         screen[:end] + "\n" + strings.TrimSuffix(table, "\n") + screen[end:],
				} {
					if got := HermesHint(s); got != want {
						t.Errorf("%d columns, %s, %s, %s: hint %v, want %v", width, kind, status, name, got, want)
					}
					if why := HermesHold(s); !HermesBoxSure(s) || HermesBoxGuessed(s) || HermesAsks(why) != want || !want && why != "" {
						t.Errorf("%d columns, %s, %s, %s: %q, box sure %v", width, kind, status, name, why, HermesBoxSure(s))
					}
				}
			}
		}
	}
}
