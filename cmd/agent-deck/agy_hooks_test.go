package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestAgyNativeHooks(t *testing.T) {
	home := setupHooksHelpTest(t)
	t.Setenv("AGENTDECK_PROFILE", cliTestProfile)
	inst := session.NewInstanceWithTool("agy", home, "antigravity")
	inst.AntigravitySessionID = "conv-id"
	seedCwdSyncInstance(t, cliTestProfile, inst)
	t.Setenv("AGENTDECK_INSTANCE_ID", inst.ID)
	t.Setenv("AGENTDECK_TOOL", "antigravity")
	if err := session.CommitToInbox(inst.ID, session.TransitionNotificationEvent{ChildSessionID: "kid", ChildTitle: "kid", ToStatus: "waiting", Tier: session.TurnTierInfo, Text: "inbox result", TargetKind: "parent", Profile: cliTestProfile}); err != nil {
		t.Fatal(err)
	}
	send := func(payload string) string { return captureStdout(t, func() { runHookHandlerWith(t, payload) }) }
	prompt := `{"hookEventName":"PreInvocation","conversationId":"conv-id","rootConversationId":"conv-id","invocationNum":0}`
	for _, bad := range []string{strings.ReplaceAll(prompt, "conv-id", "other"), strings.Replace(prompt, "0", "1", 1), strings.Replace(prompt, `,"invocationNum":0`, "", 1)} {
		if got := send(bad); got != "" {
			t.Errorf("unexpected context: %q", got)
		}
	}
	out := send(prompt)
	var result struct {
		InjectSteps []struct {
			SystemMessage struct{ SystemMessage string }
		}
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.InjectSteps) != 1 || !strings.Contains(result.InjectSteps[0].SystemMessage.SystemMessage, "inbox") || strings.Contains(out, "additionalContext") {
		t.Errorf("missing agy context: %q", out)
	}
	if !session.InboxHasPending(inst.ID) {
		t.Fatal("hook cannot acknowledge delivery")
	}
	check := func(want string) {
		raw, err := os.ReadFile(filepath.Join(getHooksDir(), inst.ID+".json"))
		var status hookStatusFile
		if err != nil || json.Unmarshal(raw, &status) != nil || status.Status != want || status.SessionID != "conv-id" {
			t.Errorf("hook status %s: %s (%v)", want, raw, err)
		}
	}
	check("running")
	stop := `{"hookEventName":"Stop","conversationId":"conv-id","rootConversationId":"conv-id","continuationActive":false,"fullyIdle":true,"terminationReason":"NO_TOOL_CALL","error":"","executionNum":0}`
	if got := send(stop); !strings.Contains(got, `"decision":"continue"`) {
		t.Errorf("missing pending inbox reminder: %q", got)
	}
	// A continuation is still part of the original turn. Emitting a
	// waiting edge here would let a parent read an unfinished reply.
	check("running")
	for _, change := range [][2]string{
		{`"continuationActive":false`, `"continuationActive":true`},
		{`"fullyIdle":true`, `"fullyIdle":false`},
		{`"terminationReason":"NO_TOOL_CALL"`, `"terminationReason":"CANCELLED"`},
		{`"error":""`, `"error":"failed"`},
		{`"executionNum":0`, `"executionNum":1`},
		{`"rootConversationId":"conv-id"`, `"rootConversationId":"parent"`},
		{`"executionNum":0`, `"other":0`},
	} {
		if got := send(strings.Replace(stop, change[0], change[1], 1)); got != "" {
			t.Errorf("%s unexpectedly continued: %s", change[1], got)
		}
	}
	check("waiting")
}

func TestAgyNativeHookInstall(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"existing":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install", "install", "uninstall"} {
		_, stderr, code := runAgentDeckEnv(t, home, "", nil, "hooks", action+"-agy")
		if code != 0 {
			t.Fatalf("%s: %s", action, stderr)
		}
		data, err := os.ReadFile(path)
		var groups map[string]map[string][]map[string]any
		if err != nil || json.Unmarshal(data, &groups) != nil || groups["existing"] == nil {
			t.Fatalf("unrelated group lost: %s", data)
		}
		if action == "uninstall" {
			if len(groups) != 1 {
				t.Fatalf("hooks remain: %s", data)
			}
			continue
		}
		for _, event := range []string{"PreInvocation", "Stop", "SessionStart"} {
			entries := groups["agent-deck"][event]
			if len(entries) != 1 || !strings.Contains(entries[0]["command"].(string), "hook-handler") {
				t.Fatalf("bad hooks: %s", data)
			}
		}
	}
}

func TestAgyNativeInstallRefusesConflict(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{`{"agent-deck":{"Stop":[]}}`, `null`, `{`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		for _, arg := range []string{"install-agy", "uninstall-agy"} {
			if _, _, code := runAgentDeckEnv(t, home, "", nil, "hooks", arg); code == 0 {
				t.Errorf("%s unexpectedly accepted %q", arg, data)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != data {
				t.Fatalf("config changed: %q, %v", raw, err)
			}
		}
	}
}

func TestAgyNativeInstallMove(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install-agy", "uninstall-agy"} {
		group := map[string][]map[string]any{}
		for _, event := range []string{"SessionStart", "PreInvocation", "Stop"} {
			group[event] = []map[string]any{{"type": "command", "command": "'/old bin/agent-deck' hook-handler", "timeout": 10}}
		}
		raw, err := json.Marshal(map[string]any{"agent-deck": group, "other": map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, stderr, code := runAgentDeckEnv(t, home, "", nil, "hooks", action); code != 0 {
			t.Errorf("failed %s after a move: %s", action, stderr)
		}
		if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "old bin") || !strings.Contains(string(data), "other") {
			t.Errorf("failed move: %s", data)
		}
	}
}

func TestAgyNativeManagedHookRefused(t *testing.T) {
	home := setupHooksHelpTest(t)
	t.Setenv("AGENTDECK_PROFILE", cliTestProfile)
	inst := session.NewInstanceWithTool("managed", home, "antigravity")
	inst.AntigravitySessionID = "conv-id"
	inst.IsConductor = true
	seedCwdSyncInstance(t, cliTestProfile, inst)
	t.Setenv("AGENTDECK_INSTANCE_ID", inst.ID)
	runHookHandlerWith(t, `{"hookEventName":"SessionStart","conversationId":"conv-id","rootConversationId":"conv-id"}`)
	if _, err := os.Stat(filepath.Join(getHooksDir(), inst.ID+".json")); !os.IsNotExist(err) {
		t.Errorf("managed hook accepted: %v", err)
	}
}

func TestAgyNativeExplicitDisplay(t *testing.T) {
	home := setupHooksHelpTest(t)
	t.Setenv("AGENTDECK_PROFILE", cliTestProfile)
	for name, dir := range map[string]string{"XDG_CONFIG_HOME": ".config", "XDG_DATA_HOME": ".local/share", "XDG_STATE_HOME": ".local/state"} {
		t.Setenv(name, filepath.Join(home, dir))
	}
	inst := session.NewInstanceWithTool("display", home, "antigravity")
	inst.AntigravitySessionID = "conv-id"
	seedCwdSyncInstance(t, cliTestProfile, inst)
	path := filepath.Join(home, "brain", "conv-id", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"source":"MODEL","step_index":7,"type":"PLANNER_RESPONSE","status":"DONE","content":"explicit reply"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runAgentDeckEnv(t, home, "", []string{"ANTIGRAVITY_DATA_DIR=" + home}, "session", "output", inst.ID, "--agy-transcript", "--json")
	if code != 0 || !strings.Contains(out, "explicit reply") {
		t.Fatalf("display CLI: %s (%d %s)", out, code, stderr)
	}
}
