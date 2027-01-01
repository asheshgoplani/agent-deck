package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestCycleRestorePressesReturnsToDefault pins the restore presses in
// stepStateVisibility to the real mode counts. A hard-coded count went stale
// when the time filter gained a fifth mode, leaving "Last 30 days" engaged
// and leaking its legend into every later golden frame.
func TestCycleRestorePressesReturnsToDefault(t *testing.T) {
	for _, c := range []struct {
		key   string
		modes int
	}{
		{"*", session.TimeFilterModeCount},
		{"t", session.GroupViewModeCount},
	} {
		// One press captures the frame; the restore presses must complete
		// exactly one full cycle back to mode 0, the default.
		got := cycleRestorePresses(c.key)
		if mode := (1 + got) % c.modes; mode != 0 || got >= c.modes {
			t.Errorf("key %q: %d restore presses over %d modes ends on mode %d, want %d presses back to the default",
				c.key, got, c.modes, mode, c.modes-1)
		}
	}
}

// TestShellPromptReady accepts the sandbox shell's prompt whether it runs as
// a regular user ($) or as root (#), so the attach step works in a root
// container. Only the last non-empty line counts.
func TestShellPromptReady(t *testing.T) {
	for _, c := range []struct {
		pane string
		want bool
	}{
		{"host:shell-live user$ \n\n", true},
		{"host:shell-live root# \n", true},
		{"$ ", true},
		{"# ", true},
		{"$ clear\n", false},
		{"", false},
		{"\n\n", false},
	} {
		if got := shellPromptReady(c.pane); got != c.want {
			t.Errorf("shellPromptReady(%q) = %v, want %v", c.pane, got, c.want)
		}
	}
}

// TestForkRowWaiting: the fork row must show the waiting glyph before 14-fork
// is captured; a preview that already says waiting is not enough.
func TestForkRowWaiting(t *testing.T) {
	waiting := "   \u251c\u2500 \u25a0 claude-stopped       \u2502 x\n  \u25b6\u2514\u2500 \u25d0 claude-wait\u2026 [for\u2026]  \u2502 claude-waiting (fork)  \u25d0 waiting"
	idle := "   \u251c\u2500 \u25a0 claude-stopped       \u2502 x\n  \u25b6\u2514\u2500 \u25cb claude-wait\u2026 [for\u2026]  \u2502 claude-waiting (fork)  \u25d0 waiting"
	if !forkRowWaiting(waiting) {
		t.Error("a fork row with the waiting glyph was not accepted")
	}
	if forkRowWaiting(idle) {
		t.Error("a fork row still showing idle was accepted while the preview says waiting")
	}
	// #3639: at 80 columns the ⑂ fork cue squeezes the worktree badge to "[f…]".
	cued := "  \u25b6\u2514\u2500 \u25d0 claude-wait\u2026 [f\u2026] \u2442  \u2502 claude-waiting (fork)  \u25d0 waiting"
	if !forkRowWaiting(cued) {
		t.Error("a fork row with the fork cue was not accepted")
	}
	if forkRowWaiting("SESSIONS\n   \u251c\u2500 \u25d0 claude-waiting") {
		t.Error("a frame without the fork row was accepted")
	}
}

func TestOuterShellReady(t *testing.T) {
	const status = "[agentdeck_shell-live_abcd] ch · ctrl+s switch │ 📁 shell-live | shell-live"
	const notice = "agent-deck: new installs now start with safer defaults. This install already"
	for _, width := range []int{120, 200} {
		for _, name := range []string{"0:clear*", "0:other*", "0:sh*"} {
			pane := "$\n[agentdeck_shell-live_abcd] " + name + " ctrl+q detach"
			if outerShellReady(pane, "agentdeck_shell-live_abcd", width) != (name == "0:sh*") {
				t.Errorf("unexpected readiness at width %d for %q", width, name)
			}
			if outerShellReady(pane, "agentdeck_shell-live_other", width) {
				t.Error("accepted a different session with the same title")
			}
		}
		if outerShellReady("$\n"+status, "agentdeck_shell-live_abcd", width) {
			t.Errorf("missing window name accepted at width %d", width)
		}
	}
	for _, tc := range []struct {
		pane  string
		ready bool
	}{
		{"", false}, {notice, false}, {"$\n", false}, {notice + "\n$\n" + status, false}, {"export AGENTDECK_INSTANCE_ID=example\n$\n" + status, false},
		{"$\n[agentdeck_other_abcd] 0:sh* ctrl+q detach", false},
		{"$\n[agentdeck_shell-live_abcd] 0:clear* ctrl+q detach", false},
		{"$\n[agentdeck_shell-live_abcd] 0:other* ctrl+q detach", false},
		{"$\n\n" + status + "\n", true}, {"host:shell-live root# \n\n[agentdeck_shell-live_abcd] 0:sh* ctrl+q detach · ctrl+s switch │ 📁 shell-live | shell-live", true},
	} {
		if outerShellReady(tc.pane, "agentdeck_shell-live_abcd", 80) != tc.ready {
			t.Errorf("outer pane %q, want ready=%v", tc.pane, tc.ready)
		}
	}
}
