package main

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// PR #3619: every key `session send`, `launch -m`, a draft, a verify nudge
// or a skill restart types into an agent pane goes through the input gate
// (send.Gated). A menu that opened after the readiness wait gets no keys and
// no Enter, and a frame that is not the tool's ready composer refuses.

// boundaryMenus is one open menu per tool family, as each tool draws it.
var boundaryMenus = map[string]string{
	"claude": "Read file\n\n" +
		" Do you want to proceed?\n" +
		" ❯ 1. Yes\n" +
		"   2. Yes, and don't ask again for this project\n" +
		"   3. No, and tell Claude what to do differently (esc)\n",
	"codex": "• I'll list the files.\n" +
		"  Would you like to run the following command?\n" +
		"  $ rm -rf build\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. No, and tell Codex what to do differently (esc)\n" +
		"\n" +
		"  Press enter to confirm or esc to cancel\n",
	"gemini": "╭──────────────────────────────────────────╮\n" +
		"│ ?  Shell rm -rf build                    │\n" +
		"│                                          │\n" +
		"│ Allow execution of: 'rm'?                │\n" +
		"│                                          │\n" +
		"│ ● 1. Yes, allow once                     │\n" +
		"│   2. Yes, allow always ...               │\n" +
		"│   3. No, suggest changes (esc)           │\n" +
		"╰──────────────────────────────────────────╯\n",
	"antigravity": "Do you trust the contents of this project?\n" +
		"> 1. Yes, trust this folder\n" +
		"  2. No, exit\n",
	"shell": "$ ./deploy.sh\n" +
		"? Overwrite the production config?\n" +
		"❯ 1. Yes\n" +
		"  2. No\n",
	"my-custom-tool": "Apply these changes?\n" +
		"❯ 1. Apply\n" +
		"  2. Discard\n",
}

// readyFrames draws each family's ready pane with typed in its composer.
var readyFrames = map[string]func(typed string) string{
	"claude": func(in string) string { return claudeComposer(in) },
	"codex": func(in string) string {
		if in == "" {
			in = "Ask Codex to do anything"
		}
		return "• Worked for 1m 2s · done 5:01 PM\n› " + in + "\n  gpt-6-sol · /work/sb · Context 100% left\n"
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
	"shell":          func(in string) string { return "build ok\n$ " + in },
	"my-custom-tool": func(in string) string { return "ready\n> " + in },
}

// gateTarget is a sendRetryTarget whose pane echoes typed text into its
// ready composer, and switches to menu on flip (or when the configured
// event happens).
type gateTarget struct {
	mu          sync.Mutex
	status      string
	frame       func(string) string
	menu        string
	flipped     bool
	flipOnEnter bool
	draft       string

	keys, enters, chunks, ctrlc atomic.Int32
}

func (g *gateTarget) CapturePaneFresh() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.flipped {
		return g.menu, nil
	}
	return g.frame(g.draft), nil
}

func (g *gateTarget) GetStatus() (string, error) { return g.status, nil }

func (g *gateTarget) typeText(s string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.draft += s
}

func (g *gateTarget) SendKeysAndEnter(s string) error {
	return g.SendKeysAndEnterChecked(s, nil, nil)
}

func (g *gateTarget) SendKeysAndEnterChecked(s string, capture func() (string, error), check tmux.PostPasteCheck) error {
	g.keys.Add(1)
	g.typeText(s)
	if check != nil {
		pane, err := capture()
		if ok, err := check(pane, err); !ok {
			return err
		}
	}
	return g.SendEnter()
}

func (g *gateTarget) SendEnter() error {
	g.enters.Add(1)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.flipOnEnter {
		g.flipped = true
	} else {
		g.draft = ""
	}
	return nil
}

func (g *gateTarget) SendCtrlC() error { g.ctrlc.Add(1); return nil }

func (g *gateTarget) SendKeysChunked(s string) error {
	g.chunks.Add(1)
	g.typeText(s)
	return nil
}

func (g *gateTarget) total() int32 {
	return g.keys.Load() + g.enters.Load() + g.chunks.Load() + g.ctrlc.Load()
}

func menuTarget(tool string) *gateTarget {
	return &gateTarget{status: "waiting", frame: readyFrames[tool], menu: boundaryMenus[tool], flipped: true}
}

func TestExecuteSend_MenuOpenedAfterReadyGetsNoKeys(t *testing.T) {
	for tool, menu := range boundaryMenus {
		t.Run(tool, func(t *testing.T) {
			mock := &mockSendRetryTarget{
				statuses: []string{"waiting"},
				panes:    []string{menu},
			}
			res, err := executeSend(mock, tool, "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 3}))
			if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 0 {
				t.Fatalf("%s: typed into an open menu (%d send-keys) and pressed its Enter; delivery=%q err=%v", tool, got, res.delivery, err)
			}
			if got := atomic.LoadInt32(&mock.sendEnterCalls) + atomic.LoadInt32(&mock.sendChunkedCalls) + atomic.LoadInt32(&mock.sendCtrlCCalls); got != 0 {
				t.Fatalf("%s: sent %d other key batches to an open menu", tool, got)
			}
			if err == nil {
				t.Fatalf("%s: a send refused at the input gate must fail", tool)
			}
			if claudeOrCodex(tool) {
				// The composer draft guard (Claude and Codex) refuses this
				// frame before the gate does.
				if res.delivery != deliveryComposerBlocked || !strings.Contains(err.Error(), "nothing was typed") {
					t.Fatalf("%s: delivery=%q err=%v, want %q with nothing typed", tool, res.delivery, err, deliveryComposerBlocked)
				}
				return
			}
			if !errors.Is(err, send.ErrMenuOpen) || !strings.Contains(err.Error(), "no keys typed") {
				t.Fatalf("%s: err=%v, want ErrMenuOpen saying no keys were typed", tool, err)
			}
			if res.delivery != deliveryMenuOpen || !res.untyped {
				t.Fatalf("%s: delivery=%q untyped=%v, want %q untyped", tool, res.delivery, res.untyped, deliveryMenuOpen)
			}
		})
	}
}

// A pane that shows its ready prompt sends exactly as before: one typed
// batch and its Enter, for every family, also with ordinary option-like
// output above the prompt (Codex review finding 4).
func TestExecuteSend_ReadyPaneStillSends(t *testing.T) {
	for tool, frame := range readyFrames {
		for _, above := range []string{"", "Recent report:\n> 1. Compile sources\n  2. Run unit tests\n"} {
			t.Run(tool, func(t *testing.T) {
				frame, above := frame, above
				g := &gateTarget{status: "waiting", frame: func(in string) string { return above + frame(in) }}
				res, err := executeSend(g, tool, "run the tests", false, testGuardTuning(sendRetryOptions{maxRetries: 1}))
				if g.keys.Load() != 1 || g.enters.Load() < 1 {
					t.Fatalf("%s (transcript %q): ready pane got %d typed batch(es) and %d Enter(s); delivery=%q err=%v",
						tool, above, g.keys.Load(), g.enters.Load(), res.delivery, err)
				}
				if res.delivery == deliveryMenuOpen || res.delivery == deliveryComposerBlocked || res.delivery == deliveryTypedNotSubmitted {
					t.Fatalf("%s (transcript %q): ready pane refused: delivery=%q err=%v", tool, above, res.delivery, err)
				}
			})
		}
	}
}

func claudeOrCodex(tool string) bool { return tool == "claude" || tool == "codex" }

// `launch -m --no-wait` types the prompt with no readiness wait. A menu the
// tool drew at startup (folder trust, sign-in) must get neither the prompt
// nor its Enter, for every tool family.
func TestLaunchPromptSend_MenuGetsNoKeys(t *testing.T) {
	for tool := range boundaryMenus {
		t.Run(tool, func(t *testing.T) {
			g := menuTarget(tool)
			_, err := launchNoWaitSend(g, tool, "run the tests")
			if got := g.total(); got != 0 {
				t.Fatalf("%s: launch prompt sent %d key batches into an open menu; err=%v", tool, got, err)
			}
			if err == nil || !errors.Is(err, send.ErrMenuOpen) {
				t.Fatalf("%s: err=%v, want ErrMenuOpen", tool, err)
			}
		})
	}
}

// Claude review finding 3 / Codex review finding 2: a blank or booting pane
// is not a ready composer. `launch -m --no-wait` and `session send
// --no-wait` used to type into it (no gate ran with zero readiness gates).
func TestNoWaitSend_BlankPaneGetsNoKeys(t *testing.T) {
	for tool := range readyFrames {
		t.Run(tool, func(t *testing.T) {
			g := &gateTarget{status: "starting", frame: func(string) string { return "" }}
			_, err := launchNoWaitSend(g, tool, "run the tests")
			if got := g.total(); got != 0 || err == nil {
				t.Fatalf("%s: launch --no-wait typed %d batch(es) into a blank pane; err=%v", tool, got, err)
			}
			g = &gateTarget{status: "starting", frame: func(string) string { return "" }}
			res, err := executeSend(g, tool, "run the tests", true, testGuardTuning(sendRetryOptions{maxRetries: 1}))
			if got := g.total(); got != 0 || err == nil {
				t.Fatalf("%s: session send --no-wait typed %d batch(es) into a blank pane; delivery=%q err=%v", tool, got, res.delivery, err)
			}
		})
	}
}

// Claude review finding 4 / Codex finding 1: the verify loop's Enter nudges
// go through the gate. A Claude pane that turns into a trust dialog after
// the Enter (no composer, so the old attribution saw no foreign draft) must
// get no nudge.
func TestExecuteSend_VerifyNudgeNeverReachesMenu(t *testing.T) {
	dialog := "Do you trust the files in this folder?\n\n  /work/project\n\n > Yes, proceed\n   No, exit\n\n Enter to confirm · Esc to exit\n"
	g := &gateTarget{status: "waiting", frame: readyFrames["claude"], menu: dialog, flipOnEnter: true}
	tun := testGuardTuning(sendRetryOptions{maxRetries: 6, checkDelay: time.Millisecond})
	res, err := executeSend(g, "claude", "run the tests", false, tun)
	if got := g.enters.Load(); got != 1 {
		t.Fatalf("verify loop pressed %d Enter(s), want only the submit; the dialog got %d; delivery=%q err=%v", got, got-1, res.delivery, err)
	}
}

// The stalled-queue flush presses through the gate too: a frame that read
// as a stalled queue, followed by a menu at the moment of the press, gets no
// Enter.
func TestStalledQueueFlush_PressIsGated(t *testing.T) {
	hint := hintPane("", "Press up to edit queued messages")
	g := &gateTarget{status: "waiting", frame: func(string) string { return hint }, menu: boundaryMenus["claude"]}
	opts := sendRetryOptions{tool: "claude", targetBusyByHook: func() (bool, bool) { return false, true }}
	f := &stalledQueueFlush{}
	now := time.Now()
	target := retryTarget(g, "claude")
	f.observe(target, send.Captured(hint), opts, now)
	g.mu.Lock()
	g.flipped = true
	g.mu.Unlock()
	f.observe(target, send.Captured(hint), opts, now.Add(2*stalledQueueGrace))
	if got := g.enters.Load(); got != 0 {
		t.Fatalf("stalled-queue flush pressed %d Enter(s) into a menu", got)
	}
}

// Codex review finding 5: `session send --draft` pastes through the gate.
func TestDraft_MenuGetsNoKeys(t *testing.T) {
	for tool := range boundaryMenus {
		t.Run(tool, func(t *testing.T) {
			g := menuTarget(tool)
			err := draftInto(g, tool, "1")
			if got := g.total(); got != 0 || err == nil {
				t.Fatalf("%s: draft typed %d batch(es) into an open menu; err=%v", tool, got, err)
			}
		})
	}
}

// Claude review finding 4: the skill restart's "continue" goes through the
// gate.
func TestSkillContinue_MenuGetsNoKeys(t *testing.T) {
	defer func(w time.Duration) { mcpContinueWait = w }(mcpContinueWait)
	mcpContinueWait = 300 * time.Millisecond
	g := menuTarget("claude")
	err := skillContinue(g, "claude")
	if got := g.total(); got != 0 || err == nil {
		t.Fatalf("skill restart typed %d batch(es) into an open menu; err=%v", got, err)
	}
}

// Codex review finding 6: an Enter the gate withheld after typing is
// typed_not_submitted even when the follow-up look reads an empty composer.
func TestNotSubmittedOutcome_GateRefusalIsTypedNotSubmitted(t *testing.T) {
	ns := &send.NotSubmittedError{
		Cause:    &send.InputBoundaryError{Typed: true, Menu: true, Reason: "interactive menu open before Enter"},
		Observed: send.ComposerObservation{State: send.ComposerEmpty},
	}
	delivery, err := notSubmittedOutcome(ns)
	if delivery != deliveryTypedNotSubmitted {
		t.Fatalf("delivery=%q err=%v, want %q", delivery, err, deliveryTypedNotSubmitted)
	}
}
