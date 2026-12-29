package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// screenPane is a pane that shows one screen and records what is sent to it.
type screenPane struct {
	screen string
	sent   []string
}

func (p *screenPane) CapturePaneFresh() (string, error) { return p.screen, nil }

func (p *screenPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.sent = append(p.sent, keys)
	if ok, err := check(capture()); !ok {
		return err
	}
	p.sent = append(p.sent, "Enter")
	return nil
}

func (p *screenPane) SendEnter() error { p.sent = append(p.sent, "Enter"); return nil }

// While Gemini CLI 0.74.1, Copilot CLI 1.0.129 or OpenCode 1.19.6 works, a
// message is refused before the first key.
func TestNothingIsTypedWhileTheAgentWorks(t *testing.T) {
	files, err := filepath.Glob("testdata/working_screens/*-working*.txt")
	if err != nil || len(files) < 6 {
		t.Fatalf("%d screens, error %v", len(files), err)
	}
	var rows testutil.Rows
	for _, file := range files {
		tool, _, _ := strings.Cut(filepath.Base(file), "-")
		screen, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for how, press := range map[string]func(*send.GatedPane) error{
			"message": func(g *send.GatedPane) error { return g.SendKeysAndEnter("fix step 1 of the list") },
			"enter":   (*send.GatedPane).SendEnter,
		} {
			rows.Add(strings.TrimSuffix(filepath.Base(file), ".txt")+"/"+how, func(t *testing.T) {
				pane := &screenPane{screen: string(screen)}
				err := press(GatedPane(pane, tool).SetEchoWait(1))
				if !errors.Is(err, send.ErrInputBoundary) || len(pane.sent) > 0 {
					t.Errorf("error %v, sent %q; want a refusal and nothing sent", err, pane.sent)
				}
			})
		}
	}
	rows.Run(t, 16)
}
