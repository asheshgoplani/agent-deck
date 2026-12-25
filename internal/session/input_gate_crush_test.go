package session

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// A message is typed into Crush only while its own input box is on the screen,
// at rest, and nothing is drawn over the pane: Crush leaves the box in view
// under a dialog. The screens are recorded from Crush 1.2.1.
func TestGatedPane_CrushNeedsItsInputBox(t *testing.T) {
	oldCache := userConfigCache
	t.Cleanup(func() { userConfigCache = oldCache })
	userConfigCache = &UserConfig{}
	files, _ := filepath.Glob("../send/testdata/input_boxes/crush-*.txt")
	if len(files) < 40 {
		t.Fatalf("only %d recorded screens", len(files))
	}
	prompt := regexp.MustCompile(`^(   > |  !  )\S.*$`)
	var rows testutil.Rows
	for _, file := range files {
		screen := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "crush-"), ".txt")
		_, state, _ := strings.Cut(screen, "-")
		want := map[string]string{"start": "", "rest": "", "dialog": "not sent, a dialog is open", "chat": "the chat has the focus",
			"shell": "Crush is in shell mode", "attached": "text is waiting in the input box", "draft": "text is waiting in the input box", "nocolour": "or without --yolo"}[state]
		takes := state == "start" || state == "rest"
		if strings.HasPrefix(state, "work") {
			want = "Crush is working (a turn is running), nothing was typed"
		} else if strings.Contains(state, "-") {
			want = "text is waiting in the input box"
		}
		rows.Add(screen, func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, message := range []string{"hello there", "1. run the tests\n2. fix lint"} {
				p := &echoPane{frame: func(typed string) string {
					if typed == "" {
						return string(raw)
					}
					drawn, lines := strings.Split(string(raw), "\n"), strings.Split(typed, "\n")
					for i, row := range drawn {
						if m := prompt.FindStringSubmatch(row); m != nil && strings.HasPrefix(drawn[i+1], " :::") {
							drawn[i] = m[1] + lines[0]
							if len(lines) > 1 {
								drawn[i+1] = " ::: " + lines[1]
							}
						}
					}
					return strings.Join(drawn, "\n")
				}}
				_, err := send.TypeAndSubmitReport(GatedPane(p, "crush"), message, 0, false, false, nil)
				if takes && (err != nil || p.pastes != 1 || p.enters != 1) {
					t.Errorf("%q: pastes=%d enters=%d err=%v, want one paste and one Enter", message, p.pastes, p.enters, err)
				}
				if !takes && (p.pastes != 0 || p.enters != 0 || !errors.Is(err, send.ErrInputBoundary) || !strings.Contains(err.Error(), want)) {
					t.Errorf("%q: pastes=%d enters=%d err=%v, want no keys and %q", message, p.pastes, p.enters, err, want)
				}
			}
		})
	}
	rows.Run(t, 48)
}

// A message that starts with "/" never reaches Crush: it would open the list
// of commands there. A "/" further on is text.
func TestGatedPane_CrushSlashFirst(t *testing.T) {
	raw, err := os.ReadFile("../send/testdata/input_boxes/crush-120-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	for message, refused := range map[string]bool{"/status": true, " /tmp/x please look": true, "!ls": true, "exit": true, "look at /tmp/x": false} {
		p := &echoPane{frame: func(typed string) string {
			if typed == "" {
				return string(raw)
			}
			return regexp.MustCompile(`(?m)^   > .*$`).ReplaceAllLiteralString(string(raw), "   > "+typed)
		}}
		_, err := send.TypeAndSubmitReport(GatedPane(p, "crush"), message, 0, false, false, nil)
		if refused && (p.pastes != 0 || p.enters != 0 || err == nil || !strings.HasPrefix(err.Error(), "not sent: Crush ")) {
			t.Errorf("%q: pastes=%d enters=%d err=%v, want no keys", message, p.pastes, p.enters, err)
		}
		if !refused && (p.pastes != 1 || p.enters != 1 || err != nil) {
			t.Errorf("%q: pastes=%d enters=%d err=%v, want one paste and one Enter", message, p.pastes, p.enters, err)
		}
	}
}

// Hermes is refused such a message before the first key, on every way in: before it
// is queued, and by the gate. A shell and a program of one's own get it as it is.
func TestHermesIsRefusedABackslashAtTheEnd(t *testing.T) {
	message := `rm x \`
	for tool, refused := range map[string]bool{"hermes": true, " Hermes": true, "crush": true, "shell": false, "": false, "my-tool": false, "claude": false, "kimi": false} {
		if err := MessageRefusal(tool, message); (err != nil) != refused {
			t.Errorf("%q: %v", tool, err)
		}
	}
	p := &echoPane{frame: func(string) string { return "" }}
	err := GatedPane(p, "hermes").SendKeysAndEnter(message)
	if err == nil || !strings.Contains(err.Error(), "Hermes makes a line break") || p.pastes != 0 || p.enters != 0 {
		t.Errorf("%d pastes, %d Enters, %v", p.pastes, p.enters, err)
	}
}

// A tool of one's own that says which program it is gets what that program gets, and
// only while that program's input box is on the screen. Without that setting, and in a
// shell, the message goes out byte for byte.
func TestABackslashAtTheEndByCompatibleTool(t *testing.T) {
	oldCache := userConfigCache
	t.Cleanup(func() { userConfigCache = oldCache })
	userConfigCache = &UserConfig{Tools: map[string]ToolDef{
		"my-claude": {Command: "my-claude", CompatibleWith: "claude"},
		"my-codex":  {Command: "my-codex", CompatibleWith: "codex"},
		"my-agy":    {Command: "my-agy", CompatibleWith: "antigravity"},
		"my-own":    {Command: "my-own", PromptPatterns: []string{"own> "}},
	}}
	const message = `rm x \`
	rule := strings.Repeat("─", 80)
	claude := func(typed string) string {
		return "\n" + rule + "\n❯ " + typed + "\n" + rule + "\n  ? for shortcuts\n"
	}
	shell := func(typed string) string { return "user@host:~/proj$ " + typed }
	own := func(typed string) string { return "own> " + typed }
	for name, tc := range map[string]struct {
		tool  string
		frame func(string) string
		want  string // what is typed; "": nothing
	}{
		"claude":                      {"claude", claude, message + " "},
		"like claude, its box":        {"my-claude", claude, message + " "},
		"like claude, a shell":        {"my-claude", shell, ""},
		"like antigravity, a shell":   {"my-agy", shell, ""},
		"like codex, a shell":         {"my-codex", shell, ""},
		"a shell":                     {"shell", shell, message},
		"one's own, without the word": {"my-own", own, message},
	} {
		p := &echoPane{frame: tc.frame}
		_, err := send.TypeAndSubmitReport(GatedPane(p, tc.tool).SetEchoWait(time.Millisecond), message, 0, false, false, nil)
		enters := 1
		if tc.want == "" {
			enters = 0
		}
		if p.draft != tc.want || p.enters != enters || (err != nil) != (tc.want == "") {
			t.Errorf("%s: typed %q, %d Enters, %v; want %q", name, p.draft, p.enters, err, tc.want)
		}
	}
	// The space does not make it another message.
	if !promptMatches(message+" ", normalizeTurnPrompt(message)) || !promptMatches(message, normalizeTurnPrompt(message+" ")) {
		t.Error("the prompt with the space is read as another one")
	}
}
