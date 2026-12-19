package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The conductor instructions files tell the agent where it lives and where
// its inbox is. Those paths must be the ones this deck actually uses, not a
// hard-coded ~/.agent-deck that only a classic install has.

const templateDirsConductor = "dirs-alpha"

// installConductorInstructions writes the shared and per-name instructions
// files for agent and returns their contents.
func installConductorInstructions(t *testing.T, agent string) (shared, perName string) {
	t.Helper()
	if err := InstallSharedConductorInstructions(agent, ""); err != nil {
		t.Fatalf("InstallSharedConductorInstructions: %v", err)
	}
	if err := SetupConductorWithAgent(templateDirsConductor, DefaultProfile, agent, true, true, "", "", "", "", nil, ""); err != nil {
		t.Fatalf("SetupConductorWithAgent: %v", err)
	}
	spec, err := GetConductorAgentSpec(agent)
	if err != nil {
		t.Fatal(err)
	}
	base, err := ConductorDir()
	if err != nil {
		t.Fatal(err)
	}
	sharedBytes, err := os.ReadFile(filepath.Join(base, spec.InstructionsFileName))
	if err != nil {
		t.Fatal(err)
	}
	perNameBytes, err := os.ReadFile(filepath.Join(base, templateDirsConductor, spec.InstructionsFileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(sharedBytes), string(perNameBytes)
}

func assertTemplateNamesDirs(t *testing.T, shared, perName, conductorDir, inboxDir string) {
	t.Helper()
	if want := "`" + inboxDir + "/<your-id>.jsonl`"; !strings.Contains(shared, want) {
		t.Errorf("shared instructions do not name the active inbox dir %s", want)
	}
	if want := "You live in `" + conductorDir + "/" + templateDirsConductor + "/`"; !strings.Contains(perName, want) {
		t.Errorf("per-name instructions do not say %q", want)
	}
	for label, content := range map[string]string{"shared": shared, "per-name": perName} {
		if strings.Contains(content, "~/.agent-deck") {
			t.Errorf("%s instructions still name ~/.agent-deck although this deck lives elsewhere", label)
		}
	}
}

// An absolute XDG_DATA_HOME outside HOME is named as is.
func TestConductorInstructions_NameXDGDataDir(t *testing.T) {
	for _, agent := range []string{ConductorAgentClaude, ConductorAgentCodex, ConductorAgentHermes} {
		t.Run(agent, func(t *testing.T) {
			_, _, xdgData := setupSessionXDGPathEnv(t)
			shared, perName := installConductorInstructions(t, agent)
			deck := filepath.Join(xdgData, "agent-deck")
			assertTemplateNamesDirs(t, shared, perName, filepath.Join(deck, "conductor"), filepath.Join(deck, "inboxes"))
		})
	}
}

// The default XDG data dir under HOME is abbreviated to ~/.
func TestConductorInstructions_NameDefaultXDGDirUnderHome(t *testing.T) {
	setupSessionXDGPathEnv(t)
	t.Setenv("XDG_DATA_HOME", "")
	shared, perName := installConductorInstructions(t, ConductorAgentClaude)
	assertTemplateNamesDirs(t, shared, perName, "~/.local/share/agent-deck/conductor", "~/.local/share/agent-deck/inboxes")
}

// A classic ~/.agent-deck install renders byte-for-byte what it always did,
// so its files are current and need no migration.
func TestConductorInstructions_ClassicInstallUnchanged(t *testing.T) {
	for _, agent := range []string{ConductorAgentClaude, ConductorAgentCodex, ConductorAgentHermes} {
		t.Run(agent, func(t *testing.T) {
			home, _, _ := setupSessionXDGPathEnv(t)
			t.Setenv("XDG_DATA_HOME", "")
			for _, d := range []string{"conductor", "inboxes"} {
				if err := os.MkdirAll(filepath.Join(home, ".agent-deck", d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			shared, perName := installConductorInstructions(t, agent)
			spec, err := GetConductorAgentSpec(agent)
			if err != nil {
				t.Fatal(err)
			}
			if want := renderConductorInstructionsTemplate(conductorSharedClaudeMDTemplate, "", DefaultProfile, spec); shared != want {
				t.Error("classic install shared instructions changed")
			}
			if want := renderConductorInstructionsTemplate(conductorPerNameTemplateFor(agent), templateDirsConductor, DefaultProfile, spec); perName != want {
				t.Error("classic install per-name instructions changed")
			}
			if !strings.Contains(perName, "You live in `~/.agent-deck/conductor/"+templateDirsConductor+"/`") {
				t.Error("classic install per-name instructions no longer name ~/.agent-deck/conductor")
			}
		})
	}
}

// Files an earlier release wrote name ~/.agent-deck whatever the deck dir was.
// An untouched one (the newest prior generation, the oldest one, or the
// current text with the legacy dir) must still be recognised as generated
// and upgraded to the text naming the active dir.
func TestConductorInstructions_LegacyDirGenerationsUpgradeUnderXDG(t *testing.T) {
	spec, err := GetConductorAgentSpec(ConductorAgentClaude)
	if err != nil {
		t.Fatal(err)
	}
	perNameTemplate := conductorPerNameTemplateFor(ConductorAgentClaude)
	sharedGens := renderConductorInstructionsGenerations(conductorSharedClaudeMDTemplate, "", DefaultProfile, spec)
	perNameGens := renderConductorInstructionsGenerations(perNameTemplate, templateDirsConductor, DefaultProfile, spec)
	cases := map[string][2]string{
		"current": {
			renderConductorInstructionsTemplate(conductorSharedClaudeMDTemplate, "", DefaultProfile, spec),
			renderConductorInstructionsTemplate(perNameTemplate, templateDirsConductor, DefaultProfile, spec),
		},
		"newest_prior": {sharedGens[0], perNameGens[0]},
		"oldest":       {sharedGens[len(sharedGens)-1], perNameGens[len(perNameGens)-1]},
	}
	for label, old := range cases {
		t.Run(label, func(t *testing.T) {
			_, _, xdgData := setupSessionXDGPathEnv(t)
			base, err := ConductorDir()
			if err != nil {
				t.Fatal(err)
			}
			nameDir := filepath.Join(base, templateDirsConductor)
			if err := os.MkdirAll(nameDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(old[0]+old[1], "~/.agent-deck") {
				t.Fatal("fixture generation does not name the legacy dir")
			}
			if err := os.WriteFile(filepath.Join(base, spec.InstructionsFileName), []byte(old[0]), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nameDir, spec.InstructionsFileName), []byte(old[1]), 0o644); err != nil {
				t.Fatal(err)
			}
			shared, perName := installConductorInstructions(t, ConductorAgentClaude)
			deck := filepath.Join(xdgData, "agent-deck")
			assertTemplateNamesDirs(t, shared, perName, filepath.Join(deck, "conductor"), filepath.Join(deck, "inboxes"))
		})
	}
}
