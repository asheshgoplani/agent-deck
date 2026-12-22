package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// bootingTarget is a sendRetryTarget over a bootingCodexPane.
type bootingTarget struct{ *bootingCodexPane }

func (bootingTarget) GetStatus() (string, error)   { return "waiting", nil }
func (bootingTarget) SendCtrlC() error             { return nil }
func (bootingTarget) SendKeysChunked(string) error { return errors.New("not used") }
func (b bootingTarget) SendKeysAndEnter(k string) error {
	return b.SendKeysAndEnterChecked(k, b.CapturePaneFresh, nil)
}

// Claude round-4 finding 2: the skill restart's "continue" is the sibling
// of the MCP one. It was sent through the gate with only the gate's 1 s
// first-input wait, so an agent still booting got nothing.
func TestRound4_SkillRestartContinueWaitsForTheComposer(t *testing.T) {
	p := &bootingCodexPane{readyAt: time.Now().Add(2500 * time.Millisecond)}
	err := skillContinue(bootingTarget{p}, "codex")
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || p.enters != 1 || !strings.Contains(p.draft, "continue") {
		t.Fatalf("continue after a slow boot: err=%v typed=%q enters=%d, want it typed and submitted", err, p.draft, p.enters)
	}
}

// ... and its refusal was thrown away: it is now printed, unless the
// output is JSON or quiet.
func TestRound4_SkillRestartContinueRefusalIsReported(t *testing.T) {
	var out bytes.Buffer
	skillContinueReport(errors.New("interactive menu open before the paste"), false, &out)
	if !strings.Contains(out.String(), "continue") || !strings.Contains(out.String(), "menu open") {
		t.Fatalf("refusal printed %q, want a warning that names it", out.String())
	}
	out.Reset()
	skillContinueReport(errors.New("x"), true, &out)
	if out.Len() != 0 {
		t.Fatalf("quiet/JSON printed %q, want nothing", out.String())
	}
}

// Claude round-4 finding 6: the context-verify pane embedded a raw
// *tmux.Session next to its InputGate marker, so its raw writers were
// promoted and trusted as gated.
func TestRound4_ContextVerifyPaneHasNoRawWriters(t *testing.T) {
	var p any = gatedContextPane{}
	for name, ok := range map[string]bool{
		"SendEnter": func() bool { _, ok := p.(interface{ SendEnter() error }); return ok }(),
		"SendKeys":  func() bool { _, ok := p.(interface{ SendKeys(string) error }); return ok }(),
		"SendKeysAndEnterChecked": func() bool {
			_, ok := p.(interface {
				SendKeysAndEnterChecked(string, func() (string, error), tmux.PostPasteCheck) error
			})
			return ok
		}(),
		"SendEnterChecked": func() bool { _, ok := p.(interface{ SendEnterChecked(func() error) error }); return ok }(),
	} {
		if ok {
			t.Errorf("gatedContextPane has the raw writer %s next to its InputGate marker", name)
		}
	}
}
