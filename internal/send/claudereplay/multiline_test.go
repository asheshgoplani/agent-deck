package claudereplay

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Replay the captured Claude Code pane before and after the paste.
type pane struct {
	empty, typed, pasted string
	enters               int
}

func (p *pane) CapturePaneFresh() (string, error) {
	if p.pasted == "" {
		return p.empty, nil
	}
	return p.typed, nil
}

func (p *pane) SendKeysAndEnterChecked(text string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.pasted = text
	if ok, err := check(capture()); !ok || err != nil {
		return err
	}
	p.enters++
	return nil
}

func TestClaudeMultilineEditorHint(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile("../testdata/3839/32-short." + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	p := &pane{empty: read("before"), typed: read("after")}
	const message = "first\nsecond"
	err := send.Gated(p, send.GateClaude).SendKeysAndEnter(message)
	if p.pasted != message || p.enters != 1 || err != nil {
		t.Fatalf("paste %q, Enter count %d, error %v", p.pasted, p.enters, err)
	}
}
