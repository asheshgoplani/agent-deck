package session

import (
	"slices"
	"strings"
	"testing"
)

// Issue #3165, second ask: a Codex parent waiting on its workers is woken
// like a Claude one. Codex has no prompt-time inbox drain, so the wake line
// names the drain command; the records are delivered only by that drain.
// Every typed wake into a Codex pane runs the input-prompt guard, so an open
// Codex approval is never answered by this path.

// [inbox] wake_parents covers an idle Codex parent; the gate is otherwise
// unchanged: off by default, never a busy pane, never a shell, and neither the
// info digest nor a reply (both are Claude-only) wakes a non-conductor Codex.
func TestIssue3165_CodexParentWakeGate(t *testing.T) {
	withNoopStatusProbe(t)
	t.Cleanup(func() { inboxConfigOverride = nil })
	codex := &Instance{ID: "x", Title: "coordinator", Tool: "codex", Status: StatusIdle}
	waiting := &Instance{ID: "xw", Title: "coordinator", Tool: "codex", Status: StatusWaiting}
	busy := &Instance{ID: "xb", Title: "coordinator", Tool: "codex", Status: StatusRunning}
	shell := &Instance{ID: "s", Title: "coordinator", Tool: "shell", Status: StatusIdle}

	inboxConfigOverride = &InboxConfig{}
	if parentIsNudgeableIdle(codex, "parent") {
		t.Fatal("default: a Codex parent is not woken")
	}

	inboxConfigOverride = &InboxConfig{WakeParents: boolPtr(true)}
	if !parentIsNudgeableIdle(codex, "parent") {
		t.Fatal("wake_parents = true: an idle Codex parent is woken")
	}
	if !parentIsNudgeableIdle(waiting, "parent") {
		t.Fatal("wake_parents = true: a waiting Codex parent is woken (the send guard refuses a menu)")
	}
	if parentIsNudgeableIdle(busy, "parent") {
		t.Fatal("a busy Codex pane is never typed into")
	}
	if parentIsNudgeableIdle(shell, "parent") {
		t.Fatal("a shell pane is never woken")
	}
	if parentIsNudgeableIdle(codex, inboxWakeKindDigest) {
		t.Fatal("the info digest still wakes only a conductor")
	}
	if parentIsNudgeableIdle(codex, InboxTargetKindReply) {
		t.Fatal("a reply wake stays Claude-only")
	}
}

// Every typed wake into a Codex pane, a conductor's included, carries
// --require-input-prompt (an open approval refuses the send before any key)
// and names the drain. A Claude wake line is unchanged.
func TestIssue3165_CodexWakeIsGuardedAndNamesTheDrain(t *testing.T) {
	for _, tc := range []struct {
		name string
		inst *Instance
	}{
		{"codex coordinator", &Instance{ID: "codex-coord-1", Title: "coordinator", Tool: "codex"}},
		{"codex conductor", &Instance{ID: "codex-cond-1", Title: "conductor-ops", Tool: "codex"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execs := wakeExecSpy(t)
			headline := NudgeHeadline(TransitionNotificationEvent{ChildSessionID: "w-1", ChildTitle: "w", ToStatus: "waiting", Tier: TurnTierUrgent})
			if err := sendWakeNudgeTyped(tc.inst, "work", headline); err != nil {
				t.Fatalf("send: %v", err)
			}
			args := <-execs
			if !slices.Contains(args, "--require-input-prompt") {
				t.Fatalf("a Codex wake must refuse an open approval: %q", args)
			}
			i := slices.Index(args, "send")
			if i < 0 || i+2 >= len(args) {
				t.Fatalf("wake args = %q", args)
			}
			line := args[i+2]
			if !strings.HasPrefix(line, "[INBOX] urgent") {
				t.Fatalf("the headline is kept: %q", line)
			}
			want := "agent-deck inbox drain --json " + tc.inst.ID
			if !strings.Contains(line, want) {
				t.Fatalf("a Codex wake line names %q: %q", want, line)
			}
			if strings.Contains(line, "this turn's context") {
				t.Fatalf("a Codex turn gets no injected records, so the line must not say so: %q", line)
			}
			if strings.Contains(line, "\n") {
				t.Fatalf("the wake line is one line: %q", line)
			}
		})
	}

	execs := wakeExecSpy(t)
	claude := &Instance{ID: "claude-coord-1", Title: "coordinator", Tool: "claude"}
	if err := sendWakeNudgeTyped(claude, "work", "[INBOX] urgent · w (w-1): done (ok)"); err != nil {
		t.Fatalf("send: %v", err)
	}
	args := <-execs
	if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "inbox drain") }) {
		t.Fatalf("a Claude wake line is unchanged (its prompt-time drain injects the records): %q", args)
	}
}

// End to end: a Codex parent with wake_parents is woken once for its child's
// urgent record, the record waits in its inbox until the drain, and a second
// drain returns nothing (exactly once).
func TestIssue3165_CodexParentWokenOnceAndDrainsExactlyOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cfg       *InboxConfig
		wantWoken int
	}{
		{"default", &InboxConfig{}, 0},
		{"wake_parents", &InboxConfig{WakeParents: boolPtr(true)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPR5Fixture(t)
			f.parent.Title = "coordinator"
			f.parent.Tool = "codex"
			f.saveRegistry(t)
			inboxConfigOverride = tc.cfg
			f.appendTurn(t, fxHuman("u0", "continue with step 3"), fxAssistantText("a0", issue3131Done))
			f.pollTurns(t)
			if f.woken[f.parent.ID] != tc.wantWoken {
				t.Fatalf("woken=%v, want %d", f.woken, tc.wantWoken)
			}
			got, err := DrainInboxForParent(f.parent.ID)
			if err != nil || len(got) != 1 || got[0].Tier != TurnTierUrgent {
				t.Fatalf("first drain: one urgent record, got %+v err=%v", got, err)
			}
			again, err := DrainInboxForParent(f.parent.ID)
			if err != nil || len(again) != 0 {
				t.Fatalf("second drain is empty: %+v err=%v", again, err)
			}
		})
	}
}

// A Codex launcher is a report target only when something wakes it: a
// conductor, or wake_parents on. Without that its workers keep the old
// routing (issue #3165 left non-Claude launchers out for that reason).
func TestIssue3165_CodexLauncherReportedToOnlyWhenWakeable(t *testing.T) {
	t.Cleanup(func() { inboxConfigOverride = nil })
	codex := &Instance{ID: "x", Title: "coordinator", Tool: "codex"}
	codexConductor := &Instance{ID: "xc", Title: "conductor-ops", Tool: "codex"}
	claude := &Instance{ID: "c", Title: "coordinator", Tool: "claude"}
	shell := &Instance{ID: "s", Title: "coordinator", Tool: "shell"}

	inboxConfigOverride = &InboxConfig{}
	if !IsReportTargetCapable(claude) {
		t.Fatal("a Claude launcher is always a report target")
	}
	if IsReportTargetCapable(codex) {
		t.Fatal("default: a Codex launcher keeps the old routing")
	}
	if !IsReportTargetCapable(codexConductor) {
		t.Fatal("a Codex conductor is woken, so it is a report target")
	}
	inboxConfigOverride = &InboxConfig{WakeParents: boolPtr(true)}
	if !IsReportTargetCapable(codex) {
		t.Fatal("wake_parents: a Codex launcher is a report target")
	}
	if IsReportTargetCapable(shell) || IsReportTargetCapable(nil) {
		t.Fatal("a shell or no launcher is never a report target")
	}
}

// Review round 3: the composer-draft guard reads only the exact "codex" tool
// (composerDraftReaderFor), and a Codex prompt line with text in it still
// reads as a prompt, so a wake into a custom compatible_with = "codex" tool
// could be submitted over a half-written message. Such a tool is therefore
// not woken by wake_parents, not given the drain line, and not recorded as a
// report target; only the exact "codex" tool is.
func TestIssue3165_CustomCodexCompatibleToolIsNotWoken(t *testing.T) {
	withNoopStatusProbe(t)
	restoreCfg := resetUserConfigCache(t, &UserConfig{
		Tools: map[string]ToolDef{"my-codex": {Command: "codex-wrapper", CompatibleWith: "codex"}},
	})
	t.Cleanup(restoreCfg)
	t.Cleanup(func() { inboxConfigOverride = nil })
	if !IsCodexCompatible("my-codex") {
		t.Fatal("fixture: my-codex must be Codex-compatible")
	}
	custom := &Instance{ID: "mc", Title: "coordinator", Tool: "my-codex", Status: StatusIdle}
	codex := &Instance{ID: "x", Title: "coordinator", Tool: "codex", Status: StatusIdle}

	inboxConfigOverride = &InboxConfig{WakeParents: boolPtr(true)}
	if parentIsNudgeableIdle(custom, "parent") {
		t.Fatal("a custom Codex-compatible tool has no draft guard, so wake_parents must not wake it")
	}
	if !parentIsNudgeableIdle(codex, "parent") {
		t.Fatal("the exact codex tool is still woken")
	}
	if IsReportTargetCapable(custom) {
		t.Fatal("a custom Codex-compatible launcher is not a report target")
	}
	if got := wakeLineFor(custom, "[INBOX] x"); got != "[INBOX] x" {
		t.Fatalf("no drain line for a tool this path does not wake: %q", got)
	}
}
