package tmux

import (
	"os"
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
		"at rest":                    {rest, ""},
		"at rest, wide":              {wide, ""},
		"at rest after the start":    {read("rest-start-80"), ""},
		"at rest, menu under it":     {read("menu-80"), ""},
		"turn":                       {turn, "a turn is running"},
		"turn, only the clock shows": {strings.Replace(turn, "☤ ❯", "text", 1), "a turn is running"},
		"question":                   {read("question-200"), "it is waiting for you"},
		"/bg task":                   {job("▶ 1"), "a background task is running"},
		"process":                    {job("⚙ 2"), ""},
		"process and /bg task":       {job("▶ 1 │ ⚙ 2"), "a background task is running"},
		"sub-agent":                  {job("⛓ 1"), ""},
		"password":                   {strings.Replace(rest, "\n❯", "\n🔐 ❯", 1), "it is waiting for you"},
		"slow command":               {strings.Replace(rest, "\n❯", "\n⠹ ❯", 1), "a command is running"},
		"named profile":              {strings.Replace(rest, "\n❯", "\ncoder ❯", 1), ""},
		"narrow, at rest":            {narrow("❯ "), ""},
		"narrow, turn":               {narrow("☤ msg=interrupt"), "a turn is running"},
		"narrow, question":           {narrow("⚠ "), "it is waiting for you"},
		"no status row":              {"text\n" + strings.Repeat("─", 80) + "\n☤ ❯ msg\n" + strings.Repeat("─", 80) + "\n", "a turn is running"},
		"no input row":               {"Traceback (most recent call last):\n$ ", "its input row is not on the screen"},
		"no status row, at rest":     {noStatus, ""},
		"bare table over the box":    {"│ one │ two │\n├─────┼─────┤\n│ 1   │ 2   │\n" + line + "\n❯ \n" + line + "\n", ""},
		"no status row, question":    {strings.Replace(noStatus, "\n❯", "\n⚠ ❯", 1), "it is waiting for you"},
		"theme ares":                 {read("theme-ares-80"), ""},
		"theme sisyphus":             {read("theme-sisyphus-80"), ""},
		"theme, question":            {strings.Replace(read("theme-ares-80"), "\n⚔", "\n⚠ ⚔", 1), "it is waiting for you"},
		"theme, turn":                {strings.Replace(read("theme-sisyphus-80"), "\n◉", "\n☤ ◉", 1), "a turn is running"},
		"voice is being read":        {strings.Replace(rest, "\n❯", "\n◉ ❯", 1), "it is busy"},
		"model picker":               {read("model-picker-81"), "it is waiting for you"},
		"command palette":            {read("palette-81"), "it is waiting for you"},
		"answer ends in a table":     {answer("│ one │ two │\n├─────┼─────┤\n│ 1   │ 2   │"), ""},
		"palette, its head is gone":  {strings.Join(strings.Split(read("palette-81"), "\n")[5:], "\n"), "it is waiting for you"},
		"answer ends in a frame":     {answer("╭───────╮\n│ hello │\n╰───────╯"), ""},
		"answer ends in a plain one": {answer(wideRow + "\n│ hello │"), ""},
		"long text, a sign first":    {strings.Replace(wide, "\n❯", "\n⚠ look at this", 1), ""},
		"empty":                      {"", "its input row is not on the screen"},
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
			if got := HermesHold(strings.Join(lines, "\n")); got != "it is waiting for you" {
				t.Errorf("%s columns, a question over a long text, hint %q: %q", width, hint, got)
			}
		}
	}
}
