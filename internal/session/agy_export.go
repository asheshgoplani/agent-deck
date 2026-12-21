package session

import (
	"errors"
	"strings"
)

// AntigravityExchange is portable context for the disposable owner journal.
// The caller supplies the original inbound text, never the full model prompt.
type AntigravityExchange struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// ExportAntigravity projects only a verified turn. Refuse an incomplete pair
// rather than silently cutting the question or final answer.
func (t AgyTurn) ExportAntigravity(user string, budget int) (AntigravityExchange, error) {
	if !t.verified || strings.TrimSpace(user) == "" || len(user)+len(t.Reply) > budget {
		return AntigravityExchange{}, errors.New("incomplete Antigravity exchange")
	}
	return AntigravityExchange{User: user, Assistant: t.Reply}, nil
}
