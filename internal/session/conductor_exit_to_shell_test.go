package session

import (
	"os"
	"strings"
	"testing"
)

// A conductor's pane ends with its agent: neither the config nor the session's
// own setting leaves a shell in it. Every other session keeps the setting.
func TestExitToShell_DoesNotApplyToConductors(t *testing.T) {
	kinds := []struct {
		name      string
		mark      func(*Instance)
		wantShell bool
	}{
		{"flagged", func(i *Instance) { i.IsConductor = true }, false},
		{"flagged and renamed", func(i *Instance) { i.IsConductor, i.ConductorName = true, "ops" }, false},
		{"old record with only the title", func(i *Instance) { i.Title = "conductor-ops" }, false},
		{"decorated title", func(i *Instance) { i.Title = "🎙 conductor-ops" }, false},
		{"worker of a conductor", func(i *Instance) { i.ParentSessionID = "conductor-id" }, true},
		{"worker that mentions one", func(i *Instance) { i.Title = "about conductor-ops" }, true},
	}
	for _, kind := range kinds {
		for _, tool := range []string{"claude", "codex", "pi", "hermes"} {
			for _, from := range []string{"config", "session"} {
				t.Run(kind.name+"/"+tool+"/"+from, func(t *testing.T) {
					exitToShellTestEnv(t)
					inst := NewInstanceWithTool("some-session", t.TempDir(), tool)
					kind.mark(inst)
					if from == "session" {
						inst.ExitToShell = boolPtr(true)
					} else {
						writeUserConfigForTest(t, os.Getenv("HOME"), "[shell]\nexit_to_shell = true\n")
					}

					got, _, err := inst.prepareCommand("exec " + tool)
					if err != nil {
						t.Fatal(err)
					}
					if hasShell := strings.Contains(got, exitToShellSuffix); hasShell != kind.wantShell {
						t.Errorf("shell after the agent = %v, want %v:\n%s", hasShell, kind.wantShell, got)
					}
					if !kind.wantShell && !strings.Contains(got, "exec "+tool) {
						t.Errorf("the agent's launcher changed:\n%s", got)
					}
				})
			}
		}
	}
}
