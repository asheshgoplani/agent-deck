package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3483: a Codex session that finished its turn reads
// idle-at-empty-prompt when, and only when, the last turn event in its own
// rollout is task_complete and the pane shows the bare composer. A pending
// approval never reads idle; no rollout, a stale rollout or another session's
// rollout changes nothing.

const (
	issue3483Thread = "019b0c3e-3483-7000-8000-00000000c0de"
	issue3483Other  = "019b0c3e-3483-7000-8000-0000000000ff"

	issue3483IdlePane = "• Worked for 1m 2s · done 5:01 PM\n" +
		"› Ask Codex to do anything\n" +
		"  gpt-6-sol · /work/sb · Context 100% left · Context 0% used · weekly 87% left"
	issue3483ApprovalPane = "  Would you like to run the following command?\n\n  $ touch /etc/probe\n\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for commands that start with `touch /etc/probe` (p)\n" +
		"  3. No, and tell Codex what to do differently (esc)\n\n" +
		"  Press enter to confirm or esc to cancel\n"
	// The approval rows without a footer this binary knows: the rows alone
	// still read as not at the composer.
	issue3483ApprovalNoFooterPane = "  Would you like to run the following command?\n\n  $ touch /etc/probe\n\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. No, and tell Codex what to do differently (esc)\n"
)

func issue3483Event(at time.Time, typ, turn string) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`,
		at.UTC().Format("2006-01-02T15:04:05.000Z"), typ, turn)
}

// issue3483Setup gives a Codex instance started at start, with its own Codex
// home, and returns it with the rollout writer.
func issue3483Setup(t *testing.T, start time.Time) (*Instance, func(id, parent string, lines ...string) string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	cwd := t.TempDir()
	inst := &Instance{ID: "c3483", Tool: "codex", ProjectPath: cwd, CodexSessionID: issue3483Thread,
		CreatedAt: start.Add(-time.Hour), LastStartedAt: start}
	write := func(id, parent string, lines ...string) string {
		return writeRollout(t, home, id, cwd, parent, strings.Join(lines, "\n"), time.Now())
	}
	return inst, write
}

// issue3483Verdict runs the pane through the real codex classifiers, as
// Instance.Substate does with one capture, then the rollout refinement.
func issue3483Verdict(inst *Instance, pane string) Substate {
	sub := tmux.NewPromptDetector("codex").ClassifySubstate(pane)
	return inst.codexIdleSubstate(sub, sub == SubstateNone && tmux.CodexPaneAtComposer(pane))
}

func TestIssue3483CodexIdleSubstate(t *testing.T) {
	start := time.Now().Add(-10 * time.Minute)
	turnStart := issue3483Event(start.Add(time.Minute), "task_started", "t1")
	turnDone := issue3483Event(start.Add(2*time.Minute), "task_complete", "t1")
	approval := `{"timestamp":"2026-12-10T02:00:00.000Z","type":"event_msg","payload":{"type":"exec_approval_request","call_id":"c1","turn_id":"t2"}}`

	t.Run("task_complete and clean pane reads idle-at-empty-prompt", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "", turnStart, turnDone)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateIdleAtEmptyPrompt {
			t.Fatalf("substate = %q, want %q", got, SubstateIdleAtEmptyPrompt)
		}
	})

	t.Run("task_complete with an approval menu on the pane never reads idle", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "", turnStart, turnDone)
		if got := issue3483Verdict(inst, issue3483ApprovalPane); got != SubstateInteractiveMenu {
			t.Fatalf("substate = %q, want %q", got, SubstateInteractiveMenu)
		}
		if got := issue3483Verdict(inst, issue3483ApprovalNoFooterPane); got == SubstateIdleAtEmptyPrompt {
			t.Fatal("approval rows without a known footer read idle-at-empty-prompt")
		}
	})

	t.Run("task_started still open changes nothing", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "", turnStart, turnDone,
			issue3483Event(start.Add(3*time.Minute), "task_started", "t2"),
			`{"timestamp":"2026-12-10T02:00:00.000Z","type":"response_item","payload":{"type":"message","role":"assistant"}}`)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate = %q, want none", got)
		}
	})

	t.Run("no rollout changes nothing", func(t *testing.T) {
		inst, _ := issue3483Setup(t, start)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate = %q, want none", got)
		}
	})

	t.Run("a pending approval never reads idle", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "", turnStart, turnDone,
			issue3483Event(start.Add(3*time.Minute), "task_started", "t2"), approval)
		for name, pane := range map[string]string{
			"approval pane":           issue3483ApprovalPane,
			"approval rows no footer": issue3483ApprovalNoFooterPane,
			"composer-looking pane":   issue3483IdlePane, // pane redrawn mid-approval: the rollout still says open
		} {
			if got := issue3483Verdict(inst, pane); got == SubstateIdleAtEmptyPrompt {
				t.Fatalf("%s: pending approval read idle-at-empty-prompt", name)
			}
		}
	})

	t.Run("task_complete from before the last start is stale", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "",
			issue3483Event(start.Add(-5*time.Minute), "task_started", "t0"),
			issue3483Event(start.Add(-4*time.Minute), "task_complete", "t0"))
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate = %q, want none", got)
		}
	})

	t.Run("a rollout of another thread changes nothing", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		// Another session's thread in the same directory, and a sub-agent of
		// this one: neither is this session's rollout.
		write(issue3483Other, "", turnStart, turnDone)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("other thread: substate = %q, want none", got)
		}
		inst2, write2 := issue3483Setup(t, start)
		write2(issue3483Thread, issue3483Other, turnStart, turnDone)
		if got := issue3483Verdict(inst2, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("sub-agent thread: substate = %q, want none", got)
		}
	})

	t.Run("turn_aborted changes nothing", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "", turnStart, turnDone,
			issue3483Event(start.Add(3*time.Minute), "task_started", "t2"),
			issue3483Event(start.Add(4*time.Minute), "turn_aborted", "t2"))
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate = %q, want none", got)
		}
	})

	t.Run("a new turn after a memoised verdict is seen", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		path := write(issue3483Thread, "", turnStart, turnDone)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateIdleAtEmptyPrompt {
			t.Fatalf("substate = %q, want idle first", got)
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(issue3483Event(start.Add(3*time.Minute), "task_started", "t2") + "\n")
		_ = f.Close()
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate after a new turn started = %q, want none", got)
		}
	})

	t.Run("a rollout removed after a memoised verdict changes nothing", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		path := write(issue3483Thread, "", turnStart, turnDone)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateIdleAtEmptyPrompt {
			t.Fatalf("substate = %q, want idle first", got)
		}
		if err := os.Rename(path, path+".moved"); err != nil {
			t.Fatal(err)
		}
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate after the rollout went away = %q, want none", got)
		}
	})

	t.Run("a UUIDv7 thread is found under its own day", func(t *testing.T) {
		inst, _ := issue3483Setup(t, start)
		v7, err := uuid.NewV7()
		if err != nil {
			t.Fatal(err)
		}
		inst.CodexSessionID = v7.String()
		dirs := codexThreadDayDirs(ExpandPath(inst.getCodexHomeDir()), inst.CodexSessionID)
		if len(dirs) != 3 || !strings.HasSuffix(dirs[1], filepath.Join("sessions", time.Now().Format("2006"), time.Now().Format("01"), time.Now().Format("02"))) {
			t.Fatalf("day dirs = %v", dirs)
		}
		writeRollout(t, ExpandPath(inst.getCodexHomeDir()), inst.CodexSessionID, inst.ProjectPath, "", turnStart+"\n"+turnDone, time.Now())
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateIdleAtEmptyPrompt {
			t.Fatalf("substate = %q, want idle", got)
		}
		if codexThreadDayDirs("h", issue3483Other) == nil {
			t.Fatal("a v7 id dated 2025 has no day dirs")
		}
		// The 25-hour autumn DST day: 23:30 plus 24 hours is still the same
		// date, so 24-hour steps repeated a directory (Fable review F8).
		berlin, err := time.LoadLocation("Europe/Berlin")
		if err != nil {
			t.Skip("no tzdata:", err)
		}
		dst := time.Date(2026, 10, 25, 23, 30, 0, 0, berlin)
		var dstID uuid.UUID
		ms := dst.UnixMilli()
		for b := 0; b < 6; b++ {
			dstID[b] = byte(ms >> (40 - 8*b))
		}
		dstID[6], dstID[8] = 0x70, 0x80
		got := codexThreadDayDirsIn("h", dstID.String(), berlin)
		want := []string{filepath.Join("h", "sessions", "2026", "10", "24"), filepath.Join("h", "sessions", "2026", "10", "25"), filepath.Join("h", "sessions", "2026", "10", "26")}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("DST day dirs = %v, want %v", got, want)
		}
		if codexThreadDayDirs("h", "not-a-uuid") != nil {
			t.Fatal("a non-UUID id must fall back to the full search")
		}
	})

	t.Run("a miss is held for the retry window, then looked up again", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("no rollout yet: substate = %q, want none", got)
		}
		if inst.codexTurnEnd.missAt.IsZero() {
			t.Fatal("the miss was not memoised")
		}
		write(issue3483Thread, "", turnStart, turnDone)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("inside the retry window: substate = %q, want none (no new lookup)", got)
		}
		inst.codexTurnEnd.missAt = time.Now().Add(-codexRolloutMissRetry - time.Second)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateIdleAtEmptyPrompt {
			t.Fatalf("after the retry window: substate = %q, want idle", got)
		}
	})

	t.Run("the read is bounded to the tail", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		filler := `{"timestamp":"2026-12-10T02:00:00.000Z","type":"response_item","payload":{"type":"message","text":"` +
			strings.Repeat("x", 4096) + `"}}`
		lines := []string{turnStart, turnDone}
		for n := int64(0); n < codexTurnEndMaxScanBytes/4096+8; n++ {
			lines = append(lines, filler)
		}
		write(issue3483Thread, "", lines...)
		if got := issue3483Verdict(inst, issue3483IdlePane); got != SubstateNone {
			t.Fatalf("substate = %q, want none: the final turn event is beyond the bounded tail", got)
		}
	})

	t.Run("non-codex tools are untouched", func(t *testing.T) {
		inst, write := issue3483Setup(t, start)
		write(issue3483Thread, "", turnStart, turnDone)
		inst.Tool = "gemini"
		if got := inst.codexIdleSubstate(SubstateNone, true); got != SubstateNone {
			t.Fatalf("substate = %q, want none", got)
		}
	})
}

// The idle build refresh treated any Codex substate as "not plainly idle".
// idle-at-empty-prompt from the rollout is plainly idle; a menu is not.
func TestIssue3483IdleRefreshAcceptsCodexIdle(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "tmux", "testdata", "pane_status", "codex-idle.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := idleRefreshPaneBlocker("codex", idleRefreshPaneView{Substate: SubstateIdleAtEmptyPrompt, Raw: string(raw)}); strings.HasPrefix(got, "substate") {
		t.Fatalf("codex idle-at-empty-prompt blocked the refresh: %q", got)
	}
	if got := idleRefreshPaneBlocker("codex", idleRefreshPaneView{Substate: SubstateInteractiveMenu, Raw: string(raw)}); got != "substate interactive-menu" {
		t.Fatalf("codex menu: blocker = %q", got)
	}
}

// The status sweep calls Substate for every session on every pass. With the
// rollout unchanged, a call reuses the memoised path and verdict: an Lstat
// and a Stat, no glob of the day directories and no read.
func BenchmarkIssue3483CodexIdleSubstate(b *testing.B) {
	home := b.TempDir()
	b.Setenv("CODEX_HOME", home)
	cwd := b.TempDir()
	start := time.Now().Add(-10 * time.Minute)
	// A year of day directories with other rollouts, as on a long-used host.
	for d := 0; d < 365; d++ {
		day := filepath.Join(home, "sessions", "2025", fmt.Sprintf("%02d", d/31+1), fmt.Sprintf("%02d", d%31+1))
		if err := os.MkdirAll(day, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(day, fmt.Sprintf("rollout-2025-01-01T00-00-00-019b0c3e-0000-7000-8000-%012d.jsonl", d)), []byte("{}\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	// A real UUIDv7 thread, filed under its own day as Codex does.
	v7, err := uuid.NewV7()
	if err != nil {
		b.Fatal(err)
	}
	thread := v7.String()
	now := time.Now()
	day := filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(day, 0o755); err != nil {
		b.Fatal(err)
	}
	body := fmt.Sprintf(`{"timestamp":"2026-12-10T00:00:00.000Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"cli","thread_source":"user"}}`+"\n", thread, cwd) +
		strings.Repeat(`{"timestamp":"2026-12-10T00:00:00.000Z","type":"response_item","payload":{"type":"message"}}`+"\n", 2000) +
		issue3483Event(start.Add(time.Minute), "task_started", "t1") + "\n" +
		issue3483Event(start.Add(2*time.Minute), "task_complete", "t1") + "\n"
	if err := os.WriteFile(filepath.Join(day, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl"), []byte(body), 0o644); err != nil {
		b.Fatal(err)
	}
	inst := &Instance{ID: "c3483", Tool: "codex", ProjectPath: cwd, CodexSessionID: thread,
		CreatedAt: start.Add(-time.Hour), LastStartedAt: start}
	b.Run("cold", func(b *testing.B) {
		for n := 0; n < b.N; n++ {
			inst.codexTurnEnd = codexTurnEndMemo{}
			if inst.codexIdleSubstate(SubstateNone, true) != SubstateIdleAtEmptyPrompt {
				b.Fatal("not idle")
			}
		}
	})
	b.Run("memoised", func(b *testing.B) {
		for n := 0; n < b.N; n++ {
			if inst.codexIdleSubstate(SubstateNone, true) != SubstateIdleAtEmptyPrompt {
				b.Fatal("not idle")
			}
		}
	})
	b.Run("cold, no rollout (full search)", func(b *testing.B) {
		missing := &Instance{ID: "c3483m", Tool: "codex", ProjectPath: cwd, CodexSessionID: issue3483Other,
			CreatedAt: start.Add(-time.Hour), LastStartedAt: start}
		for n := 0; n < b.N; n++ {
			missing.codexTurnEnd = codexTurnEndMemo{}
			_ = missing.codexIdleSubstate(SubstateNone, true)
		}
	})
	b.Run("pane not at composer", func(b *testing.B) {
		for n := 0; n < b.N; n++ {
			_ = inst.codexIdleSubstate(SubstateNone, false)
		}
	})
}

// issue3483FakeTmux puts a tmux on PATH whose capture-pane prints the file
// named by $ISSUE3483_PANE, so Instance.Substate runs its real capture and
// wiring with no tmux server.
func issue3483FakeTmux(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
for arg in "$@"; do
 case "$arg" in
 has-session) exit 0 ;;
 list-panes|display-message) printf '0\n'; exit 0 ;;
 capture-pane) cat "$ISSUE3483_PANE"; exit 0 ;;
 esac
done
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	pane := filepath.Join(dir, "pane.txt")
	t.Setenv("ISSUE3483_PANE", pane)
	return pane
}

// Through the real wiring: tmux capture -> GetSubstateEvidence ->
// Instance.Substate -> reconcile, for a waiting Codex session whose rollout
// ends in task_complete.
func TestIssue3483CodexIdleSubstateThroughInstanceSubstate(t *testing.T) {
	start := time.Now().Add(-10 * time.Minute)
	const dim, reset = "\x1b[2m", "\x1b[0m"
	idleRaw := "• Worked for 1m 2s · done 5:01 PM\n" +
		"› " + dim + "Ask Codex to do anything" + reset + "\n" +
		"  gpt-6-sol · /work/sb · Context 100% left\n"
	cases := []struct {
		name string
		pane string
		want Substate
	}{
		{"finished turn at the empty composer", idleRaw, SubstateIdleAtEmptyPrompt},
		{"approval picker", issue3483ApprovalPane, SubstateInteractiveMenu},
		{"typed draft in the composer", "• Worked for 1m 2s · done 5:01 PM\n› fix the flaky test next\n  gpt-6-sol · /work/sb · Context 100% left\n", SubstateNone},
		{"background terminal still running", "• Worked for 1m 2s · done 5:01 PM\n  1 background terminal running · /ps to view\n› " + dim + "Ask Codex to do anything" + reset + "\n  gpt-6-sol · /work/sb · Context 100% left\n", SubstateNone},
	}
	for n, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pane := issue3483FakeTmux(t)
			if err := os.WriteFile(pane, []byte(tc.pane), 0o644); err != nil {
				t.Fatal(err)
			}
			inst, write := issue3483Setup(t, start)
			write(issue3483Thread, "",
				issue3483Event(start.Add(time.Minute), "task_started", "t1"),
				issue3483Event(start.Add(2*time.Minute), "task_complete", "t1"))
			inst.Status = StatusWaiting
			inst.tmuxSession = &tmux.Session{Name: fmt.Sprintf("agentdeck_issue3483_%d", n), Command: "codex", SocketName: "issue3483"}
			if got := inst.Substate(); got != tc.want {
				t.Fatalf("Substate() = %q, want %q", got, tc.want)
			}
		})
	}
}
