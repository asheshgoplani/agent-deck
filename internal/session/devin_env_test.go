package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Devin launch builders carry the shared AGENTDECK_* session env like the
// other built-ins (#3455): the fresh launch, a custom passthrough command and
// the resume-with-id line each run under bash with a probe standing in for
// devin, and the probe reads the env it was started with.
func TestDevinLaunchCommandsGetAgentDeckEnv(t *testing.T) {
	writeToolsEnvConfig(t, "")
	for name, build := range map[string]func(i *Instance, probe string) string{
		"fresh":       func(i *Instance, _ string) string { return i.buildDevinCommand("devin") },
		"passthrough": func(i *Instance, probe string) string { return i.buildDevinCommand(probe) },
		"resume": func(i *Instance, _ string) string {
			return i.buildDevinResumeCommand("luminous-macaroni")
		},
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "env.out")
			probe := envProbeScript(t, out)
			bin := t.TempDir()
			if err := os.Symlink(probe, filepath.Join(bin, "devin")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			inst := NewInstanceWithTool("devin-env", t.TempDir(), "devin")
			inst.ID = "inst-devin-" + name
			cmd := build(inst, probe)
			runLaunchCommand(t, cmd)

			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("%s: devin never ran: %v\ncmd=%s", name, err, cmd)
			}
			for _, want := range []string{
				"AGENTDECK_INSTANCE_ID=" + inst.ID + "\n",
				"AGENTDECK_PROFILE=" + sessionProfileEnvValue() + "\n",
				"AGENTDECK_TOOL=devin\n",
				"AGENTDECK_TITLE=devin-env\n",
			} {
				if !strings.Contains(string(got), want) {
					t.Errorf("%s process env lacks %q; got:\n%s\ncmd=%s", name, strings.TrimSpace(want), got, cmd)
				}
			}
		})
	}
}
