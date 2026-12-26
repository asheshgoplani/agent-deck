package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAntigravityHandoffPreview(t *testing.T) {
	cfg, claude := seededCrossHarnessExecutorSource(t)
	home := os.Getenv("HOME")
	codexHome := filepath.Join(home, "codex")
	t.Setenv("CODEX_HOME", codexHome)
	const sid = "33333333-4444-5555-6666-777777777777"
	for path, seed := range map[string]string{
		filepath.Join(codexHome, "sessions", "2026", "09", "10", "rollout-20260910-"+sid+".jsonl"): `{"type":"session_meta","payload":{"id":"` + sid + `"}}` + "\n" + `{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"seed context"}]}}`,
		filepath.Join(home, ".pi", "agent-deck", "pi-instance", "session.jsonl"):                   `{"type":"session","version":3,"id":"pi-exact"}` + "\n" + `{"type":"message","message":{"role":"user","content":"seed context"}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []*Instance{
		claude,
		{Tool: "codex", ProjectPath: claude.ProjectPath, CodexSessionID: sid},
		{ID: "pi-instance", Tool: "pi", ProjectPath: claude.ProjectPath},
	} {
		for _, target := range []string{"agy", "antigravity"} {
			p := PreviewSwitch(cfg, source, SwitchPreviewTarget{Harness: target})
			if p.Refusal != nil || p.Execution != ExecutionHandoffOnly || p.Capability != CapabilityTranscriptTail || p.TargetHarness != "antigravity" || p.TargetAccountStat != AccountStatusUnknown || p.LaunchPlan != nil {
				t.Errorf("unexpected %s to %s preview: %+v refusal=%v", source.Tool, target, p, p.Refusal)
			}
		}
	}
	for _, tc := range []struct {
		snapshot SwitchSourceSnapshot
		code     string
	}{
		{SwitchSourceSnapshot{IsConductor: true}, "managed-conductor"},
		{SwitchSourceSnapshot{HasChildren: true}, "dependent-children"},
		{SwitchSourceSnapshot{WatcherBridgeTarget: true}, "watcher-bridge-target"},
		{SwitchSourceSnapshot{ManagementUnknown: true}, "management-unknown"},
	} {
		p := PreviewSwitchWithMaxBytesAndSnapshot(cfg, claude, SwitchPreviewTarget{Harness: "agy"}, 100, &tc.snapshot)
		if p.Refusal == nil || p.Refusal.Code != tc.code {
			t.Errorf("expected %s refusal, got %v", tc.code, p.Refusal)
		}
	}
	if p := PreviewSwitch(cfg, &Instance{Tool: "antigravity"}, SwitchPreviewTarget{Harness: "claude"}); p.Capability != CapabilityUnsupported {
		t.Fatal("Antigravity has no exact native source exporter")
	}
	claude.ClaudeSessionID = "missing"
	if p := PreviewSwitch(cfg, claude, SwitchPreviewTarget{Harness: "agy"}); p.Refusal == nil || p.Refusal.Code != "handoff-unavailable" {
		t.Fatalf("absent artifact did not block handoff: %v", p.Refusal)
	}
}
