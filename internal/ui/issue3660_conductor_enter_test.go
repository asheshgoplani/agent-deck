package ui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Conductor delivery presses Enter only into a composer it can see holding
// the text it typed, and never while a dialog, picker or permission prompt
// is on screen (#3660). The panes below are what a conductor shows after the
// watcher's message was typed into a valid, empty composer and the agent
// opened a dialog before its status read "active".

func fixtureTail(t *testing.T, path string, n int) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n") + "\n"
}

func conductorGuardOpts() send.ComposerGuardOptions {
	return send.ComposerGuardOptions{HoldWait: 20 * time.Millisecond, PollInterval: 5 * time.Millisecond, ClearWait: 5 * time.Millisecond, Strip: tmux.StripANSI}
}

const conductorEnterMsg = "[agent-deck] watcher event: please check the inbox for new mail"

func idleConductorComposer() string {
	rule := strings.Repeat("─", 62)
	return "❯ run the tests\n\n⏺ Running.\n\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ bypass permissions on\n"
}

func TestConductorDelivery_NoEnterIntoDialogs(t *testing.T) {
	rule := strings.Repeat("─", 62)
	tr := "❯ check the deploy\n\n⏺ Here is the plan:\n\n  " + strings.Repeat("─", 40) + "\n\n  step one\n\n⏺ Bash(rm -rf build)\n"
	trNoHR := "❯ check the deploy\n\n⏺ Here is the plan:\n\n  step one\n\n⏺ Bash(rm -rf build)\n"
	perm := rule + "\n Bash command\n\n   rm -rf build\n   Remove the build directory\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and don't ask again for rm commands in ~/proj\n   3. No, and tell Claude what to do differently (esc)\n"
	askq := rule + "\n ☐ Approach\n\nWhich approach should I take?\n\n❯ 1. Rewrite\n     Replace the module in one go.\n  2. Incremental\n  3. Type something.\n" + rule + "\n  4. Chat about this\n"
	panes := map[string]string{
		"AskUserQuestion fixture fix_3e3ec13e":             fixtureTail(t, "../tmux/testdata/status_corpus/claude-local-fix_3e3ec13e.txt", 40),
		"AskUserQuestion fixture meeting-watcher_33b50278": fixtureTail(t, "../tmux/testdata/status_corpus/claude-local-meeting-watcher_33b50278.txt", 40),
		"permission dialog under a transcript rule":        tr + perm,
		"AskUserQuestion with two rules":                   trNoHR + askq,
		// Main-equivalent states: no frame is rejected here.
		"permission dialog, no other rule": trNoHR + perm,
		"picker with only a hint footer":   trNoHR + " Select model\n\n   Default\n   Opus\n\n Enter to confirm · Esc to cancel\n",
	}
	for name, pane := range panes {
		t.Run(name, func(t *testing.T) {
			p := &fakeConductorPane{captures: []string{idleConductorComposer(), pane}, statuses: []string{"waiting"}}
			err := deliverToConductorPaneGuarded(p, conductorEnterMsg, conductorGuardOpts(), 10, 0)
			if p.sendKeysCalls != 1 {
				t.Fatalf("message typed %d times into the idle composer, want 1", p.sendKeysCalls)
			}
			if p.enterCalls != 0 {
				t.Fatalf("%d Enter press(es) into a dialog", p.enterCalls)
			}
			if err == nil {
				t.Fatal("a dialog on screen confirmed the delivery; want not confirmed")
			}
		})
	}
}

// A pane with no composer it can identify gets no blind Enter either; the
// status signal still confirms the delayed Enter of the send itself.
func TestConductorDelivery_NoBlindEnterWithoutComposer(t *testing.T) {
	p := &fakeConductorPane{captures: []string{nonComposerPane()}}
	if err := deliverToConductorPaneTuned(p, "[slack] u: hi", 10, 0); err == nil {
		t.Fatal("want not confirmed")
	}
	if p.enterCalls != 0 {
		t.Fatalf("%d blind Enter press(es)", p.enterCalls)
	}
	p = &fakeConductorPane{statuses: []string{"idle", "idle", "active"}, captures: []string{nonComposerPane()}}
	if err := deliverToConductorPaneTuned(p, "[slack] u: hi", 10, 0); err != nil {
		t.Fatalf("active status did not confirm: %v", err)
	}
	if p.enterCalls != 0 {
		t.Fatalf("%d blind Enter press(es)", p.enterCalls)
	}
}

// Idle conductors still get their message, and a swallowed Enter is still
// recovered once the composer shows the message unsent.
func TestConductorDelivery_IdleConductorStillDelivered(t *testing.T) {
	p := &fakeConductorPane{captures: []string{idleConductorComposer(), idleConductorComposer()}, statuses: []string{"waiting"}}
	if err := deliverToConductorPaneGuarded(p, conductorEnterMsg, conductorGuardOpts(), 10, 0); err != nil {
		t.Fatalf("idle conductor: %v", err)
	}
	if p.sendKeysCalls != 1 || p.enterCalls != 0 {
		t.Fatalf("typed %d, Enters %d; want 1, 0", p.sendKeysCalls, p.enterCalls)
	}
	stuck := strings.Replace(idleConductorComposer(), "❯ \n", "❯ "+conductorEnterMsg+"\n", 1)
	p = &fakeConductorPane{captures: []string{idleConductorComposer(), stuck, idleConductorComposer()}, statuses: []string{"waiting"}}
	if err := deliverToConductorPaneGuarded(p, conductorEnterMsg, conductorGuardOpts(), 10, 0); err != nil {
		t.Fatalf("message still shown for a while: %v", err)
	}
	if p.enterCalls != 0 {
		t.Fatalf("message still shown for a while: %d further Enters, want none", p.enterCalls)
	}
}

// toolConductorPane is a fake conductor pane that names its agent.
type toolConductorPane struct {
	*fakeConductorPane
	tool string
}

func (p toolConductorPane) DetectTool() string { return p.tool }

func piPane(editor ...string) string {
	r := strings.Repeat("─", 72)
	return " Nothing changed: the tests still pass.\n\n" + r + "\n" + strings.Join(editor, "\n") + "\n" + r + "\n~/work/proj (main)\n0.0%/1.0M (auto)                  (provider) vendor/model-id • max\n"
}

// Pi conductors receive watcher alerts: pi's editor (two plain rules, no
// prompt marker) is read by pi's reader, not refused as a fake Claude frame.
func TestConductorDelivery_PiAlertsDelivered(t *testing.T) {
	fixtures := []string{
		fixtureTail(t, "../tmux/testdata/pane_status/pi-issue2938-restarted-stale-timeout-banner.txt", 40),
		fixtureTail(t, "../tmux/testdata/pane_status/pi-issue2948-stale-working-banner.txt", 40),
		piPane(""),
		" answer\n\n  Model (Provider)  think:med   project   0/1.0M (0.0%)\n " + strings.Repeat("─", 40) + "\n >\n " + strings.Repeat("─", 40) + "\n",
	}
	for i, idle := range fixtures {
		f := &fakeConductorPane{captures: []string{idle, idle}, statuses: []string{"waiting"}}
		err := deliverToConductorPaneGuarded(toolConductorPane{f, "pi"}, conductorEnterMsg, conductorGuardOpts(), 10, 0)
		if err != nil || f.sendKeysCalls != 1 {
			t.Errorf("pi pane %d: err=%v typed=%d, want delivered", i, err, f.sendKeysCalls)
		}
		if f.enterCalls != 0 {
			t.Errorf("pi pane %d: %d Enter press(es) into an empty editor", i, f.enterCalls)
		}
	}

	// The editor still shows our message for a while: no further Enter.
	f := &fakeConductorPane{captures: []string{piPane(""), piPane(conductorEnterMsg), piPane("")}, statuses: []string{"waiting"}}
	if err := deliverToConductorPaneGuarded(toolConductorPane{f, "pi"}, conductorEnterMsg, conductorGuardOpts(), 10, 0); err != nil {
		t.Fatalf("pi, message still shown for a while: %v", err)
	}
	if f.enterCalls != 0 {
		t.Fatalf("pi, message still shown for a while: %d further Enters, want none", f.enterCalls)
	}

	// An operator draft in pi's editor is kept: nothing typed.
	f = &fakeConductorPane{captures: []string{piPane("half typed operator note")}, statuses: []string{"waiting"}}
	if err := deliverToConductorPaneGuarded(toolConductorPane{f, "pi"}, conductorEnterMsg, conductorGuardOpts(), 10, 0); err == nil || f.sendKeysCalls != 0 || f.enterCalls != 0 {
		t.Fatalf("pi operator draft: err=%v typed=%d enters=%d, want refused untouched", err, f.sendKeysCalls, f.enterCalls)
	}
}
