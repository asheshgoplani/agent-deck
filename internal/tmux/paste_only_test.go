package tmux

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// failKeySender records every tmux call and lets the ones with verb fail.
func failKeySender(t *testing.T, verb string) *[]string {
	t.Helper()
	calls := recordKeySender(t)
	record := keySenderExec
	keySenderExec = func(socket string, args ...string) *exec.Cmd {
		cmd := record(socket, args...)
		if args[0] == verb {
			return exec.Command("false")
		}
		return cmd
	}
	t.Cleanup(func() { keySenderExec = record })
	return calls
}

// A paste-only composer gets every body as one paste, whatever its length and
// whichever way it comes, and nothing at all when tmux cannot stage it.
func TestPasteOnly(t *testing.T) {
	sends := map[string]func(*Session, string) error{
		"SendKeysAndEnter": (*Session).SendKeysAndEnter,
		"SendKeysAndEnterToWindow": func(s *Session, m string) error {
			return s.SendKeysAndEnterToWindow(2, m)
		},
		"SendKeysChunked":           (*Session).SendKeysChunked,
		"InsertTextToPrimaryWindow": (*Session).InsertTextToPrimaryWindow,
	}
	bodies := map[string]string{
		"short":   "fix step 1 of the list",
		"slash":   "/model",
		"file":    "look at @README.md",
		"umlauts": "Grüße, bitte prüfen",
		"long":    strings.Repeat("step 1 of the list ", 270),
		"lines":   "one\ntwo\n\nthree",
	}
	for how, send := range sends {
		for what, body := range bodies {
			if how == "InsertTextToPrimaryWindow" && what == "lines" {
				continue
			}
			for _, broken := range []bool{false, true} {
				name := how + "/" + what
				verb := "none"
				if broken {
					name, verb = name+"/not staged", "load-buffer"
				}
				t.Run(name, func(t *testing.T) {
					calls := failKeySender(t, verb)
					s := &Session{Name: "paste-only"}
					s.SetPasteOnly(PasteOnlyAlways)
					err := send(s, body)
					joined := strings.Join(*calls, "\n")
					if strings.Contains(joined, "send-keys -l") {
						t.Errorf("typed the body; calls:\n%s", joined)
					}
					if !broken {
						if err != nil || strings.Count(joined, "paste-buffer -p -r -d -b ") != 1 {
							t.Errorf("error %v, want one paste; calls:\n%s", err, joined)
						}
						return
					}
					if !errors.Is(err, ErrPasteUnavailable) {
						t.Errorf("error %v, want ErrPasteUnavailable", err)
					}
					if strings.Contains(joined, "paste-buffer") || strings.Contains(joined, "Enter") {
						t.Errorf("something reached the pane; calls:\n%s", joined)
					}
				})
			}
		}
	}
}

// PasteOnlyOneKey covers a single character only; an answer to a prompt is
// always pressed.
func TestPasteOnlyOneKey(t *testing.T) {
	for body, pasted := range map[string]bool{"1": true, "y": true, "ü": true, " 2 ": true, "ok": false, "12": false, "step 1": false} {
		calls := recordKeySender(t)
		s := &Session{Name: "one-key"}
		s.SetPasteOnly(PasteOnlyOneKey)
		if err := s.SendKeysAndEnter(body); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(*calls, "\n"), "paste-buffer -p "); got != pasted {
			t.Errorf("%q: pasted %v, want %v", body, got, pasted)
		}
	}
}

// Quick approve presses a real key and a real Enter, whatever a tool's
// messages go out as (Claude, Codex, Antigravity).
func TestPressChoiceAndEnterKeepsRealKeys(t *testing.T) {
	for tool, set := range map[string]func(*Session){
		"claude": func(s *Session) { s.SetPasteOnly(PasteOnlyOneKey) },
		"codex":  func(s *Session) { s.SetPasteOnly(PasteOnlyAlways) },
		"antigravity": func(s *Session) {
			s.SetPasteOnly(PasteOnlyAlways)
			s.SetSubmitKey("M-m")
		},
	} {
		for window, target := range map[int]string{-1: "-t choice --", 3: "-t choice:3 --"} {
			calls := recordKeySender(t)
			s := &Session{Name: "choice"}
			set(s)
			if err := s.PressChoiceAndEnter(window, "1"); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 2 || !strings.Contains((*calls)[0], "send-keys -l "+target+" 1") || sentKey((*calls)[1]) != "Enter" {
				t.Errorf("%s, window %d: calls:\n%s", tool, window, strings.Join(*calls, "\n"))
			}
		}
	}
}

// A tool's own submit key is for messages, which go to a pinned pane. Shell
// lines and a person's Enter stay Enter.
func TestSubmitKeyIsForPinnedPanes(t *testing.T) {
	calls := recordKeySender(t)
	s := &Session{Name: "submit"}
	s.SetSubmitKey("M-m")
	p := &PinnedPane{s: s, id: "%7"}
	for _, step := range []struct {
		want string
		send func() error
	}{
		{"M-m", func() error { return p.SendKeysAndEnterCheckedGuarded("hello", nil, nil, nil) }},
		{"M-m", func() error { return p.SendEnterChecked(nil) }},
		{"Enter", func() error { return s.SendKeysAndEnter("export A=b") }},
		{"Enter", s.SendEnter},
		{"Enter", s.SendEnterToPrimaryWindow},
	} {
		if err := step.send(); err != nil {
			t.Fatal(err)
		}
		if got := sentKey((*calls)[len(*calls)-1]); got != step.want {
			t.Errorf("last key %q, want %q; calls:\n%s", got, step.want, strings.Join(*calls, "\n"))
		}
	}
}
