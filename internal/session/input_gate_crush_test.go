package session

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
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
		t.Run(screen, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, message := range []string{"hello there", "1. run the tests\n2. fix lint"} {
				p := &echoPane{frame: func(typed string) string {
					if typed == "" {
						return string(raw)
					}
					rows, lines := strings.Split(string(raw), "\n"), strings.Split(typed, "\n")
					for i, row := range rows {
						if m := prompt.FindStringSubmatch(row); m != nil && strings.HasPrefix(rows[i+1], " :::") {
							rows[i] = m[1] + lines[0]
							if len(lines) > 1 {
								rows[i+1] = " ::: " + lines[1]
							}
						}
					}
					return strings.Join(rows, "\n")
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
