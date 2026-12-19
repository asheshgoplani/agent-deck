package tmux

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode"
)

// The submitted-prompt record (#3621 review B1). Antigravity keeps its
// conversation in its own store, so the pane is the only record agent-deck
// has of a turn, and a pane cannot show where the echoed prompt ends: a
// prompt with blank rows looks like prompt-then-reply. agent-deck therefore
// keeps a digest of the text it last submitted to the session, as a tmux
// user option on that session (it lives exactly as long as the pane, and
// every agent-deck process can read it). A reader matches the pane's echo
// against the digest to prove where the prompt ends; without that proof it
// treats every row after the echo as possibly the prompt.
//
// The digest is the prompt's length and SHA-256 with all whitespace removed
// (agy wraps and indents the echo). It holds no prompt text: a prompt can
// carry secrets, and the option is visible to anyone with access to the
// tmux server; a tmux command is also capped near 16 KiB.

// submittedPromptOption is the tmux user option holding the record.
const submittedPromptOption = "@agentdeck_submitted_prompt"

// SubmittedPrompt is the digest of the text agent-deck last submitted to a
// session.
type SubmittedPrompt struct {
	// Len is the byte length of the prompt with all whitespace removed.
	Len int `json:"n"`
	// Hash is the hex SHA-256 of the prompt with all whitespace removed.
	Hash string `json:"h"`
	// Before identifies the transcript immediately preceding this submit.
	// An older record or a failed capture can still help session output,
	// but cannot establish which turn completed.
	Before string `json:"b,omitempty"`
}

// StripAllSpace removes every Unicode whitespace character, NBSP included.
func StripAllSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) { // includes NBSP
			return -1
		}
		return r
	}, s)
}

// NewSubmittedPrompt builds the digest of text.
func NewSubmittedPrompt(text string) SubmittedPrompt {
	flat := StripAllSpace(MessageText(text))
	sum := sha256.Sum256([]byte(flat))
	return SubmittedPrompt{Len: len(flat), Hash: hex.EncodeToString(sum[:])}
}

// Matches reports whether flat (whitespace removed) is exactly the prompt.
func (p SubmittedPrompt) Matches(flat string) bool {
	if len(flat) != p.Len {
		return false
	}
	sum := sha256.Sum256([]byte(flat))
	return hex.EncodeToString(sum[:]) == p.Hash
}

// SetRecordSubmits makes every SendKeysAndEnter-family submit on this
// session record its text first (RecordSubmittedPrompt). Set per tool by the
// session layer; today only Antigravity, whose reply is read from the pane.
func (s *Session) SetRecordSubmits(record bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordSubmits = record
}

func (s *Session) recordsSubmits() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recordSubmits
}

const promptAtStart = "start"

// promptContext hashes up to 32 preceding nonblank rows. Older history
// can scroll out of CaptureFullHistory while this turn is being drawn.
// Ignore vertical spacing and indentation, and store no transcript text.
func promptContext(rows []string) string {
	h := sha256.New()
	n := 0
	for i := len(rows) - 1; i >= 0 && n < 32; i-- {
		line := strings.TrimSpace(rows[i])
		if line != "" {
			h.Write([]byte(line))
			h.Write([]byte{'\n'})
			n++
		}
	}
	if n == 0 {
		return promptAtStart
	}
	return hex.EncodeToString(h.Sum(nil))
}

// MatchesContext checks that the echo follows the transcript seen at
// submission. Without any preceding text we rely on the start of the
// pane, which a full scrollback capture cannot establish.
func (p SubmittedPrompt) MatchesContext(before []string, content string) bool {
	if p.Before != promptAtStart {
		return p.Before != "" && p.Before == promptContext(before)
	}
	// A fresh launch may draw a welcome banner before its first echo.
	if len(before) > 0 && strings.HasPrefix(strings.TrimSpace(before[0]), "Antigravity CLI ") {
		before = before[1:]
	}
	return strings.Count(content, "\n") < fullHistoryLines && promptContext(before) == promptAtStart
}

// RecordSubmittedPrompt records the prompt just before Enter. If the
// composer isn't readable, replace the previous record with a digest
// usable only for display.
func (s *Session) RecordSubmittedPrompt(text string) error {
	rec := NewSubmittedPrompt(text)
	if raw, err := s.CaptureFullHistory(); err == nil {
		if rows, _, ok := AntigravityTranscript(StripANSI(raw)); ok {
			rec.Before = promptContext(rows)
		}
	}
	return s.writeSubmittedPrompt(rec)
}

// RecordLaunchPrompt records a prompt passed on the command line. It
// precedes any turns in the new pane, even if agy has already drawn one.
func (s *Session) RecordLaunchPrompt(text string) error {
	rec := NewSubmittedPrompt(text)
	rec.Before = promptAtStart
	return s.writeSubmittedPrompt(rec)
}

func (s *Session) writeSubmittedPrompt(rec SubmittedPrompt) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := s.tmuxCmdContext(ctx, "set-option", "-q", "-t", s.Name, submittedPromptOption,
		base64.StdEncoding.EncodeToString(raw))
	_, err = commandCombinedOutput(cmd)
	return err
}

// ReadSubmittedPrompt returns the session's submitted-prompt record. ok is
// false when there is none or it cannot be read: the caller must then treat
// where the prompt ends as unknown.
func (s *Session) ReadSubmittedPrompt() (SubmittedPrompt, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := commandOutput(s.tmuxCmdContext(ctx, "show-options", "-qv", "-t", s.Name, submittedPromptOption))
	if err != nil {
		return SubmittedPrompt{}, false
	}
	return decodeSubmittedPrompt(strings.TrimSpace(string(out)))
}

func decodeSubmittedPrompt(value string) (SubmittedPrompt, bool) {
	if value == "" {
		return SubmittedPrompt{}, false
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return SubmittedPrompt{}, false
	}
	var p SubmittedPrompt
	if err := json.Unmarshal(raw, &p); err != nil || p.Len <= 0 || len(p.Hash) != 64 {
		return SubmittedPrompt{}, false
	}
	return p, true
}
