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
	}
}
