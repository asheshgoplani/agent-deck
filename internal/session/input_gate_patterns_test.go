package session

import (
	"strings"
	"sync"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// echoPane draws frame with what was typed so far; it counts batches.
type echoPane struct {
	mu     sync.Mutex
	frame  func(typed string) string
	draft  string
	pastes int
	enters int
}

func (p *echoPane) CapturePaneFresh() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.frame(p.draft), nil
}
func (p *echoPane) SendEnter() error { p.mu.Lock(); p.enters++; p.mu.Unlock(); return nil }
func (p *echoPane) SendKeysAndEnter(k string) error {
	p.mu.Lock()
	p.pastes++
	p.draft += k
	p.mu.Unlock()
	return p.SendEnter()
}
func (p *echoPane) SendKeysAndEnterChecked(k string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.mu.Lock()
	p.pastes++
	p.draft += k
	p.mu.Unlock()
	if check != nil {
		pane, err := capture()
		if ok, cerr := check(pane, err); !ok {
			return cerr
		}
	}
	return p.SendEnter()
}

// PR #3619 round 2 (Claude finding 3, Fable finding 2): GatedPane judges a
// custom tool by the prompt_patterns configured for it in config.toml, so
// its ready TUI composer gets the send instead of being refused for not
// looking like a shell prompt.
func TestGatedPane_CustomToolUsesConfiguredPromptPatterns(t *testing.T) {
	oldCache := userConfigCache
	t.Cleanup(func() { userConfigCache = oldCache })
	userConfigCache = &UserConfig{Tools: map[string]ToolDef{
		"my-tui": {Command: "my-tui", PromptPatterns: []string{"Type your message"}},
	}}
	box := strings.Repeat("─", 40)
	p := &echoPane{frame: func(in string) string {
		if in == "" {
			in = "Type your message"
		}
		return "╭" + box + "╮\n│ > " + in + "\n╰" + box + "╯\n  ~/work   my-model   (100% context left)\n"
	}}
	_, err := send.TypeAndSubmitReport(GatedPane(p, "my-tui"), "run the tests", 0, false, false, nil)
	if err != nil || p.pastes != 1 || p.enters != 1 {
		t.Fatalf("custom tool with prompt_patterns: pastes=%d enters=%d err=%v, want one paste and one Enter", p.pastes, p.enters, err)
	}
	// The same tool still refuses a menu at its input.
	m := &echoPane{frame: func(string) string { return "Apply these changes?\n▸ 1. Apply\n  2. Discard\n" }}
	_, _ = send.TypeAndSubmitReport(GatedPane(m, "my-tui"), "run the tests", 0, false, false, nil)
	if m.pastes != 0 || m.enters != 0 {
		t.Fatalf("custom tool menu: pastes=%d enters=%d, want no keys", m.pastes, m.enters)
	}
}

// A built-in pattern tool's user prompt_patterns_extra count too.
func TestGatedPane_PatternToolUsesUserPromptPatternsExtra(t *testing.T) {
	oldCache := userConfigCache
	t.Cleanup(func() { userConfigCache = oldCache })
	userConfigCache = &UserConfig{Tools: map[string]ToolDef{
		"kimi": {PromptPatternsExtra: []string{"kimi ready>"}},
	}}
	p := &echoPane{frame: func(in string) string { return "welcome\nkimi ready> " + in }}
	_, err := send.TypeAndSubmitReport(GatedPane(p, "kimi"), "run the tests", 0, false, false, nil)
	if err != nil || p.pastes != 1 || p.enters != 1 {
		t.Fatalf("kimi with prompt_patterns_extra: pastes=%d enters=%d err=%v, want one paste and one Enter", p.pastes, p.enters, err)
	}
}
