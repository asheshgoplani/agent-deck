package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// bootingCodexPane shows a booting screen until readyAt, then Codex's
// composer with what was typed.
type bootingCodexPane struct {
	mu      sync.Mutex
	readyAt time.Time
	draft   string
	enters  int
}

func (p *bootingCodexPane) CapturePaneFresh() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.readyAt) {
		return "Starting MCP servers (1/3)…\n", nil
	}
	in := p.draft
	if in == "" {
		in = "Ask Codex to do anything"
	}
	return "• Restarted\n› " + in + "\n  gpt-6-sol · /work · Context 100% left\n", nil
}

func (p *bootingCodexPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.mu.Lock()
	p.draft += keys
	p.mu.Unlock()
	if check != nil {
		pane, err := capture()
		if ok, err := check(pane, err); !ok {
			return err
		}
	}
	return p.SendEnter()
}

func (p *bootingCodexPane) SendEnter() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enters++
	return nil
}

// Claude round-3 finding 4: after an MCP restart the agent is often still
// booting when "continue" is sent. main typed it blind and tmux buffered
// it; the gated send waits for the composer instead of being refused after
// the gate's 1 s first-input wait and dropped.
func TestRound3_MCPRestartContinueWaitsForTheComposer(t *testing.T) {
	p := &bootingCodexPane{readyAt: time.Now().Add(2500 * time.Millisecond)}
	err := mcpContinueSend(send.Gated(p, send.GateCodex))("continue")
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || p.enters != 1 || !strings.Contains(p.draft, "continue") {
		t.Fatalf("continue after a slow boot: err=%v typed=%q enters=%d, want it typed and submitted", err, p.draft, p.enters)
	}
}
