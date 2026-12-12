package session

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func readProcSelfIO() (rchar, syscr int64, ok bool) {
	if runtime.GOOS != "linux" {
		return 0, 0, false
	}
	raw, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return 0, 0, false
	}
	var gotR, gotS bool
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "rchar":
			rchar, gotR = n, true
		case "syscr":
			syscr, gotS = n, true
		}
	}
	return rchar, syscr, gotR && gotS
}

type noTUIFleetConfig struct {
	profiles       []string
	claudeFresh    int // live Claude sessions with fresh waiting hooks + ~1.5 MB transcripts
	claudeStale    int // live Claude sessions with stale hooks + ~1.5 MB transcripts
	idleShells     int // live idle shell sessions
	deadOtherSock  int // dead rows on a private non-default tmux socket
	transcriptReps int // ~5 KB per rep of filler assistant lines after the initial human prompt
}

// buildNoTUIDaemonFleet sets up an isolated HOME and two populated profiles with
// no live TUI heartbeat (tuiAlive == false), live quiet tmux sessions on the
// test's private tmux server, multi-MB Claude JSONL transcripts, and dead rows
// on a separate private tmux socket — reproducing the live deckbox notify-daemon
// hot path.
func buildNoTUIDaemonFleet(t *testing.T, cfg noTUIFleetConfig) *TransitionDaemon {
	t.Helper()
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("AGENT_DECK_HOME", "")
	t.Setenv("AGENT_DECK_PROFILE", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	ClearUserConfigCache()
	ResetInboxFingerprintCacheForTest()
	t.Cleanup(func() {
		ClearUserConfigCache()
		ResetInboxFingerprintCacheForTest()
	})

	if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o700); err != nil {
		t.Fatalf("mkdir .agent-deck: %v", err)
	}
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	projectsDir := filepath.Join(home, ".claude", "projects")
	bigAssistant := fxAssistantText("a-big", strings.Repeat("lorem ipsum dolor sit amet ", 180))
	var fillerBuilder strings.Builder
	fillerBuilder.WriteString(fxHuman("u0", "implement feature"))
	fillerBuilder.WriteByte('\n')
	for r := 0; r < cfg.transcriptReps; r++ {
		fillerBuilder.WriteString(bigAssistant)
		fillerBuilder.WriteByte('\n')
	}
	fillerBuilder.WriteString(fxAssistantText("a-end", "done."))
	fillerBuilder.WriteByte('\n')
	transcriptBytes := []byte(fillerBuilder.String())

	otherSocket := ""
	if cfg.deadOtherSock > 0 {
		otherSocket = deadRowSocket(t, "l316", "l316-keep-alive")
	}

	now := time.Now().UTC().Truncate(time.Second)
	for pIdx, profile := range cfg.profiles {
		st, err := NewStorageWithProfile(profile)
		if err != nil {
			t.Fatalf("NewStorageWithProfile(%s): %v", profile, err)
		}
		var instances []*Instance

		addLiveClaude := func(idx int, freshHook bool) {
			projDir := filepath.Join(home, "work", profile, fmt.Sprintf("claude-%v-%02d", freshHook, idx))
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatalf("mkdir proj: %v", err)
			}
			inst := NewInstanceWithGroupAndTool(fmt.Sprintf("l316-%s-c-%v-%02d", profile, freshHook, idx), projDir, DefaultGroupPath, "shell")
			if err := inst.tmuxSession.Start("exec sleep 3600"); err != nil {
				t.Fatalf("tmux start claude fixture: %v", err)
			}
			sess := inst.tmuxSession
			t.Cleanup(func() { _ = sess.Kill() })

			sid := fmt.Sprintf("aaaa%04d-%04d-4111-8111-%012d", pIdx, idx, map[bool]int{true: 1, false: 2}[freshHook])
			inst.Tool = "claude"
			inst.Status = StatusWaiting
			inst.ClaudeSessionID = sid
			inst.ClaudeDetectedAt = now
			inst.LastStartedAt = now.Add(-10 * time.Minute)
			inst.lastActivityAt = now
			inst.lastActivityPersisted = now
			_ = sess.SetEnvironment("CLAUDE_SESSION_ID", sid)

			claudeDir := filepath.Join(projectsDir, ConvertToClaudeDirName(projDir))
			if err := os.MkdirAll(claudeDir, 0o755); err != nil {
				t.Fatalf("mkdir claude proj: %v", err)
			}
			if err := os.WriteFile(filepath.Join(claudeDir, sid+".jsonl"), transcriptBytes, 0o644); err != nil {
				t.Fatalf("write transcript: %v", err)
			}

			hookTS := now.Unix()
			if !freshHook {
				hookTS = now.Add(-10 * time.Minute).Unix()
			}
			payload, _ := json.Marshal(map[string]any{
				"status":     "waiting",
				"session_id": sid,
				"event":      "Stop",
				"ts":         hookTS,
				"cwd":        projDir,
			})
			if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), payload, 0o600); err != nil {
				t.Fatalf("write hook: %v", err)
			}
			instances = append(instances, inst)
		}

		for i := 0; i < cfg.claudeFresh; i++ {
			addLiveClaude(i, true)
		}
		for i := 0; i < cfg.claudeStale; i++ {
			addLiveClaude(i, false)
		}
		for i := 0; i < cfg.idleShells; i++ {
			projDir := filepath.Join(home, "work", profile, fmt.Sprintf("shell-%02d", i))
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatalf("mkdir shell proj: %v", err)
			}
			inst := NewInstanceWithGroupAndTool(fmt.Sprintf("l316-%s-sh-%02d", profile, i), projDir, DefaultGroupPath, "shell")
			if err := inst.tmuxSession.Start("exec sleep 3600"); err != nil {
				t.Fatalf("tmux start shell fixture: %v", err)
			}
			sess := inst.tmuxSession
			t.Cleanup(func() { _ = sess.Kill() })
			inst.Status = StatusIdle
			inst.LastStartedAt = now.Add(-10 * time.Minute)
			sess.Acknowledge()
			instances = append(instances, inst)
		}
		for i := 0; i < cfg.deadOtherSock; i++ {
			name := fmt.Sprintf("l316-%s-dead-%02d", profile, i)
			inst := &Instance{
				ID:             name,
				Title:          name,
				ProjectPath:    filepath.Join(home, "work", profile, name),
				GroupPath:      DefaultGroupPath,
				Tool:           "claude",
				Status:         StatusError,
				CreatedAt:      now.Add(-time.Hour),
				LastStartedAt:  now.Add(-time.Hour),
				TmuxSocketName: otherSocket,
			}
			if i%2 == 1 {
				inst.Status = StatusStopped
			}
			inst.tmuxSession = tmux.ReconnectSessionLazy(name, name, inst.ProjectPath, "", string(inst.Status))
			inst.tmuxSession.SocketName = otherSocket
			instances = append(instances, inst)
		}

		if err := st.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
			t.Fatalf("SaveWithGroups(%s): %v", profile, err)
		}
		// Mark idle shell sessions acknowledged in SQLite so reloads restore idle.
		if db := st.GetDB(); db != nil {
			for _, inst := range instances {
				if inst.Status == StatusIdle {
					_ = db.SetAcknowledged(inst.ID, true)
				}
			}
		}
		_ = st.Close()
	}

	d := NewTransitionDaemon()
	t.Cleanup(func() {
		d.Flush()
		for _, s := range d.storages {
			if s != nil {
				_ = s.Close()
			}
		}
	})
	return d
}

// TestL316_ProfileNoTUIDaemonTicks reproduces the deckbox notify-daemon CPU hot
// path (no live TUI, 2 populated profiles, live quiet Claude/shell sessions with
// ~1.5 MB transcripts + dead non-default-socket rows) and prints a CPU profile
// plus per-tick tmux subprocess and rchar metrics. Opt-in via -bench=NONE.
func TestL316_ProfileNoTUIDaemonTicks(t *testing.T) {
	if f := flag.Lookup("test.bench"); f == nil || f.Value.String() == "" {
		t.Skip("profiling: run with -bench=NONE")
	}
	d := buildNoTUIDaemonFleet(t, noTUIFleetConfig{
		profiles:       []string{"alpha", "beta"},
		claudeFresh:    4,
		claudeStale:    4,
		idleShells:     2,
		deadOtherSock:  4,
		transcriptReps: 300, // ~1.5 MB per Claude transcript
	})

	// Let even the last pane clear tmux's two-second quiet window before
	// measuring steady state. Keep the warm-up passes outside the profile.
	time.Sleep(2 * time.Second)

	// Two warm-up passes seed baseline and settle initial probes.
	d.SyncOnce(context.Background())
	d.SyncOnce(context.Background())

	const ticks = 15
	profPath := filepath.Join(t.TempDir(), "cpu-l316.pprof")
	out, err := os.Create(profPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(out); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}

	tmuxBefore := tmux.SubprocessStarts()
	rcharBefore, syscrBefore, hasIO := readProcSelfIO()
	t0 := time.Now()
	for i := 0; i < ticks; i++ {
		d.SyncOnce(context.Background())
	}
	elapsed := time.Since(t0)
	rcharAfter, syscrAfter, _ := readProcSelfIO()
	tmuxDelta := tmux.SubprocessStarts() - tmuxBefore

	pprof.StopCPUProfile()
	_ = out.Close()

	t.Logf("MEASURE l316_no_tui ticks=%d wall_ms/tick=%.2f tmux_starts/tick=%.2f (total=%d)",
		ticks,
		float64(elapsed.Microseconds())/float64(ticks)/1000.0,
		float64(tmuxDelta)/float64(ticks),
		tmuxDelta,
	)
	if hasIO {
		t.Logf("MEASURE l316_no_tui_io rchar_kb/tick=%.1f syscr/tick=%.1f (total_rchar=%d total_syscr=%d)",
			float64(rcharAfter-rcharBefore)/float64(ticks)/1024.0,
			float64(syscrAfter-syscrBefore)/float64(ticks),
			rcharAfter-rcharBefore,
			syscrAfter-syscrBefore,
		)
	}
	if top, err := exec.Command("go", "tool", "pprof", "-top", "-nodecount=25", profPath).CombinedOutput(); err == nil {
		t.Logf("CPU PROFILE (-top):\n%s", string(top))
	} else {
		t.Logf("go tool pprof skipped: %v", err)
	}
}

// TestL316_DaemonNoTUISteadyState_WorkPerTickBounded pins the steady-state cost
// of TransitionDaemon.SyncOnce when no TUI is alive:
//  1. Tmux subprocess spawns stay O(1) per pass (global cache refreshes only;
//     no per-session capture-pane, show-environment, or dead-row has-session).
//  2. Unchanged Claude transcripts are not re-scanned by readJSONLTail on every
//     tick (measured via /proc/self/io rchar on Linux).
func TestL316_DaemonNoTUISteadyState_WorkPerTickBounded(t *testing.T) {
	d := buildNoTUIDaemonFleet(t, noTUIFleetConfig{
		profiles:       []string{"alpha", "beta"},
		claudeFresh:    3,
		claudeStale:    3,
		idleShells:     2,
		deadOtherSock:  4,
		transcriptReps: 300, // ~1.5 MB per Claude transcript (12 Claude sessions = ~18 MB total)
	})

	// As in the profiler, measure quiet panes only after the activity window.
	time.Sleep(2 * time.Second)
	// Warm-up passes seed baseline, initial tmux probe state, and dead-row timestamps.
	d.SyncOnce(context.Background())
	d.SyncOnce(context.Background())

	const steadyTicks = 5
	tmuxBefore := tmux.SubprocessStarts()
	rcharBefore, syscrBefore, hasIO := readProcSelfIO()
	for i := 0; i < steadyTicks; i++ {
		d.SyncOnce(context.Background())
	}
	tmuxDelta := tmux.SubprocessStarts() - tmuxBefore
	rcharAfter, syscrAfter, _ := readProcSelfIO()

	tmuxPerTick := float64(tmuxDelta) / float64(steadyTicks)
	t.Logf("Steady-state no-TUI daemon (2 profiles, 16 live + 8 dead-other-socket sessions, %d ticks): tmux_starts=%d (%.2f/tick)",
		steadyTicks, tmuxDelta, tmuxPerTick)

	// One SyncOnce pass should run only the shared tmux cache refreshes
	// (RefreshExistingSessions + RefreshPaneInfoCache = 2) plus at most one
	// shared list-sessions for the non-default socket (= 3/tick, with +1/tick
	// headroom for a slow CI runner crossing passSessionListMaxAge), with zero
	// per-session capture-pane, show-environment, or dead-row probes (36/tick
	// before the fix).
	if tmuxPerTick > 4.0 {
		t.Errorf("steady-state no-TUI daemon started %.2f tmux subprocesses/tick (%d over %d ticks); want <= 4.0/tick",
			tmuxPerTick, tmuxDelta, steadyTicks)
	}

	if hasIO {
		rcharPerTick := (rcharAfter - rcharBefore) / int64(steadyTicks)
		syscrPerTick := (syscrAfter - syscrBefore) / int64(steadyTicks)
		t.Logf("Steady-state no-TUI daemon IO: rchar=%d B/tick (%.1f KB/tick), syscr=%d/tick",
			rcharPerTick, float64(rcharPerTick)/1024.0, syscrPerTick)
		// 12 Claude sessions x ~1.5 MB transcripts would read ~18+ MB/tick if
		// readJSONLTail runs on fresh reloaded instances. Without redundant
		// transcript prompt scans, steady-state reads stay well under 2 MB/tick.
		const maxRcharPerTick = 2 << 20
		if rcharPerTick > maxRcharPerTick {
			t.Errorf("steady-state no-TUI daemon read %d bytes/tick (%.1f MB/tick); want <= %d bytes/tick (redundant transcript scans)",
				rcharPerTick, float64(rcharPerTick)/(1024*1024), maxRcharPerTick)
		}
	}

	// Safety check: preserving per-session probe caches across LoadWithGroups
	// reloads must NOT delay detection of a fresh hook transition on a quiet
	// idle session (even when window_activity has not moved).
	st, err := NewStorageWithProfile("alpha")
	if err != nil {
		t.Fatalf("NewStorageWithProfile(alpha): %v", err)
	}
	defer st.Close()
	loaded, _, err := st.LoadWithGroups()
	if err != nil {
		t.Fatalf("LoadWithGroups(alpha): %v", err)
	}
	var idleTarget *Instance
	for _, inst := range loaded {
		if inst.Tool == "claude" && inst.ClaudeSessionID != "" {
			idleTarget = inst
			break
		}
	}
	if idleTarget == nil {
		t.Fatal("expected a Claude instance in profile alpha")
	}
	idleTarget.Status = StatusIdle
	if err := st.SaveWithGroups(loaded, NewGroupTree(loaded)); err != nil {
		t.Fatalf("SaveWithGroups(alpha): %v", err)
	}
	_ = st.GetDB().SetAcknowledged(idleTarget.ID, true)
	// Remove its prior hook file and settle it at idle with lastIdleCheck populated.
	_ = os.Remove(filepath.Join(GetHooksDir(), idleTarget.ID+".json"))
	d.SyncOnce(context.Background())
	d.SyncOnce(context.Background())
	if got := d.lastStatus["alpha"][idleTarget.ID]; got != string(StatusIdle) {
		t.Fatalf("settled idle status = %q, want %q", got, StatusIdle)
	}
	// Write a fresh UserPromptSubmit ("running") hook without touching the tmux pane.
	runningHook, _ := json.Marshal(map[string]any{
		"status":     "running",
		"session_id": idleTarget.ClaudeSessionID,
		"event":      "UserPromptSubmit",
		"ts":         time.Now().Unix(),
		"cwd":        idleTarget.ProjectPath,
	})
	if err := os.WriteFile(filepath.Join(GetHooksDir(), idleTarget.ID+".json"), runningHook, 0o600); err != nil {
		t.Fatalf("write running hook: %v", err)
	}
	d.SyncOnce(context.Background())
	if got := d.lastStatus["alpha"][idleTarget.ID]; got != string(StatusRunning) {
		t.Fatalf("after fresh running hook on quiet idle pane: status = %q, want %q", got, StatusRunning)
	}
}

// TestL316_PermissionPromptAfterQuietPanePass_NotDroppedAsSilentSettle guards
// against Verdict 1 F1: a pane substate (idle-at-empty-prompt) cached during an
// earlier pane-path pass must not ride across a subsequent hook-fast-path turn
// into PermissionRequest, where emitTurnInner would drop the unclassified turn
// as a silent settle and suppress the parent alert.
func TestL316_PermissionPromptAfterQuietPanePass_NotDroppedAsSilentSettle(t *testing.T) {
	skipIfNoTmuxBinary(t)
	const profile = "_test_l316_perm_prompt"
	d, storage := bootstrapDaemonProfile(t, profile)
	ResetInboxFingerprintCacheForTest()
	t.Cleanup(ResetInboxFingerprintCacheForTest)

	projDir := filepath.Join(t.TempDir(), "proj-perm")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	parent := NewInstanceWithGroupAndTool("conductor-l316", projDir, DefaultGroupPath, "claude")
	parent.IsConductor = true
	parent.Status = StatusIdle
	parent.LastStartedAt = now.Add(-10 * time.Minute)

	child := NewInstanceWithGroupAndTool("child-l316-perm", projDir, DefaultGroupPath, "shell")
	// Render a realistic Claude empty prompt so the pane-path pass classifies
	// SubstateIdleAtEmptyPrompt.
	promptCmd := `printf '────────────────────\n❯ \n────────────────────\n  ? for shortcuts\n'; exec sleep 3600`
	if err := child.tmuxSession.Start(promptCmd); err != nil {
		t.Fatalf("tmux start child: %v", err)
	}
	sess := child.tmuxSession
	t.Cleanup(func() { _ = sess.Kill() })
	// Give the shell a moment to print the prompt into the pane.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if out, err := sess.CapturePane(); err == nil && strings.Contains(out, "for shortcuts") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	sid := "cccc1111-2222-4333-8444-555566667777"
	child.Tool = "claude"
	child.Command = "claude"
	child.ParentSessionID = parent.ID
	child.Status = StatusWaiting
	child.ClaudeSessionID = sid
	child.ClaudeDetectedAt = now
	child.LastStartedAt = now.Add(-10 * time.Minute)

	claudeDir := filepath.Join(os.Getenv("HOME"), ".claude", "projects", ConvertToClaudeDirName(projDir))
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir claude proj: %v", err)
	}
	transcriptPath := filepath.Join(claudeDir, sid+".jsonl")
	initialTranscript := fxHuman("u0", "first task") + "\n" + fxAssistantText("a0", "done.") + "\n"
	if err := os.WriteFile(transcriptPath, []byte(initialTranscript), 0o644); err != nil {
		t.Fatalf("write initial transcript: %v", err)
	}

	// Stale Stop hook (> hookFastPathWindow = 2m) forces the daemon onto the
	// pane path, where GetStatus caches SubstateIdleAtEmptyPrompt.
	writeHook := func(status, event string, ts int64) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"status":     status,
			"session_id": sid,
			"event":      event,
			"ts":         ts,
			"cwd":        projDir,
		})
		if err := os.WriteFile(filepath.Join(hooksDir, child.ID+".json"), payload, 0o600); err != nil {
			t.Fatalf("write hook %s/%s: %v", status, event, err)
		}
	}
	writeHook("waiting", "Stop", now.Add(-5*time.Minute).Unix())

	all := []*Instance{parent, child}
	if err := storage.SaveWithGroups(all, NewGroupTree(all)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	// Pass 1 & 2: pane path classifies idle-at-empty-prompt.
	d.SyncOnce(context.Background())
	d.SyncOnce(context.Background())
	if got := d.lastJournaled[profile][child.ID]; got != "waiting|idle-at-empty-prompt" {
		t.Fatalf("baseline journal key = %q, want waiting|idle-at-empty-prompt (fixture must reach pane substate)", got)
	}
	if lines := readInboxLines(t, parent.ID); len(lines) != 0 {
		t.Fatalf("baseline parent inbox = %d lines, want 0", len(lines))
	}

	// New turn starts on the hook fast path (UserPromptSubmit -> running).
	writeHook("running", "UserPromptSubmit", time.Now().Unix())
	d.SyncOnce(context.Background())
	if got := d.lastStatus[profile][child.ID]; got != string(StatusRunning) {
		t.Fatalf("mid-turn status = %q, want running", got)
	}

	// Transcript now ends with a user prompt and a tool_use block (no assistant
	// text yet, simulating a child blocked on PermissionRequest). Backdate mtime
	// past turnFlushRaceWindow (10s) so emitTurnInner treats the turn as
	// unclassified immediately instead of pending.
	toolUse := `{"type":"assistant","uuid":"a1-tool","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"ls"}}]}}`
	blockedTranscript := initialTranscript + fxHuman("u1", "run command") + "\n" + toolUse + "\n"
	if err := os.WriteFile(transcriptPath, []byte(blockedTranscript), 0o644); err != nil {
		t.Fatalf("write blocked transcript: %v", err)
	}
	past := time.Now().Add(-30 * time.Second)
	if err := os.Chtimes(transcriptPath, past, past); err != nil {
		t.Fatalf("chtimes transcript: %v", err)
	}

	// PermissionRequest hook fires (waiting, inside blockingHookGrace so no
	// pane capture runs on the hook fast path).
	writeHook("waiting", "PermissionRequest", time.Now().Unix())
	d.SyncOnce(context.Background())
	d.Flush()

	if got := d.lastJournaled[profile][child.ID]; strings.Contains(got, "idle-at-empty-prompt") {
		t.Errorf("journaled stale carried substate %q after PermissionRequest hook", got)
	}
	lines := readInboxLines(t, parent.ID)
	if len(lines) == 0 {
		t.Fatalf("parent inbox has 0 records after PermissionRequest; stale carried substate dropped the alert as a silent settle")
	}
}

// TestL316_ErrorRowRevivedSameName_DetectedImmediately guards against Verdict 1
// F2 / Verdict 2 F2: an error row whose tmux session is recreated under the
// same name (without updating LastStartedAt in SQLite) must be detected on the
// next daemon pass rather than staying stuck at error for errorRecheckInterval.
func TestL316_ErrorRowRevivedSameName_DetectedImmediately(t *testing.T) {
	skipIfNoTmuxBinary(t)
	const profile = "_test_l316_err_revive"
	d, storage := bootstrapDaemonProfile(t, profile)

	projDir := filepath.Join(t.TempDir(), "proj-revive")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}

	inst := NewInstanceWithGroupAndTool("l316-revive-row", projDir, DefaultGroupPath, "shell")
	if err := inst.tmuxSession.Start("exec sleep 3600"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	tmuxName := inst.tmuxSession.TmuxName()
	t.Cleanup(func() {
		_ = exec.Command("tmux", "kill-session", "-t", tmuxName).Run()
	})
	inst.Tool = "claude"
	inst.Status = StatusWaiting
	inst.CreatedAt = time.Now().Add(-10 * time.Minute)
	inst.LastStartedAt = time.Now().Add(-10 * time.Minute)
	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTree([]*Instance{inst})); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	// Confirm live baseline, then kill the tmux session and let the daemon mark error.
	d.SyncOnce(context.Background())
	if err := inst.tmuxSession.Kill(); err != nil {
		t.Fatalf("tmux kill: %v", err)
	}
	d.SyncOnce(context.Background())
	d.SyncOnce(context.Background())
	if got := d.lastStatus[profile][inst.ID]; got != string(StatusError) {
		t.Fatalf("after kill status = %q, want %q", got, StatusError)
	}

	// Recreate the tmux session out-of-band under the exact same name without
	// changing LastStartedAt in SQLite.
	if out, err := exec.Command("tmux", "new-session", "-d", "-s", tmuxName, "exec sleep 3600").CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session revive: %v %s", err, out)
	}

	d.SyncOnce(context.Background())
	if got := d.lastStatus[profile][inst.ID]; got == string(StatusError) {
		t.Fatalf("revived tmux session stayed %q on next pass; carried lastErrorCheck hid the revival", got)
	}
}

// TestL316_IdlePaneDeathWithRemainOnExit_DetectedImmediately guards against
// Verdict 2 F1: a quiet idle session whose process exits with remain-on-exit on
// (leaving window_activity unchanged) must be detected on the next pass rather
// than delayed ~10s by a carried lastIdleCheck throttle.
func TestL316_IdlePaneDeathWithRemainOnExit_DetectedImmediately(t *testing.T) {
	skipIfNoTmuxBinary(t)
	const profile = "_test_l316_idle_death"
	d, storage := bootstrapDaemonProfile(t, profile)

	projDir := filepath.Join(t.TempDir(), "proj-idle-death")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}

	inst := NewInstanceWithGroupAndTool("l316-idle-death", projDir, DefaultGroupPath, "shell")
	if err := inst.tmuxSession.Start("exec sleep 3600"); err != nil {
		t.Fatalf("tmux start: %v", err)
	}
	sess := inst.tmuxSession
	tmuxName := sess.TmuxName()
	t.Cleanup(func() { _ = sess.Kill() })

	if out, err := exec.Command("tmux", "set-option", "-t", tmuxName, "remain-on-exit", "on").CombinedOutput(); err != nil {
		t.Fatalf("set remain-on-exit: %v %s", err, out)
	}

	inst.Status = StatusIdle
	inst.LastStartedAt = time.Now().Add(-10 * time.Minute)
	sess.Acknowledge()
	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTree([]*Instance{inst})); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}
	_ = storage.GetDB().SetAcknowledged(inst.ID, true)

	// Two warm-up passes settle the idle session.
	d.SyncOnce(context.Background())
	d.SyncOnce(context.Background())
	if got := d.lastStatus[profile][inst.ID]; got != string(StatusIdle) {
		t.Fatalf("baseline idle status = %q, want %q", got, StatusIdle)
	}

	// Terminate only the pane's exact sleep PID so the pane dies silently with
	// remain-on-exit on (no output written, window_activity unchanged).
	pidOut, err := exec.Command("tmux", "list-panes", "-t", tmuxName, "-F", "#{pane_pid}").Output()
	if err != nil {
		t.Fatalf("list-panes pid: %v", err)
	}
	panePID, err := strconv.Atoi(strings.TrimSpace(string(pidOut)))
	if err != nil || panePID <= 0 {
		t.Fatalf("invalid pane_pid %q: %v", string(pidOut), err)
	}
	proc, err := os.FindProcess(panePID)
	if err != nil {
		t.Fatalf("FindProcess(%d): %v", panePID, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("Kill(%d): %v", panePID, err)
	}
	// Wait until tmux marks the pane dead.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		out, err := exec.Command("tmux", "list-panes", "-t", tmuxName, "-F", "#{pane_dead}").Output()
		if err == nil && strings.TrimSpace(string(out)) == "1" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	d.SyncOnce(context.Background())
	if got := d.lastStatus[profile][inst.ID]; got == string(StatusIdle) {
		t.Fatalf("dead remain-on-exit pane stayed %q on next pass; carried lastIdleCheck delayed detection", got)
	}
}

// A hit must keep the original deadline. Backdate the sample so the test
// exercises both sides of the one-minute cap without sleeping a minute.
func TestDaemonQuietRecheckDeadline(t *testing.T) {
	const profile = "_test_quiet_deadline"
	d, storage := bootstrapDaemonProfile(t, profile)
	inst := newDaemonPrompt(t, storage)
	time.Sleep(2 * time.Second)
	d.syncProfile(profile)
	probes := d.prevProbes[profile]
	first, ok := probes[inst.ID]
	if !ok {
		t.Fatal("expected a quiet prompt baseline")
	}
	captured := first.inst.GetTmuxSession().CachedSubstateAt()
	first.checkedAt = time.Now().Add(-30 * time.Second)
	probes[inst.ID] = first
	d.syncProfile(profile)
	hit := d.prevProbes[profile][inst.ID]
	if hit.checkedAt != first.checkedAt || hit.inst.GetTmuxSession().CachedSubstateAt() != captured {
		t.Fatal("a quiet hit must preserve the sample and its original deadline")
	}
	hit.checkedAt = time.Now().Add(-60 * time.Second)
	d.prevProbes[profile][inst.ID] = hit
	d.syncProfile(profile)
	fresh, ok := d.prevProbes[profile][inst.ID]
	if !ok || !fresh.inst.GetTmuxSession().CachedSubstateAt().After(captured) {
		t.Fatal("expected a fresh pane capture after one minute")
	}
}
