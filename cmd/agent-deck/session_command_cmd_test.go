package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/slashcmd"
)

func TestDefaultModelGuard_FailsWhenTheSavedDefaultChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(`{"model":"claude-opus-4-8","theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readDefaultModel(dir)
	if err := os.WriteFile(path, []byte(`{"model":"claude-opus-5-5","theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := slashcmd.Result{OK: true, Command: "/model claude-opus-5-5"}
	guardDefaultModel(&res, dir, before, "claude-opus-5-5")
	if res.OK || res.Code != "default_changed" {
		t.Fatalf("a changed default must fail the command, got %+v", res)
	}
	if len(res.Evidence) == 0 || res.Evidence[len(res.Evidence)-1] != `settings.json "model": "claude-opus-4-8" -> "claude-opus-5-5" (`+path+`)` {
		t.Fatalf("evidence must name the file, key and both values: %v", res.Evidence)
	}
	if strings.Contains(strings.ToLower(res.Error), "restore") {
		t.Fatalf("the error must never ask to restore a value: %q", res.Error)
	}
}

func TestDefaultModelGuard_UnchangedOrMissingPasses(t *testing.T) {
	dir := t.TempDir()
	res := slashcmd.Result{OK: true}
	guardDefaultModel(&res, dir, readDefaultModel(dir), "haiku") // no settings.json at all
	if !res.OK {
		t.Fatalf("missing settings must not fail: %+v", res)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"claude-opus-4-8"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readDefaultModel(dir)
	guardDefaultModel(&res, dir, before, "haiku")
	if !res.OK || res.Evidence[len(res.Evidence)-1] != `settings.json "model" unchanged ("claude-opus-4-8")` {
		t.Fatalf("unchanged default must pass and say so: %+v", res)
	}
}

// Review 2736 item 3: a change of the saved default to something other than
// the requested model was made elsewhere (another session sharing the config
// dir); it does not fail the switch.
func TestDefaultModelGuard_ChangeToAnotherModelIsNotOurs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(`{"model":"claude-opus-4-8"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readDefaultModel(dir)
	if err := os.WriteFile(path, []byte(`{"model":"claude-sonnet-5-5"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := slashcmd.Result{OK: true, Command: "/model haiku", After: "Haiku 5.5"}
	guardDefaultModel(&res, dir, before, "haiku")
	if !res.OK || res.Code != "" {
		t.Fatalf("a change to another model is not ours, got %+v", res)
	}
	if len(res.Evidence) == 0 || !strings.Contains(res.Evidence[len(res.Evidence)-1], "changed elsewhere") {
		t.Fatalf("the change must be noted: %v", res.Evidence)
	}
	// An alias request that saved its resolved id is ours.
	if err := os.WriteFile(path, []byte(`{"model":"claude-haiku-5-5"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res = slashcmd.Result{OK: true, Command: "/model haiku", After: "Haiku 5.5"}
	guardDefaultModel(&res, dir, before, "haiku")
	if res.OK || res.Code != "default_changed" {
		t.Fatalf("the switch saving the requested model must fail, got %+v", res)
	}
}

// Low: a half-written settings.json is read once more.
func TestReadDefaultModel_RetriesAHalfWrittenFile(t *testing.T) {
	reads := 0
	settingsReadFile = func(string) ([]byte, error) {
		reads++
		if reads == 1 {
			return []byte(`{"model":"claude-op`), nil
		}
		return []byte(`{"model":"claude-opus-4-8"}`), nil
	}
	t.Cleanup(func() { settingsReadFile = os.ReadFile })
	if got := readDefaultModel(t.TempDir()); !got.found || got.value != "claude-opus-4-8" || reads != 2 {
		t.Fatalf("readDefaultModel = %+v after %d reads, want the second read", got, reads)
	}
}

func TestPersistSwitchedModel_RefusesOddNamesAndSurvivesRestart(t *testing.T) {
	e := newDeliveryEnv(t)
	// Wrap the fake claude binary to log each argv element one-per-line so we
	// prove quoting preserved provider IDs (including ':'/'/'/'@' and ARNs) as
	// a single argument without shell splitting or expansion.
	argvLog := filepath.Join(e.root, "claude-argv.log")
	claudeBin := filepath.Join(e.root, "fakebin", "claude")
	origScript, err := os.ReadFile(claudeBin)
	if err != nil {
		t.Fatal(err)
	}
	loggedScript := "#!/bin/sh\nfor a in \"$@\"; do printf 'ARG:%s\\n' \"$a\"; done >> " + argvLog + "\n" + strings.TrimPrefix(string(origScript), "#!/bin/sh\n")
	writeFile(t, claudeBin, loggedScript, 0o700)

	f := e.startFake("model-restart", "idle", "")
	e.mustRun("session", "stop", f.id)

	// Point loadSessionData at e's isolated HOME/XDG so persistSwitchedModel
	// operates on the exact profile that `session restart` reads.
	t.Setenv("HOME", e.root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(e.root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(e.root, "data"))

	// Odd-bracket, multi-word, default, and leading-'-' tokens must never be persisted for restart.
	for _, odd := range []string{
		"opus(x)", "opus fable", "default junk", "default[1m]", "Haiku 5.5",
		"-opus", "--dangerously-skip-permissions",
		"-arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-6-v1:0",
		"anthropic/claude-opus-4-6(x)",
	} {
		res := slashcmd.Result{OK: true, Command: "/model " + odd}
		persistSwitchedModel(deliveryE2EProfile, f.id, odd, &res)
		if !strings.Contains(strings.Join(res.Evidence, " "), "model not stored for restart") {
			t.Fatalf("persistSwitchedModel(%q) must refuse to store odd/dash name, got steps=%v evidence=%v", odd, res.Steps, res.Evidence)
		}
	}

	// Restarting after refused odd/dash names must NOT pass any --model flag.
	_ = os.WriteFile(argvLog, nil, 0o600)
	e.mustRun("session", "restart", "--if-stopped", "--json", f.id)
	argsBytes, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argsBytes), "ARG:--model\n") {
		t.Fatalf("restart must not pass --model after refused names, got argv:\n%s", string(argsBytes))
	}
	e.mustRun("session", "stop", f.id)

	// A valid Claude --model alias is stored and passed to `claude --model opus` on restart.
	res := slashcmd.Result{OK: true, Command: "/model opus"}
	persistSwitchedModel(deliveryE2EProfile, f.id, "opus", &res)
	if !strings.Contains(strings.Join(res.Steps, " "), "stored opus as the session's model") {
		t.Fatalf("persistSwitchedModel(opus) did not store model: steps=%v evidence=%v", res.Steps, res.Evidence)
	}
	_ = os.WriteFile(argvLog, nil, 0o600)
	e.mustRun("session", "restart", "--if-stopped", "--json", f.id)
	argsBytes, err = os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argsBytes), "ARG:--model\nARG:opus\n") {
		t.Fatalf("restart after persisting opus must pass --model opus, got argv:\n%s", string(argsBytes))
	}
	e.mustRun("session", "stop", f.id)

	// Custom and provider model IDs (plain custom names, Bedrock, OpenRouter,
	// Vertex, ARN) are stored and shell-quoted cleanly as a single argv token
	// after --model on restart.
	arn := "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-4-6-v1:0"
	for _, providerID := range []string{
		"kimi-k2",
		"deepseek-chat",
		"qwen3-coder",
		"claude-opus-4-6-v1",
		"us.anthropic.claude-opus-4-6-v1:0",
		"anthropic.claude-sonnet-4-5-20250929-v1:0",
		"anthropic/claude-opus-4-6",
		"claude-opus-4-6@20250514",
		arn,
	} {
		res = slashcmd.Result{OK: true, Command: "/model " + providerID}
		persistSwitchedModel(deliveryE2EProfile, f.id, providerID, &res)
		if !strings.Contains(strings.Join(res.Steps, " "), "stored "+providerID+" as the session's model") {
			t.Fatalf("persistSwitchedModel(%q) did not store provider ID: steps=%v evidence=%v", providerID, res.Steps, res.Evidence)
		}
	}
	// Verify the last stored ARN travels quoted intact as a single argv element on restart.
	_ = os.WriteFile(argvLog, nil, 0o600)
	e.mustRun("session", "restart", "--if-stopped", "--json", f.id)
	argsBytes, err = os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argsBytes), "ARG:--model\nARG:"+arn+"\n") {
		t.Fatalf("restart after persisting ARN must pass quoted single token, got argv:\n%s", string(argsBytes))
	}
	e.mustRun("session", "stop", f.id)

	// "default" clears the stored model so restart omits --model.
	res = slashcmd.Result{OK: true, Command: "/model default"}
	persistSwitchedModel(deliveryE2EProfile, f.id, "default", &res)
	_ = os.WriteFile(argvLog, nil, 0o600)
	e.mustRun("session", "restart", "--if-stopped", "--json", f.id)
	argsBytes, err = os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argsBytes), "ARG:--model\n") {
		t.Fatalf("restart after persisting default must omit --model, got argv:\n%s", string(argsBytes))
	}
}
