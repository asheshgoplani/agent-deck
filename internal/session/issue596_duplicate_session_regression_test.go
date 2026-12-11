package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// startIssue596Decoy starts a second agentdeck tmux session (a plain shell
// instance running sleep) and stamps it with CLAUDE_SESSION_ID=claudeID, the
// way a stale duplicate left by an earlier start looks on the tmux server.
func startIssue596Decoy(t *testing.T, home, claudeID string) string {
	t.Helper()
	decoy := NewInstanceWithTool("issue596-decoy", home, "shell")
	decoy.Command = "sleep 600"
	if err := decoy.Start(); err != nil {
		t.Fatalf("start decoy: %v", err)
	}
	t.Cleanup(func() { _ = decoy.Kill() })
	name := decoy.GetTmuxSession().Name
	if err := exec.Command("tmux", "set-environment", "-t", name, "CLAUDE_SESSION_ID", claudeID).Run(); err != nil {
		t.Fatalf("stamp decoy env: %v", err)
	}
	if err := exec.Command("tmux", "has-session", "-t", "="+name).Run(); err != nil {
		t.Fatalf("precondition: decoy %s must be alive: %v", name, err)
	}
	return name
}

func issue596SessionGoneWithin(name string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if exec.Command("tmux", "has-session", "-t", "="+name).Run() != nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Regression for #596: starting (or restarting) a Claude session whose
// conversation id is already held by another agentdeck tmux session left both
// running, so two `claude --resume` processes fought over one conversation.
// Every spawn path must kill the other session holding the same
// CLAUDE_SESSION_ID and keep its own.
func TestRegression_Issue596_SpawnKillsDuplicateClaudeSession(t *testing.T) {
	skipIfNoTmuxBinary(t)

	cases := []struct {
		name  string
		spawn func(t *testing.T, inst *Instance, home, claudeID string) string
	}{
		{
			name: "Start",
			spawn: func(t *testing.T, inst *Instance, home, claudeID string) string {
				decoy := startIssue596Decoy(t, home, claudeID)
				if err := inst.Start(); err != nil {
					t.Fatalf("start: %v", err)
				}
				return decoy
			},
		},
		{
			name: "Restart",
			spawn: func(t *testing.T, inst *Instance, home, claudeID string) string {
				if err := inst.Start(); err != nil {
					t.Fatalf("start: %v", err)
				}
				decoy := startIssue596Decoy(t, home, claudeID)
				inst.Status = StatusRunning
				if err := inst.Restart(); err != nil {
					t.Fatalf("restart: %v", err)
				}
				return decoy
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			bin := filepath.Join(t.TempDir(), "claude")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 600\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeConfigTOML(t, home, "[claude]\ncommand = \""+bin+"\"\n")

			inst := newGuardInstance(t, home)
			inst.Title = "issue596-" + tc.name
			const claudeID = "59659659-6596-4596-8596-596596596596"
			inst.ClaudeSessionID = claudeID
			t.Cleanup(func() { _ = inst.Kill() })

			decoy := tc.spawn(t, inst, home, claudeID)

			own := inst.GetTmuxSession().Name
			if own == decoy {
				t.Fatalf("precondition: decoy and instance share tmux session %s", own)
			}
			if !issue596SessionGoneWithin(decoy, 3*time.Second) {
				t.Errorf("duplicate tmux session %s holding CLAUDE_SESSION_ID=%s survived %s of %s", decoy, claudeID, tc.name, own)
			}
			if err := exec.Command("tmux", "has-session", "-t", "="+own).Run(); err != nil {
				t.Errorf("%s killed the instance's own tmux session %s: %v", tc.name, own, err)
			}
		})
	}
}
