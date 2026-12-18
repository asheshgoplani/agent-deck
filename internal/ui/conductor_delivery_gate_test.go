package ui

import (
	"strings"
	"sync"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PR #3619 review (Claude finding 2, Codex finding 1): TUI watcher dispatch
// and the conductor /clear + heartbeat typed with no input gate, and pressed
// up to three blind Enters on tools whose composer it cannot read. Every key
// now goes through send.Gated.

var gateMenus = map[string]string{
	"claude": "Read file\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No, and tell Claude what to do differently (esc)\n",
	"codex": "  Would you like to run the following command?\n  $ rm -rf build\n› 1. Yes, proceed (y)\n" +
		"  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel\n",
	"gemini": "╭─────────────────────────────────────╮\n│ Allow execution of: 'rm'?           │\n" +
		"│ ● 1. Yes, allow once                │\n│   2. No, suggest changes (esc)      │\n╰─────────────────────────────────────╯\n",
	"antigravity":    "Do you trust the contents of this project?\n> 1. Yes, trust this folder\n  2. No, exit\n",
	"my-custom-tool": "Apply these changes?\n▸ 1. Apply\n  2. Discard\n",
}

var gateReady = map[string]func(string) string{
	"claude": func(in string) string {
		rule := strings.Repeat("─", 40)
		return "prior output\n" + rule + "\n❯ " + in + "\n" + rule + "\n  ? for shortcuts\n"
	},
	"codex": func(in string) string {
		if in == "" {
			in = "Ask Codex to do anything"
		}
		return "• Worked for 1m 2s\n› " + in + "\n  gpt-6-sol · /work/sb · Context 100% left\n"
	},
	"gemini": func(in string) string {
		if in == "" {
			in = "Type your message"
		}
		return "╭──────────────────────╮\n│ > " + in + "  │\n╰──────────────────────╯\n"
	},
	"antigravity": func(in string) string {
		if in != "" {
			in = " " + in
		}
		return "────────────────\n>" + in + "\n────────────────\n? for shortcuts\n"
	},
	"my-custom-tool": func(in string) string { return "ready\n> " + in },
}

type gateConductorPane struct {
	mu          sync.Mutex
	frame       func(string) string
	menu        string
	flipped     bool
	flipOnEnter bool
	draft       string
	keys        int
	enters      int
	chunks      int
}

func (p *gateConductorPane) CapturePaneFresh() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.flipped {
		return p.menu, nil
	}
	return p.frame(p.draft), nil
}

func (p *gateConductorPane) GetStatus() (string, error) { return "waiting", nil }

func (p *gateConductorPane) SendKeysAndEnter(s string) error {
	return p.SendKeysAndEnterChecked(s, nil, nil)
}

func (p *gateConductorPane) SendKeysAndEnterChecked(s string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.mu.Lock()
	p.keys++
	p.draft += s
	p.mu.Unlock()
	if check != nil {
		raw, err := capture()
		if ok, err := check(raw, err); !ok {
			return err
		}
	}
	return p.SendEnter()
}

func (p *gateConductorPane) SendEnter() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.enters++
	if p.flipOnEnter {
		p.flipped = true
	}
	return nil
}

func (p *gateConductorPane) SendKeysChunked(s string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.chunks++
	p.draft += s
	return nil
}

func (p *gateConductorPane) counts() (int, int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.keys, p.enters, p.chunks
}

// A conductor pane that shows a menu (no composer, so the draft guard saw
// nothing to protect) gets no keys and no Enter.
func TestConductorDelivery_MenuGetsNoKeys(t *testing.T) {
	for tool, menu := range gateMenus {
		t.Run(tool, func(t *testing.T) {
			p := &gateConductorPane{frame: gateReady[tool], menu: menu, flipped: true}
			err := deliverConductor(p, tool, "Heartbeat: check your sessions")
			if keys, enters, _ := p.counts(); keys != 0 || enters != 0 || err == nil {
				t.Fatalf("%s: watcher delivery typed %d batch(es) and pressed %d Enter(s) into a menu; err=%v", tool, keys, enters, err)
			}
		})
	}
}

// The menu opens after the delivery's Enter (a tool asks for approval of the
// turn it just started): no retry Enter may answer it. At most the submit
// itself is pressed; a draft guard that cannot read the tool's composer
// (#3660 reads antigravity's frame with Claude's reader) refuses before the
// paste, so no Enter at all is also safe.
func TestConductorDelivery_BlindEnterNeverReachesMenu(t *testing.T) {
	for _, tool := range []string{"gemini", "antigravity", "my-custom-tool"} {
		t.Run(tool, func(t *testing.T) {
			p := &gateConductorPane{frame: gateReady[tool], menu: gateMenus[tool], flipOnEnter: true}
			_ = deliverConductor(p, tool, "Heartbeat: check your sessions")
			if keys, enters, _ := p.counts(); enters > 1 || enters != keys {
				t.Fatalf("%s: %d paste(s), %d Enter(s), want at most the submit after its paste", tool, keys, enters)
			}
		})
	}
}

// Codex review finding 5: TUI "send output to session" pastes through the
// gate.
func TestSendOutput_MenuGetsNoKeys(t *testing.T) {
	for tool, menu := range gateMenus {
		t.Run(tool, func(t *testing.T) {
			p := &gateConductorPane{frame: gateReady[tool], menu: menu, flipped: true}
			err := sendOutputInto(p, tool, "--- Output from [worker] ---\n1\n--- End output ---\n")
			if _, _, chunks := p.counts(); chunks != 0 || err == nil {
				t.Fatalf("%s: send output pasted %d batch(es) into a menu; err=%v", tool, chunks, err)
			}
		})
	}
}
