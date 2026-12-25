package send

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The screens are Kimi Code 2.11.0 with one long line typed into its box. A box that
// has scrolled counts only when it shows several rows of the message's end.
func TestKimiDraft(t *testing.T) {
	steps := func(chars, last int) string {
		s := []string{fmt.Sprintf("BEGIN%d step1", chars)}
		for i := 2; i <= last; i++ {
			s = append(s, fmt.Sprintf("step%d", i))
		}
		return strings.Join(append(s, "stepENDXYZ"), " -> ")
	}
	holds := func(screen, message string) bool {
		box, ok := kimiBox(trimmedLines(screen))
		want := squash(message)
		return ok && (box.held == want || box.endsOf(want))
	}
	screens := map[string]string{}
	for name, message := range map[string]string{
		"80x24-300": steps(300, 29), "80x24-600": steps(600, 59),
		"80x24-1023": steps(1023, 101), "60x20-1023": steps(1023, 101), "120x40-1023": steps(1023, 101),
	} {
		b, err := os.ReadFile(filepath.Join("testdata", "kimi_drafts", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		screens[name] = string(b)
		if !holds(string(b), message) {
			t.Errorf("%s: the message is not found", name)
		}
		if !BoxStillHolds("kimi", string(b), message) {
			t.Errorf("%s: the message no longer counts as standing in the box", name)
		}
		if holds(string(b), message+" more") || holds(string(b), strings.Replace(message, "step29", "step92", 1)) && name == "80x24-300" {
			t.Errorf("%s: another message is found", name)
		}
	}
	tall, message := screens["80x24-600"], steps(600, 59)
	rows := strings.Split(tall, "\n")
	first := 0
	for i, row := range rows {
		if strings.Contains(row, "more") {
			first = i + 1
		}
	}
	keep := func(from int) string {
		return strings.Join(append(append([]string(nil), rows[:first]...), rows[first+from:]...), "\n")
	}
	for name, screen := range map[string]string{
		"no mark of hidden rows":  strings.Replace(tall, "↑ 2 more", "────────", 1),
		"a person's text on top":  strings.Replace(tall, "> -> step15", "> my step15", 1),
		"a person's text at last": strings.Replace(tall, "stepENDXYZ     ", "stepENDXYZ mine", 1),
		"the last row only":       strings.Replace(keep(6), "│   ->", "│ > ->", 1),
		"an empty box":            strings.Replace(keep(6), "│   -> step57 -> step58 -> step59 -> stepENDXYZ ", "│ >"+strings.Repeat(" ", 46), 1),
	} {
		if screen == tall || !strings.Contains(screen, "╭") {
			t.Fatalf("%s: the screen is not changed", name)
		}
		if holds(screen, message) {
			t.Errorf("%s: taken for the message:\n%s", name, screen)
		}
	}
}

// Kimi's shell-mode screen is not an input box: no Enter for it.
func TestKimiShellModeScreenIsNoInputBox(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "kimi_drafts", "80x24-shell-mode.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if box, ok := kimiBox(trimmedLines(string(b))); ok {
		t.Errorf("taken for an input box with %q", box.held)
	}
	empty := corpusFrame(t, "kimi-local-2.4.1-idle.txt")
	for _, message := range []string{"touch /tmp/lab/kp-kp-80x24-0.3-sp11 please", "touch /tmp/lab/kp-kp-80x24-0.3-sp11 please\nsecond line"} {
		p := &flipPane{frame: func(string) string { return empty }, menu: string(b), flipOnPaste: true}
		g := Gated(p, "kimi")
		g.SetEchoWait(300 * time.Millisecond)
		if err := g.SendKeysChunked(message); err != nil {
			t.Fatalf("typing: %v", err)
		}
		if err := g.SendEnter(); err == nil || p.enters != 0 {
			t.Errorf("%q: %d Enters, %v", message, p.enters, err)
		}
	}
}

// The box was there before the first key and a question has taken its place since: no
// Enter. Without a box before the first key, as with a prompt of the user's own, the
// prompt alone decides, also under the banner.
func TestKimiBoxIsGoneAfterTheTyping(t *testing.T) {
	fastInput(t)
	question, err := os.ReadFile(filepath.Join("testdata", "kimi_drafts", "banner-question.txt"))
	if err != nil {
		t.Fatal(err)
	}
	idle := corpusFrame(t, "kimi-local-2.4.1-idle.txt")
	banner, _, _ := strings.Cut(idle, " ✦ ")
	const message = "please say hello"
	p := &flipPane{frame: func(string) string { return idle }, menu: string(question), flipOnPaste: true}
	if err := Gated(p, "kimi").SetEchoWait(300 * time.Millisecond).SendKeysAndEnter(message); err == nil || len(p.typed) != 1 || p.enters != 0 {
		t.Errorf("box, then a question: typed %q, %d Enters, %v", p.typed, p.enters, err)
	}
	for name, above := range map[string]string{"own prompt": "welcome", "own prompt under the banner": banner + "\n\n\n"} {
		p := &flipPane{frame: func(typed string) string { return above + "\nkimi ready> " + typed }}
		if err := GatedWithPatterns(p, "kimi", userPatterns(t, "kimi ready>")).SetEchoWait(300 * time.Millisecond).SendKeysAndEnter(message); err != nil || p.enters != 1 {
			t.Errorf("%s: typed %q, %d Enters, %v", name, p.typed, p.enters, err)
		}
	}
}

// With no input box on the screen, a frame further up is not one that holds text.
func TestKimiQuestionUnderTheBanner(t *testing.T) {
	question, err := os.ReadFile(filepath.Join("testdata", "kimi_drafts", "banner-question.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if waiting, _ := kimiTextWaiting(trimmedLines(string(question))); !waiting {
		t.Error("the screen of the open question shows no banner")
	}
	banner, _, _ := strings.Cut(corpusFrame(t, "kimi-local-2.4.1-idle.txt"), " ✦ ")
	for name, screen := range map[string]string{
		"open question":               string(question),
		"a question of another shape": banner + "\n   Which one do you want?\n\n   Left or right\n\n   type to answer\n mock  ~/work\n",
		"starting":                    banner,
	} {
		if waiting, _ := kimiTextWaiting(trimmedLines(banner)); !waiting {
			t.Fatal("the banner has no frame")
		}
		p := &flipPane{frame: func(string) string { return screen }}
		err := Gated(p, "kimi").SendKeysChunked("please say hello")
		if err == nil || len(p.typed) != 0 {
			t.Errorf("%s: typed %q", name, p.typed)
			continue
		}
		if strings.Contains(err.Error(), "send or clear it") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A message Kimi has taken stands as "❯ text" in the conversation, over its empty box.
// That is not a message left in the box, while its turn runs or after it.
func TestKimiTakenMessageIsNotLeftInTheBox(t *testing.T) {
	for name, message := range map[string]string{
		"taken-turn-runs": "M0z a normal message after it",
		"taken-at-rest":   "w33q20z first line\nsecond line of it",
	} {
		b, err := os.ReadFile(filepath.Join("testdata", "kimi_drafts", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		screen, text := string(b), strings.ReplaceAll(message, "\n", " ")
		at := strings.LastIndex(screen, "│ >") + len("│ >")
		for _, tc := range []struct {
			screen string
			kept   bool
		}{
			{screen, false},
			{screen[:at] + " " + text + strings.TrimPrefix(screen[at:], strings.Repeat(" ", 1+len(text))), true},
		} {
			obs := NewObserver("kimi", message, PaneCapture{OK: true})
			obs.Observe(PaneCapture{OK: true, Raw: tc.screen})
			v := obs.Verdict(1, "1s")
			if kept := v.Outcome == OutcomeFailed && v.Failure == FailureComposerHolds; kept != tc.kept {
				t.Errorf("%s: %+v, want kept %v", name, v, tc.kept)
			}
			if kept := UnsentInBox("kimi", tc.screen, message); kept != tc.kept {
				t.Errorf("%s: unsent %v, want %v", name, kept, tc.kept)
			}
		}
	}
}
