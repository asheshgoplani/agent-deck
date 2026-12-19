package send

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Issue #3625: `agent-deck launch <dir> -c antigravity -m "<task>"` into a
// folder agy has not trusted. agy 1.5.30 shows its workspace-trust menu; the
// launch kickoff waited the whole DefaultAgentReadyTimeout (10m) for a
// composer that only a human could bring up, then dropped the message. A pane
// whose process exited ("No, exit") was waited out the same way.

// issue3625TrustMenu is agy 1.5.30's first screen in an untrusted folder.
const issue3625TrustMenu = "  Antigravity CLI v1.5.30\n" +
	"\n" +
	"  Do you trust the contents of this project?\n" +
	"  /home/user/projects/new-repo\n" +
	"\n" +
	"  Antigravity may read, edit and run files in this folder.\n" +
	"\n" +
	"  > 1. Yes, trust this folder\n" +
	"    2. No, exit\n" +
	"\n" +
	"  Enter to confirm · Esc to cancel\n"

// issue3625LoginMenu is agy's sign-in screen.
const issue3625LoginMenu = "Select login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n"

// issue3625Composer is agy's idle composer.
const issue3625Composer = "────────────────\n>\n────────────────\n? for shortcuts\n"

// issue3625TranscriptQuotesMenu is a live composer under a transcript that
// quotes the trust question (pane text is untrusted: it must not read as a
// menu while the composer is the live frame).
const issue3625TranscriptQuotesMenu = "user: what does agy print in a new folder?\n" +
	"agy: It asks:\n" +
	"Do you trust the contents of this project?\n" +
	"\n" + issue3625Composer

// issue3625LivenessChecker is a fake pane that also answers the liveness
// probes *tmux.Session offers (Exists, IsPaneDead).
type issue3625LivenessChecker struct {
	mockReadyChecker
	dead   atomic.Bool
	probes atomic.Int64
}

func (c *issue3625LivenessChecker) Exists() bool { return true }
func (c *issue3625LivenessChecker) IsPaneDead() bool {
	c.probes.Add(1)
	return c.dead.Load()
}

// The launch kickoff (Antigravity composer gate + RefuseOpenMenu) must hand
// off at once when agy sits at a setup menu, with an ErrMenuOpen that says
// nothing was typed and names which menu — not wait out the timeout.
func TestIssue3625_AntigravityMenuEndsKickoffWaitAtOnce(t *testing.T) {
	for _, tt := range []struct {
		name, pane, menu string
		statuses         []string
	}{
		{"trust menu waiting", issue3625TrustMenu, AntigravityMenuWorkspaceTrust, []string{"waiting"}},
		{"trust menu starting", issue3625TrustMenu, AntigravityMenuWorkspaceTrust, []string{"starting"}},
		{"trust menu after active", issue3625TrustMenu, AntigravityMenuWorkspaceTrust, []string{"active", "waiting"}},
		{"login menu", issue3625LoginMenu, AntigravityMenuSignIn, []string{"waiting"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mock := &mockReadyChecker{statuses: tt.statuses, pane: tt.pane}
			start := time.Now()
			err := WaitForAgentReady(mock, "antigravity", 8*time.Second, PromptGates{AntigravityComposer: true, RefuseOpenMenu: true})
			elapsed := time.Since(start)
			if !errors.Is(err, ErrMenuOpen) {
				t.Fatalf("err=%v after %s, want ErrMenuOpen at once (the kickoff waited for a menu only a human can answer)", err, elapsed.Round(time.Millisecond))
			}
			if !strings.Contains(err.Error(), "no keys typed") {
				t.Fatalf("err=%q does not say nothing was typed", err)
			}
			var menuErr *AntigravityMenuError
			if !errors.As(err, &menuErr) || menuErr.Menu != tt.menu {
				t.Fatalf("err=%v, want AntigravityMenuError{Menu:%q}", err, tt.menu)
			}
			if elapsed > 4*time.Second {
				t.Fatalf("handed off after %s; want within a few polls", elapsed)
			}
		})
	}
}

// Without RefuseOpenMenu (a plain `session send`), the wait is unchanged: it
// keeps waiting at the menu and ends with the readiness timeout.
func TestIssue3625_UnguardedAntigravityWaitUnchanged(t *testing.T) {
	mock := &mockReadyChecker{statuses: []string{"waiting"}, pane: issue3625TrustMenu}
	err := WaitForAgentReady(mock, "antigravity", 800*time.Millisecond, PromptGates{AntigravityComposer: true})
	if err == nil || errors.Is(err, ErrMenuOpen) || !strings.Contains(err.Error(), "Antigravity composer not ready") {
		t.Fatalf("err=%v, want the unchanged readiness timeout", err)
	}
}

// A live composer is ready under the guarded gates, even when the transcript
// above it quotes the trust question.
func TestIssue3625_GuardedAntigravityComposerIsReady(t *testing.T) {
	for name, pane := range map[string]string{"composer": issue3625Composer, "transcript quotes menu": issue3625TranscriptQuotesMenu} {
		t.Run(name, func(t *testing.T) {
			mock := &mockReadyChecker{statuses: []string{"active", "waiting"}, pane: pane}
			if err := WaitForAgentReady(mock, "antigravity", 5*time.Second, PromptGates{AntigravityComposer: true, RefuseOpenMenu: true}); err != nil {
				t.Fatalf("live composer refused: %v", err)
			}
		})
	}
}

// The menu clears into the composer within the handoff confirmations: ready.
func TestIssue3625_TrustMenuAnsweredBeforeHandoffIsReady(t *testing.T) {
	mock := &seqReadyChecker{statuses: []string{"waiting"}, panes: []string{issue3625TrustMenu, issue3625Composer}}
	if err := WaitForAgentReady(mock, "antigravity", 5*time.Second, PromptGates{AntigravityComposer: true, RefuseOpenMenu: true}); err != nil {
		t.Fatalf("composer after one menu frame refused: %v", err)
	}
}

// "No, exit" at the trust menu: the pane's process is gone. The wait must end
// early with ErrPaneExited instead of waiting out the timeout.
func TestIssue3625_DeadAntigravityPaneEndsWaitEarly(t *testing.T) {
	for _, gates := range []PromptGates{
		{AntigravityComposer: true, RefuseOpenMenu: true}, // launch kickoff
		{AntigravityComposer: true},                       // plain session send
	} {
		mock := &issue3625LivenessChecker{mockReadyChecker: mockReadyChecker{statuses: []string{"waiting"}, pane: "[exited]\n"}}
		mock.dead.Store(true)
		start := time.Now()
		err := WaitForAgentReady(mock, "antigravity", 8*time.Second, gates)
		elapsed := time.Since(start)
		if !errors.Is(err, ErrPaneExited) {
			t.Fatalf("gates=%+v: err=%v after %s, want ErrPaneExited early", gates, err, elapsed.Round(time.Millisecond))
		}
		if elapsed > 3*time.Second {
			t.Fatalf("gates=%+v: dead pane reported after %s", gates, elapsed)
		}
	}
}

// Liveness is Antigravity-only here: a Claude/Codex/shell wait never probes
// it, so those paths are unchanged.
func TestIssue3625_LivenessNotProbedForOtherTools(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		gates PromptGates
	}{
		{"claude", PromptGates{ClaudeComposer: true}},
		{"codex", PromptGates{CodexPrompt: true}},
		{"bash", PromptGates{}},
	} {
		mock := &issue3625LivenessChecker{mockReadyChecker: mockReadyChecker{statuses: []string{"starting"}, pane: ""}}
		mock.dead.Store(true)
		_ = WaitForAgentReady(mock, tc.tool, 600*time.Millisecond, tc.gates)
		if n := mock.probes.Load(); n != 0 {
			t.Fatalf("%s: liveness probed %d times; non-Antigravity waits must be unchanged", tc.tool, n)
		}
	}
}
