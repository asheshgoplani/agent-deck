package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func statSizeOrZero(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// TestIssue3414_NotifyDaemon_SteadyStateDiskWriteRate reproduces the #3414
// notify-daemon disk-write churn scenario: 10 live sessions (7 Claude with
// fresh hook files + 3 Codex), steady-state polling via TransitionDaemon.SyncOnce.
// Holds a read transaction on a second SQLite connection so every dirty commit
// appends its WAL frames to state.db-wal, measuring exact SQLite WAL bytes
// written and commit count across 30 steady-state passes (= 60s @ 2s/pass).
func TestIssue3414_NotifyDaemon_SteadyStateDiskWriteRate(t *testing.T) {
	skipIfNoTmuxBinary(t)

	const profile = "_test_issue3414_churn"
	d, storage := bootstrapDaemonProfile(t, profile)
	db := storage.GetDB()
	dbPath := db.Path()
	walPath := dbPath + "-wal"

	origProbe := updateInstanceStatus.Load().(statusProbeFunc)
	updateInstanceStatus.Store(statusProbeFunc(func(inst *Instance) error { return nil }))
	t.Cleanup(func() { updateInstanceStatus.Store(origProbe) })

	projDir := filepath.Join(t.TempDir(), "proj-3414")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	var instances []*Instance
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	for idx := 0; idx < 10; idx++ {
		name := fmt.Sprintf("claude-%d", idx)
		if idx >= 7 {
			name = fmt.Sprintf("codex-%d", idx)
		}
		inst := NewInstanceWithGroupAndTool(name, projDir, DefaultGroupPath, "shell")
		inst.Command = "sleep 60"
		if err := inst.Start(); err != nil {
			t.Fatalf("start session %d: %v", idx, err)
		}
		captured := inst
		t.Cleanup(func() { _ = captured.Kill() })

		if idx < 7 {
			sid := fmt.Sprintf("11111111-1111-4111-8111-1111111111%02d", idx)
			inst.Tool = "claude"
			inst.Status = StatusWaiting
			inst.ClaudeSessionID = sid
			inst.ClaudeDetectedAt = now
			inst.lastActivityAt = now
			inst.lastActivityPersisted = now
			payload, _ := json.Marshal(map[string]any{
				"status":     "waiting",
				"session_id": sid,
				"event":      "Stop",
				"ts":         now.Unix(),
				"cwd":        projDir,
			})
			if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), payload, 0o600); err != nil {
				t.Fatalf("write hook %d: %v", idx, err)
			}
		} else {
			sid := fmt.Sprintf("22222222-2222-4222-8222-2222222222%02d", idx)
			inst.Tool = "codex"
			inst.Status = StatusWaiting
			inst.CodexSessionID = sid
			inst.CodexDetectedAt = now
			inst.lastActivityAt = now
			inst.lastActivityPersisted = now
			if ts := inst.GetTmuxSession(); ts != nil {
				_ = ts.SetEnvironment("CODEX_SESSION_ID", sid)
			}
		}
		instances = append(instances, inst)
	}

	if err := storage.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
		t.Fatalf("SaveWithGroups: %v", err)
	}

	// Pass 1: warm-up baseline (seeds links, turn baseline, substates, heartbeat).
	d.SyncOnce(context.Background())

	// Checkpoint and pin a reader so every subsequent dirty commit appends WAL frames.
	if _, err := db.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("wal_checkpoint: %v", err)
	}
	pinDB, err := sql.Open("sqlite", sqliteuri.File(dbPath)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open pinDB: %v", err)
	}
	pinDB.SetMaxOpenConns(1)
	pinTx, err := pinDB.Begin()
	if err != nil {
		_ = pinDB.Close()
		t.Fatalf("begin pinTx: %v", err)
	}
	var cnt int
	_ = pinTx.QueryRow("SELECT count(*) FROM instances").Scan(&cnt)
	t.Cleanup(func() {
		_ = pinTx.Rollback()
		_ = pinDB.Close()
	})

	obs, err := db.NewRegistryObserver()
	if err != nil {
		t.Fatalf("NewRegistryObserver: %v", err)
	}
	t.Cleanup(func() { _ = obs.Close() })
	lastVer, err := obs.Version()
	if err != nil {
		t.Fatalf("initial observer version: %v", err)
	}

	walBefore := statSizeOrZero(walPath)
	hbPath, _ := notifyHeartbeatPath()
	var hbRewrites int
	var lastHBContent []byte
	if b, err := os.ReadFile(hbPath); err == nil {
		lastHBContent = b
	}

	// Simulate 30 steady-state SyncOnce passes (= 60s at 2s poll interval).
	const steadyPasses = 30
	commits := 0
	for pass := 0; pass < steadyPasses; pass++ {
		d.SyncOnce(context.Background())
		if ver, err := obs.Version(); err == nil && ver != lastVer {
			commits++
			lastVer = ver
		}
		if b, err := os.ReadFile(hbPath); err == nil && string(b) != string(lastHBContent) {
			hbRewrites++
			lastHBContent = b
		}
	}

	walAfter := statSizeOrZero(walPath)
	walDelta := walAfter - walBefore
	bytesPerHour := walDelta * 60
	mbPerDay := float64(walDelta*1440) / (1024 * 1024)
	t.Logf("Steady-state notify-daemon (10 sessions, %d passes = 60s @ 2s/pass): WAL delta = %d bytes (%.2f KB/hr, %.2f MB/day), pass-commits = %d, heartbeat rewrites = %d/%d",
		steadyPasses, walDelta, float64(bytesPerHour)/1024.0, mbPerDay, commits, hbRewrites, steadyPasses)

	if walDelta != 0 || commits != 0 {
		t.Fatalf("steady-state notify-daemon wrote %d WAL bytes (%d pass commits, %.2f MB/day) over %d unchanged passes; want 0",
			walDelta, commits, mbPerDay, steadyPasses)
	}
	if hbRewrites > 1 {
		t.Fatalf("steady-state notify-daemon rewrote heartbeat %d times in %d tight passes; want <= 1",
			hbRewrites, steadyPasses)
	}
}

// TestIssue3414_Property_DetectedAtInvariantOnUnchangedPoll verifies that
// repeated session-ID polls with an unchanged ID never drift CodexDetectedAt
// or GeminiDetectedAt, while genuine ID changes or zero timestamps still stamp DetectedAt.
func TestIssue3414_Property_DetectedAtInvariantOnUnchangedPoll(t *testing.T) {
	skipIfNoTmuxBinary(t)

	inst := NewInstanceWithTool("codex-detect-3414", t.TempDir(), "shell")
	inst.Command = "sleep 60"
	if err := inst.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })

	initialDetected := time.Unix(1_796_274_474, 0)
	const sid1 = "aaaaaaaa-1111-4111-8111-111111111111"
	const sid2 = "bbbbbbbb-2222-4222-8222-222222222222"

	inst.Tool = "codex"
	inst.CodexSessionID = sid1
	inst.CodexDetectedAt = initialDetected
	if err := inst.GetTmuxSession().SetEnvironment("CODEX_SESSION_ID", sid1); err != nil {
		t.Fatalf("SetEnvironment: %v", err)
	}

	rng := rand.New(rand.NewSource(34140))
	expectedSID := sid1
	expectedAt := initialDetected
	for step := 0; step < 15; step++ {
		rotate := rng.Intn(5) == 0
		if rotate {
			if expectedSID == sid1 {
				expectedSID = sid2
			} else {
				expectedSID = sid1
			}
			if err := inst.GetTmuxSession().SetEnvironment("CODEX_SESSION_ID", expectedSID); err != nil {
				t.Fatalf("step %d SetEnvironment: %v", step, err)
			}
		}

		// Prevent process probe from interfering; exercise the tmux-env path directly.
		inst.lastCodexProbeAt = time.Now()
		inst.updateCodexSessionForPass(nil, false, &StatusUpdatePass{}, false)

		if inst.CodexSessionID != expectedSID {
			t.Fatalf("step %d CodexSessionID = %q, want %q", step, inst.CodexSessionID, expectedSID)
		}
		if rotate {
			if !inst.CodexDetectedAt.After(expectedAt) {
				t.Fatalf("step %d rotated CodexSessionID did not advance CodexDetectedAt (got %v, prev %v)",
					step, inst.CodexDetectedAt, expectedAt)
			}
			expectedAt = inst.CodexDetectedAt
		} else if !inst.CodexDetectedAt.Equal(expectedAt) {
			t.Fatalf("step %d unchanged CodexSessionID drifted CodexDetectedAt from %v to %v",
				step, expectedAt, inst.CodexDetectedAt)
		}
	}

	// Also test Gemini tmux-env path does not drift GeminiDetectedAt on unchanged ID.
	inst.Tool = "gemini"
	inst.GeminiSessionID = sid1
	inst.GeminiDetectedAt = initialDetected
	if err := inst.GetTmuxSession().SetEnvironment("GEMINI_SESSION_ID", sid1); err != nil {
		t.Fatalf("SetEnvironment gemini: %v", err)
	}
	inst.syncGeminiSessionFromTmux()
	if !inst.GeminiDetectedAt.Equal(initialDetected) {
		t.Fatalf("unchanged GeminiSessionID drifted GeminiDetectedAt from %v to %v",
			initialDetected, inst.GeminiDetectedAt)
	}
	_ = tmux.DefaultSocketName()
}
