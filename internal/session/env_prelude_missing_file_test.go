package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A missing env file (ignore_missing_env_files, the default) used to become
// `[ -f FILE ] && source FILE` inside the && chain of the env prelude, so it
// stopped the chain: every later layer (env files, group / tool / conductor
// inline env, the TELEGRAM_* and CLAUDE_JOB_DIR unsets, the identity export)
// was skipped and the agent started without them. Each env file is now
// skipped on its own with a one-line warning.

func envPreludeRun(t *testing.T, script string) (stdout, stderr string) {
	t.Helper()
	c := exec.Command("bash", "-c", script)
	c.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"),
		"TELEGRAM_STATE_DIR=/inherited/telegram", "CLAUDE_JOB_DIR=/inherited/job"}
	var o, e strings.Builder
	c.Stdout, c.Stderr = &o, &e
	if err := c.Run(); err != nil {
		t.Fatalf("run: %v\nstdout: %s\nstderr: %s\nscript: %s", err, o.String(), e.String(), script)
	}
	return o.String(), e.String()
}

func TestEnvPrelude_MissingEnvFileKeepsLaterLayers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	missing := filepath.Join(dir, "does-not-exist.env")
	present := filepath.Join(dir, "present.env")
	if err := os.WriteFile(present, []byte("export FROM_FILE=file-ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(dir, "second.env")
	if err := os.WriteFile(second, []byte("export FROM_SECOND=second-ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	toolMissing := filepath.Join(dir, "tool-missing.env")
	cfg := &UserConfig{
		MCPs:   map[string]MCPDef{},
		Shell:  ShellSettings{EnvFiles: []string{missing, second, present}},
		Claude: ClaudeSettings{EnvFile: toolMissing},
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "group-ok"}}},
		},
	}
	defer resetUserConfigCache(t, cfg)()

	inst := &Instance{ID: "envchain-inst", Title: "envchain", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir()}
	prefix := inst.buildEnvSourceCommand()
	out, errOut := envPreludeRun(t, prefix+`printf '%s|%s|%s|%s|%s' "$FROM_SECOND" "$FROM_FILE" "$GROUP_KEY" "${TELEGRAM_STATE_DIR-unset}" "${CLAUDE_JOB_DIR-unset}"`)
	if want := "second-ok|file-ok|group-ok|unset|unset"; out != want {
		t.Fatalf("later env layers not applied after a missing env file:\ngot  %q\nwant %q\nstderr: %s\nprefix: %s", out, want, errOut, prefix)
	}
	if n := strings.Count(errOut, "env file not found, skipped: "+missing); n != 1 {
		t.Errorf("want one warning line naming the missing shell env file, got %d:\n%s", n, errOut)
	}
	// The tool env_file is already reported by the spawn-time probe; it must
	// not warn twice.
	if n := strings.Count(errOut, toolMissing); n != 1 {
		t.Errorf("want the missing tool env_file named exactly once, got %d:\n%s", n, errOut)
	}
	if strings.Contains(errOut, "second.env") {
		t.Errorf("an env file that exists must not be reported as missing:\n%s", errOut)
	}
}

// The full Claude launch command: with a missing env file the agent still
// gets every layer, including the identity export and the AGENTDECK_*
// variables that follow the prelude.
func TestEnvPrelude_MissingEnvFileClaudeLaunchGetsEveryLayer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &UserConfig{
		MCPs:  map[string]MCPDef{},
		Shell: ShellSettings{EnvFiles: []string{filepath.Join(t.TempDir(), "gone.env")}},
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "group-ok"}}},
		},
	}
	defer resetUserConfigCache(t, cfg)()

	stubDir := t.TempDir()
	stub := "#!/bin/sh\nprintf '[%s|%s|%s]' \"$GROUP_KEY\" \"$AGENTDECK_INSTANCE_ID\" \"${TELEGRAM_STATE_DIR-unset}\"\n"
	if err := os.WriteFile(filepath.Join(stubDir, "claude"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	inst := &Instance{ID: "envchain-claude", Title: "c", Tool: "claude", GroupPath: "work",
		ProjectPath: t.TempDir(), Command: "claude --model opus"}
	cmd := inst.buildClaudeCommand(inst.Command)
	out, errOut := envPreludeRun(t, cmd)
	if want := "[group-ok|envchain-claude|unset]"; !strings.Contains(out, want) {
		t.Fatalf("claude launch with a missing env file:\ngot  %q\nwant it to contain %q\nstderr: %s\ncmd: %s", out, want, errOut, cmd)
	}
}

// ignore_missing_env_files = false keeps its documented meaning: a missing
// env file is an error.
func TestEnvPrelude_StrictMissingEnvFileStillErrors(t *testing.T) {
	strict := false
	missing := filepath.Join(t.TempDir(), "gone.env")
	cmd := buildSourceCmd(missing, strict)
	if err := exec.Command("bash", "-c", cmd).Run(); err == nil {
		t.Fatalf("strict mode: sourcing a missing env file must fail: %s", cmd)
	}
}

// A file that exists keeps its exit status, as before the fix: an env file
// or init_script that fails still stops the chain, so a setup step meant to
// gate the launch still does. Only a missing file is skipped.
func TestEnvPrelude_FailingEnvFileStillStopsChain(t *testing.T) {
	dir := t.TempDir()
	failing := filepath.Join(dir, "failing.sh")
	if err := os.WriteFile(failing, []byte("export BEFORE=1\nfalse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := buildSourceCmd(failing, true) + ` && echo LAUNCHED`
	out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
	if err == nil || strings.Contains(string(out), "LAUNCHED") {
		t.Fatalf("a failing env file / init_script must still stop the chain: err=%v out=%q", err, out)
	}
	if strings.Contains(string(out), "not found") {
		t.Fatalf("an existing file must not be reported as missing: %q", out)
	}
}
