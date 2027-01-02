package tmux

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClaudeLastLook(t *testing.T) {
	for _, tc := range []struct{ name, update string }{{"draft", ""}, {"question", "  ❯ 1. Yes"}, {"spinner", "✽ Thinking…"}, {"interrupt", "esc to interrupt"}, {"permission", "  Waiting for permission…"}, {"permission icon", "✻ Waiting for permission…"}, {"composite", "Space to select · Enter to confirm"}, {"ellipsis", "· Working..."}, {"plan", "Claude has a question for you."}, {"suggestion", "Claude has a suggestion for you."}, {"plan nbsp", "Claude has a question for you.\u00a0"}} {
		t.Run(tc.name, func(t *testing.T) {
			s := startPaneRunning(t, "lastlook-"+time.Now().Format("150405000000"), `printf '  1. Earlier output\n  ctrl+g to edit in vim\n─────────────────\n❯\302\2401. Check logs (enter to confirm)\n'; read -r line; printf 'RECEIVED\n'; sleep 60`, "claude", "Check logs")
			p, err := s.PinPane()
			if err != nil {
				t.Fatal(err)
			}
			p = p.GuardClaude()
			err = p.SendEnterChecked(func() error {
				raw, e := p.CapturePaneFresh()
				if e != nil {
					return e
				}
				size, err := s.tmuxCmd("display-message", "-p", "-t", p.ID(), "#{pane_width}").Output()
				if err != nil {
					t.Fatal(err)
				}
				width, err := strconv.Atoi(strings.TrimSpace(string(size)))
				if err != nil {
					t.Fatal(err)
				}
				p.ExpectClaudeEditor(width, strings.Count(raw, "\n"), 2)
				if tc.update == "" {
					return nil
				}
				if e := s.tmuxCmd("send-keys", "-t", p.ID(), "-l", tc.update).Run(); e != nil {
					return e
				}
				waitClaudeRow(t, s, tc.update)
				return nil
			})
			if tc.update == "" {
				if err != nil {
					t.Fatal(err)
				}
				waitClaudeRow(t, s, "RECEIVED")
				return
			}
			if !errors.Is(err, ErrClaudeChanged) {
				t.Fatalf("expected Enter withheld, got %v", err)
			}
		})
	}
}

func waitClaudeRow(t *testing.T, s *Session, text string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		pane, err := s.CapturePaneFresh()
		if err == nil && strings.Contains(StripANSI(pane), text) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("missing %q", text)
}
