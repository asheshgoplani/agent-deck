package session

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func TestAntigravityKickoffTimeout(t *testing.T) {
	dir := t.TempDir()
	inst := &Instance{ID: "child", Tool: "antigravity", tmuxSession: tmux.NewSession("kickoff", dir), storageSnapshot: &instanceStorageSnapshot{profile: "work", dbPath: filepath.Join(dir, "state.db")}}
	oldRun := kickoffRun
	kickoffRun = func(*Instance) string { return "original" }
	t.Cleanup(func() { kickoffRun = oldRun })
	now := time.Now()
	start := now
	oldClock := kickoffNow
	kickoffNow = func() time.Time { return now }
	t.Cleanup(func() { kickoffNow = oldClock })
	old := launchReadyWait
	t.Cleanup(func() { launchReadyWait = old })
	launchReadyWait = func(send.AgentReadyChecker, string, time.Duration, send.PromptGates) error {
		now = now.Add(time.Second) // an early failure only spent one second
		return errors.New("Antigravity composer not ready")
	}
	const task = "one\ntwo"
	calls := 0
	t.Cleanup(SetQueuedMessageSink(func(profile, path string, target *Instance, msg string) error {
		calls++
		if elapsed := now.Sub(start); elapsed != send.DefaultAgentReadyTimeout {
			t.Errorf("queued after %s, want %s", elapsed, send.DefaultAgentReadyTimeout)
		}
		if profile != "work" || path != dir || target.ID != inst.ID || target.KickoffRun() != "original" || msg != task {
			t.Error("wrong queued kickoff")
		}
		return nil
	}, time.Minute))
	if err := startMessageSender(inst, task); err != nil {
		t.Errorf("live kickoff timeout: %v", err)
	}
	if inst.KickoffRun() != "" || calls != 1 || !strings.Contains(inst.SpawnWarning(), "queued") {
		t.Errorf("queue calls=%d, warning=%q", calls, inst.SpawnWarning())
	}
}

func TestAntigravityKickoffNeverFollowsRestart(t *testing.T) {
	dir := t.TempDir()
	inst := &Instance{ID: "child", Tool: "antigravity", tmuxSession: tmux.NewSession("kickoff", dir), storageSnapshot: &instanceStorageSnapshot{profile: "work", dbPath: filepath.Join(dir, "state.db")}}
	oldRun, oldWait := kickoffRun, launchReadyWait
	t.Cleanup(func() { kickoffRun, launchReadyWait = oldRun, oldWait })
	t.Cleanup(SetQueuedMessageSink(func(string, string, *Instance, string) error {
		t.Fatal("queued into a replacement run")
		return nil
	}, time.Minute))
	for _, next := range []string{"", "replacement"} {
		run := "original"
		kickoffRun = func(*Instance) string { return run }
		launchReadyWait = func(send.AgentReadyChecker, string, time.Duration, send.PromptGates) error {
			run = next
			return errors.New("not ready")
		}
		if err := startMessageSender(inst, "task"); err == nil {
			t.Error("expected a stopped or replaced pane to fail")
		}
		if inst.KickoffHold("original") == "" {
			t.Error("worker allowed stale kickoff")
		}
	}
}

func TestAntigravityKickoffAliasDetector(t *testing.T) {
	_, work := setupAntigravityDataDirEnv(t, `
[tools.customagy]
command = "my-wrapper agy"
compatible_with = "antigravity"
`)
	oldRun, oldWait := kickoffRun, launchReadyWait
	t.Cleanup(func() { kickoffRun, launchReadyWait = oldRun, oldWait })
	for _, alias := range []string{"agy", "customagy"} {
		t.Run(alias, func(t *testing.T) {
			i := NewInstanceWithTool("child", work, alias)
			i.Tool = alias
			run := "original"
			kickoffRun = func(*Instance) string { return run }
			launchReadyWait = func(_ send.AgentReadyChecker, tool string, _ time.Duration, g send.PromptGates) error {
				if tool != "antigravity" || !g.AntigravityComposer {
					t.Errorf("wrong readiness detector %q", tool)
				}
				run = "changed"
				return errors.New("stop after first poll")
			}
			if err := i.sendStartMessage("test"); err == nil || run == "original" {
				t.Fatal("expected a poll and restart refusal")
			}
		})
	}
}
