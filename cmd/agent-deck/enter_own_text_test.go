package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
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

// A message is typed once and gets one Enter, also when the screen shows it in
// the input box long after it was taken, and when that Enter was lost. Then the
// answer is that it is not confirmed.
func TestOneEnterForAMessage(t *testing.T) {
	const msg = "please tidy up the build folder"
	sendAs := func(p *askingPane, noWait, guarded bool, checks int, delay, look time.Duration) error {
		tun := noWaitSendTuning()
		tun.requireInputPrompt = guarded
		tun.preflightWait, tun.settleDelay = time.Second, 0
		tun.retry.maxRetries, tun.retry.checkDelay, tun.retry.boxLook = checks, delay, look
		res, err := executeSend(session.GatedPane(p, "claude"), "claude", msg, noWait, tun)
		if err != nil && res.delivery != deliveryUnverified {
			return fmt.Errorf("delivery %s: %w", res.delivery, err)
		}
		return err
	}
	send := func(p *askingPane, noWait bool, checks int, delay, look time.Duration) error {
		return sendAs(p, noWait, false, checks, delay, look)
	}
	ways := map[string]func(*askingPane) error{
		"send --require-input-prompt":           func(p *askingPane) error { return sendAs(p, false, true, 100, 20*time.Millisecond, 0) },
		"send --require-input-prompt --no-wait": func(p *askingPane) error { return sendAs(p, true, true, 100, 20*time.Millisecond, 0) },
		"send":                                  func(p *askingPane) error { return send(p, false, 100, 20*time.Millisecond, 0) },
		"send --no-wait":                        func(p *askingPane) error { return send(p, true, 100, 20*time.Millisecond, 0) },
		"queue":                                 func(p *askingPane) error { return send(p, false, 10, 20*time.Millisecond, 2*time.Second) },
		"launch --no-wait": func(p *askingPane) error {
			gated, _, err := sendLaunchPromptNoWait(p, "claude", msg, time.Second)
			var warn strings.Builder
			verifyPromptConsumedAfterLaunch(gated, msg, 600*time.Millisecond, 50*time.Millisecond, &warn)
			if err == nil && strings.Contains(warn.String(), errEnterNotConfirmed.Error()) {
				err = errEnterNotConfirmed
			}
			return err
		},
	}
	var rows testutil.Rows
	for name, way := range ways {
		for _, late := range []time.Duration{0, 400, 1200} {
			for _, asks := range []time.Duration{0, 50, 300} {
				for _, lost := range []int{0, 1} {
					rows.Add(fmt.Sprintf("%s/screen %dms late/asks after %dms/%d lost", name, late, asks, lost), func(t *testing.T) {
						p := &askingPane{asks: asks * time.Millisecond, late: late * time.Millisecond, swallow: lost}
						err := way(p)
						if p.typed != 1 || p.enters != 1 || p.turns != 1-lost || p.blind != 0 {
							t.Errorf("typed %d times, %d Enters, taken %d times, %d Enters after that", p.typed, p.enters, p.turns, p.blind)
						}
						if err != nil && !strings.Contains(err.Error(), "Enter was pressed, but the message is not confirmed") {
							t.Errorf("answer after the Enter: %v", err)
						}
						if lost == 1 && !errors.Is(err, errEnterNotConfirmed) {
							t.Errorf("a message that stays in the box: %v, want %v", err, errEnterNotConfirmed)
						}
					})
				}
			}
		}
	}
	rows.Run(t, 24)
}
