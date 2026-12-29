package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestSessionSwitchAntigravityCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("AGENTDECK_HOME", filepath.Join(home, ".agent-deck"))
	t.Setenv("AGENTDECK_INSTANCE_ID", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// LookPath can find this file. --no-start must never execute it.
	if err := os.WriteFile(filepath.Join(bin, "agy"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := session.SaveUserConfig(&session.UserConfig{}); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	cfg, err := session.LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}

	const profile = "default"
	storage, _, _, err := loadSessionData(profile)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	source := session.NewInstanceWithGroupAndTool("agy-cli-source", project, "", "claude")
	source.ClaudeSessionID = "11111111-2222-3333-4444-555555555555"
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects",
		session.ConvertToClaudeDirName(project), source.ClaudeSessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"sessionId":"` + source.ClaudeSessionID + `","type":"user","message":{"role":"user","content":"CLI handoff"}}`
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := storage.InsertSessionAndVerify(source, nil); err != nil {
		t.Fatal(err)
	}
	plan, err := session.BuildFreshTargetLaunchPlanForInstance(cfg, source,
		session.SwitchPreviewTarget{Harness: "antigravity"}, session.DefaultHandoffMaxChars)
	if err != nil {
		t.Fatal(err)
	}
	store := session.StorageCrossHarnessTargetStore{Storage: storage}
	handleSessionSwitchPreview(profile, []string{source.ID, "--to-harness", "antigravity", "--json"})
	if target, err := store.LoadTarget(plan.Target.InstanceID); err != nil || target != nil {
		t.Fatalf("preview created a target: target=%v err=%v", target, err)
	}

	handleSessionSwitch(profile, []string{
		source.ID, "--to-harness", "antigravity", "--confirm-context-loss", "--no-start", "--json",
	})
	target, err := store.LoadTarget(plan.Target.InstanceID)
	if err != nil || target == nil || target.Tool != "antigravity" ||
		target.Supersedes != source.ID || target.ArchivedAt.IsZero() ||
		target.AntigravitySessionID != "" {
		t.Fatalf("switch did not create a pending fresh Antigravity target: target=%v err=%v", target, err)
	}
	current, err := store.LoadTarget(source.ID)
	if err != nil || current == nil || !current.ArchivedAt.IsZero() || current.SupersededBy != "" {
		t.Fatalf("pending switch changed the source: source=%v err=%v", current, err)
	}
}
