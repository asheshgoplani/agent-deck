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

// askingPane is a program that takes a message and opens a question asks later.
// Its screen lags late behind what the program has done: until then it shows the
// message in the box. blind counts the Enters after the message was taken.
type askingPane struct {
	mu        sync.Mutex
	asks      time.Duration // from the submit to the question
	late      time.Duration // from a change to the screen that shows it
	swallow   int           // Enters lost while the message is in the box
	body      string        // in the box
	submitted time.Time
	turns     int
	blind     int
	enters    int
	typed     int
}

func (p *askingPane) screen() string {
	div := strings.Repeat("─", 60)
	switch since := time.Since(p.submitted) - p.late; {
	case p.submitted.IsZero() || since < 0:
		return "some prior output\n" + div + "\n\x1b[39m❯ " + p.body + "\n" + div + "\n  auto mode on\n"
	case since < p.asks:
		return "some prior output\n" + div + "\n\x1b[39m❯ \n" + div + "\n  auto mode on\n"
	}
	return "some prior output\n" + div + "\nBash command\n  make clean\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\n Esc to cancel\n"
}

func (p *askingPane) enter() {
	p.enters++
	switch {
	case !p.submitted.IsZero() || p.body == "":
		p.blind++
	case p.swallow > 0:
		p.swallow--
	default:
		p.submitted = time.Now()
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
	p.typed++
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

// The first message of a session gets one Enter, also when the screen shows it in
// the input box long after it was taken, and when that Enter was lost. Then the
// user is told that it is not confirmed.
func TestOneEnterForTheFirstMessage(t *testing.T) {
	const msg = "please tidy up the build folder"
	for _, late := range []time.Duration{0, 200, 600} {
		for _, asks := range []time.Duration{0, 50, 300} {
			for _, lost := range []int{0, 1} {
				t.Run(fmt.Sprintf("screen %dms late/asks after %dms/%d lost", late, asks, lost), func(t *testing.T) {
					t.Parallel()
					p := &askingPane{asks: asks * time.Millisecond, late: late * time.Millisecond, swallow: lost}
					pane := GatedPane(p, "claude")
					if _, err := send.TypeAndSubmitReport(pane, msg, 0, false, true, nil); err != nil {
						t.Fatal(err)
					}
					warning := confirmFirstMessage(pane, p.GetStatus, msg, true, 20*time.Millisecond)
					if p.typed != 1 || p.enters != 1 || p.turns != 1-lost || p.blind != 0 {
						t.Errorf("typed %d times, %d Enters, taken %d times, %d Enters after that", p.typed, p.enters, p.turns, p.blind)
					}
					if told := strings.Contains(warning, "Enter was pressed, but the message is not confirmed"); told != (lost == 1) {
						t.Errorf("warning = %q", warning)
					}
				})
			}
		}
	}
}
