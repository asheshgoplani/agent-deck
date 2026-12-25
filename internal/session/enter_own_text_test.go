package session

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// askingPane is a program that takes a message, empties its input box, and opens
// a question a moment later. blind counts the Enters that met no message.
type askingPane struct {
	mu        sync.Mutex
	asks      time.Duration // from the submit to the question
	swallow   int           // Enters lost while the message is in the box
	body      string        // in the box
	submitted time.Time
	turns     int
	blind     int
}

func (p *askingPane) screen() string {
	div := strings.Repeat("─", 60)
	switch {
	case p.body != "" || p.submitted.IsZero():
		return "some prior output\n" + div + "\n\x1b[39m❯ " + p.body + "\n" + div + "\n  auto mode on\n"
	case time.Since(p.submitted) < p.asks:
		return "some prior output\n" + div + "\n\x1b[39m❯ \n" + div + "\n  auto mode on\n"
	}
	return "some prior output\n" + div + "\nBash command\n  make clean\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\n Esc to cancel\n"
}

func (p *askingPane) enter() {
	switch {
	case p.body == "":
		p.blind++
	case p.swallow > 0:
		p.swallow--
	default:
		p.body, p.submitted = "", time.Now()
		p.turns++
	}
}

func (p *askingPane) CapturePaneFresh() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.screen(), nil
}

func (p *askingPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.mu.Lock()
	p.body += keys
	p.mu.Unlock()
	if check != nil {
		if ok, err := check(capture()); !ok {
			return err
		}
	}
	return p.SendEnter()
}

func (p *askingPane) SendEnter() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enter()
	return nil
}

func (p *askingPane) SendKeysAndEnter(keys string) error {
	return p.SendKeysAndEnterChecked(keys, p.CapturePaneFresh, nil)
}

func (p *askingPane) SendKeysChunked(string) error { return nil }
func (p *askingPane) SendCtrlC() error             { return nil }
func (p *askingPane) GetStatus() (string, error)   { return "waiting", nil }

// The first message of a session: once it is submitted no further Enter goes
// out, and a lost Enter is pressed again.
func TestNoEnterAfterTheFirstMessageIsSubmitted(t *testing.T) {
	const msg = "please tidy up the build folder"
	for _, asks := range []time.Duration{50, 150, 300, 500} {
		for _, swallow := range []int{0, 1} {
			t.Run(fmt.Sprintf("%dms/%d lost", asks, swallow), func(t *testing.T) {
				t.Parallel()
				p := &askingPane{asks: asks * time.Millisecond, swallow: swallow}
				pane := GatedPane(p, "claude")
				if _, err := send.TypeAndSubmitReport(pane, msg, 0, false, true, nil); err != nil {
					t.Fatal(err)
				}
				_ = confirmFirstMessage(pane, p.GetStatus, msg, true, 20*time.Millisecond)
				if p.turns != 1 || p.blind != 0 {
					t.Errorf("the message went out %d times and %d more Enter(s) followed, want once and none", p.turns, p.blind)
				}
			})
		}
	}
}
