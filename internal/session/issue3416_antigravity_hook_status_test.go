package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startAntigravityPaneInstance(t *testing.T, name string) *Instance {
	t.Helper()
	inst := NewInstanceWithTool(name, t.TempDir(), "shell")
	inst.Command = "sleep 30"
	if err := inst.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	// Clear startup grace so UpdateStatus evaluates hooks directly.
	inst.mu.Lock()
	inst.lastStartTime = time.Now().Add(-10 * time.Second)
	inst.Tool = "antigravity"
	inst.mu.Unlock()
	return inst
}

// TestIssue3416_AntigravityHookStatus_RegistryAndDebounce verifies that
// antigravity is registered in HookStatusTool (and StatusUpdatePass) and
// participates in tmux-flip debouncing and terminal hook transitions.
func TestIssue3416_AntigravityHookStatus_RegistryAndDebounce(t *testing.T) {
	for _, variant := range []string{"antigravity", "ANTIGRAVITY", " antigravity "} {
		if !HookStatusTool(variant) {
			t.Errorf("HookStatusTool(%q) = false, want true", variant)
		}
		var pass StatusUpdatePass
		if !pass.HookStatusTool(variant) {
			t.Errorf("StatusUpdatePass.HookStatusTool(%q) = false, want true", variant)
		}
	}
	if !shouldDebounceTmuxFlipForTool("antigravity") {
		t.Errorf("shouldDebounceTmuxFlipForTool(%q) = false, want true", "antigravity")
	}

	now := time.Now()
	for _, ev := range []string{"Stop", "PermissionRequest", "Notification"} {
		cand, ok := terminalHookTransitionCandidate("antigravity", &HookStatus{
			Status:    "waiting",
			Event:     ev,
			UpdatedAt: now,
		})
		if !ok || cand.ToStatus != "waiting" {
			t.Errorf("terminalHookTransitionCandidate(antigravity, %q) = (%+v, %v), want ok waiting", ev, cand, ok)
		}
	}
	if _, ok := terminalHookTransitionCandidate("antigravity", &HookStatus{
		Status:    "waiting",
		Event:     "SessionStart",
		UpdatedAt: now,
	}); ok {
		t.Errorf("terminalHookTransitionCandidate(antigravity, SessionStart) = true, want false")
	}
}

// TestIssue3416_AntigravityLaunchExportsInstanceID verifies that Antigravity's
// launch command exports AGENTDECK_INSTANCE_ID and AGENTDECK_PROFILE before
// execing agy so lifecycle hooks inherit them even under RunCommandAsInitialProcess.
func TestIssue3416_AntigravityLaunchExportsInstanceID(t *testing.T) {
	inst := NewInstanceWithTool("agy-env-3416", t.TempDir(), "antigravity")
	cmd := inst.buildAntigravityLaunchCommand(inst.buildAntigravityResumeCommand())
	wantID := "export AGENTDECK_INSTANCE_ID=" + inst.ID + ";"
	if !strings.Contains(cmd, wantID) {
		t.Fatalf("buildAntigravityLaunchCommand() = %q, want %q", cmd, wantID)
	}
	if !strings.Contains(cmd, "export AGENTDECK_PROFILE=") {
		t.Fatalf("buildAntigravityLaunchCommand() = %q, want AGENTDECK_PROFILE export", cmd)
	}
}

// TestIssue3416_AntigravityHookFastPathDoesNotStarveSessionDiscovery verifies
// that taking the hook fast path still runs UpdateAntigravitySession so
// conversation IDs from tmux env are discovered even under continuous fresh hooks.
func TestIssue3416_AntigravityHookFastPathDoesNotStarveSessionDiscovery(t *testing.T) {
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	inst := startAntigravityPaneInstance(t, "test-agy-discover-3416")
	const convID = "conv-fastpath-3416"
	if err := inst.GetTmuxSession().SetEnvironment("ANTIGRAVITY_SESSION_ID", convID); err != nil {
		t.Fatalf("SetEnvironment: %v", err)
	}

	raw, _ := json.Marshal(map[string]any{
		"status":     "running",
		"session_id": "x",
		"event":      "PreInvocation",
		"ts":         time.Now().Unix(),
	})
	if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), raw, 0o600); err != nil {
		t.Fatalf("write hook file: %v", err)
	}

	RefreshInstancesForCLIStatus([]*Instance{inst})
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("Status = %q, want running", got)
	}
	inst.mu.RLock()
	gotConvID := inst.AntigravitySessionID
	inst.mu.RUnlock()
	if gotConvID != convID {
		t.Fatalf("AntigravitySessionID = %q, want %q (hook fast path starved session discovery)", gotConvID, convID)
	}
}

// TestIssue3416_Property_AntigravityHookStatusParityWithClaude is a
// property-style parity test verifying that for every lifecycle hook status,
// acknowledgment state, and freshness state, an antigravity session's cold-load
// and hook fast-path status matches a claude session identically.
func TestIssue3416_Property_AntigravityHookStatusParityWithClaude(t *testing.T) {
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}

	cases := []struct {
		name         string
		hookStatus   string
		hookEvent    string
		acknowledged bool
		wantStatus   Status
		wantHook     string
		wantFresh    bool
	}{
		{"UserPromptSubmit running", "running", "UserPromptSubmit", false, StatusRunning, "running", true},
		{"PreInvocation running", "running", "PreInvocation", false, StatusRunning, "running", true},
		{"Stop waiting unack", "waiting", "Stop", false, StatusWaiting, "waiting", true},
		{"Stop waiting ack -> idle", "waiting", "Stop", true, StatusIdle, "waiting", true},
		{"SessionStart waiting", "waiting", "SessionStart", false, StatusWaiting, "waiting", true},
		{"SessionEnd dead -> error", "dead", "SessionEnd", false, StatusError, "dead", true},
	}

	inst := startAntigravityPaneInstance(t, "test-agy-hook-3416")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Reset in-memory hook fields to simulate fresh CLI / cold-load read.
			inst.mu.Lock()
			inst.hookStatus = ""
			inst.hookEvent = ""
			inst.hookSessionID = ""
			inst.hookLastUpdate = time.Time{}
			inst.lastIdleCheck = time.Time{}
			inst.Status = StatusIdle
			if tc.acknowledged {
				inst.acknowledgedAt = time.Now().Add(time.Minute)
				inst.tmuxSession.Acknowledge()
			} else {
				inst.acknowledgedAt = time.Time{}
				inst.tmuxSession.ResetAcknowledged()
			}
			inst.mu.Unlock()

			raw, _ := json.Marshal(map[string]any{
				"status":     tc.hookStatus,
				"session_id": "x",
				"event":      tc.hookEvent,
				"ts":         time.Now().Unix(),
			})
			if err := os.WriteFile(filepath.Join(hooksDir, inst.ID+".json"), raw, 0o600); err != nil {
				t.Fatalf("write hook file: %v", err)
			}

			RefreshInstancesForCLIStatus([]*Instance{inst})
			if err := inst.UpdateStatus(); err != nil {
				t.Fatalf("UpdateStatus: %v", err)
			}

			gotHook, gotFresh := inst.GetHookStatus()
			if gotHook != tc.wantHook || gotFresh != tc.wantFresh {
				t.Fatalf("GetHookStatus() = (%q, %v), want (%q, %v)", gotHook, gotFresh, tc.wantHook, tc.wantFresh)
			}
			if got := inst.GetStatusThreadSafe(); got != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", got, tc.wantStatus)
			}
		})
	}
}
