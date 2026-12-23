package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOriginalR2ReviewUntokenedBootKeepsObservedPermissionCandidate(t *testing.T) {
	for _, event := range []string{"PermissionRequest", "Notification"} {
		t.Run(event, func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			config, err := GetUserConfigPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config, []byte("[health]\nenabled = false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ClearUserConfigCache()
			t.Cleanup(ClearUserConfigCache)

			b.hookEvent(event, now.Add(-3*time.Second))
			candidate, ok := terminalHookTransitionCandidate(b.child.Tool, b.hook)
			if !ok {
				t.Fatal("expected a terminal hook candidate")
			}
			// The daemon already captured the request. The async startup hook
			// reaches the status file before the candidate is emitted.
			b.hookEvent("SessionStart", now.Add(-2*time.Second))
			statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
			b.d.emitHookTransitionCandidates("default", b.byID, statuses, statuses, map[string]hookTransitionCandidate{b.child.ID: candidate})
			b.wantWake(t)
		})
	}
}

func TestOriginalR2ReviewUntokenedBootRechecksVisibleMenuAtSameStatus(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantQuiet(t)
	// The same waiting status now means someone must answer the menu.
	// No transcript or usable terminal hook candidate is available.
	b.pane = SubstateInteractiveMenu
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	if got := b.inboxRecords(t); len(got) != 1 || !got[0].IsUrgent() || *b.sends != 1 {
		t.Errorf("the visible menu at the same waiting status must wake: records=%+v wakes=%d", got, *b.sends)
		delete(b.d.turnBaseline("default"), b.child.ID)
		b.d.recordTerminalTurns("default", b.byID, statuses, nil)
		b.wantWake(t)
	}
}

func TestOriginalR2ReviewUntokenedBootSurvivesEarlierProfileSweep(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	b.boot(t, "waiting", now)
	// After downtime, a different profile runs its sweep before this one.
	// The files are in the shared runtime directory, not the profile store.
	later := now.Add(25 * time.Hour)
	other := NewInstanceWithTool("other-profile", t.TempDir(), "claude")
	b.d.sweepFreshStartTokens(map[string]*Instance{other.ID: other}, later)
	b.d.sweepFreshStartTokens(b.byID, later)
	b.boot(t, "idle", later)
}

func TestOriginalR2ReviewUntokenedRestartRecordsAfterPreparation(t *testing.T) {
	requireTmux(t)
	home := isolatedHomeDir(t)
	setupStubClaudeOnPATH(t, home)
	inst := newClaudeInstanceForDispatch(t, home)
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, home, "[plugins.octopus]\nname = 'octopus'\nsource = 'nyldn/claude-octopus'\n")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	inst.Plugins = []string{"octopus"}
	_, stub := withStubPluginExec(t)
	var preparedAt time.Time
	stub(func(_ string, _ []string) ([]byte, error) {
		preparedAt = time.Now()
		return nil, nil
	})
	if err := inst.Restart(); err != nil {
		t.Fatal(err)
	}
	if preparedAt.IsZero() {
		t.Fatal("plugin preparation did not run")
	}
	spawnedAt, ok := readUntokenedStart(inst.ID, untokenedSpawnSuffix)
	if !ok || spawnedAt.Before(preparedAt) {
		t.Fatalf("spawn record = %v, plugin preparation reached at %v", spawnedAt, preparedAt)
	}
}
