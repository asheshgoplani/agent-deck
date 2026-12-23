package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// [launch] codex_identity_append: a local Codex session must not carry the
// identity_append_file text or its per-session instruction files' text on
// its command line (/proc/<pid>/cmdline, ps). The inline
// developer_instructions keeps the identity block and points at the 0600
// identity file, which holds the full text.

const (
	codexPointerAppendMarker = "APPEND-SECRET-7f3a"
	codexPointerRoleMarker   = "ROLE-SECRET-91c2"
)

// codexPointerSetup writes an identity_append_file and one instruction file,
// each carrying a marker, and a config.toml with the given extra [launch]
// lines. It returns the codex instance (local) with the instruction file set.
func codexPointerSetup(t *testing.T, launchExtra string) (home string, inst *Instance) {
	t.Helper()
	home = identityTestEnv(t)
	t.Setenv("CODEX_HOME", "")
	require.NoError(t, os.WriteFile(filepath.Join(home, "owner-rules.md"), []byte("Owner rule "+codexPointerAppendMarker+"\n"), 0o600))
	role := writeInstructions(t, t.TempDir(), "role.md", "Role "+codexPointerRoleMarker+"\n")
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/owner-rules.md\"\n"+launchExtra)
	inst = identityTestInstance("codex")
	inst.InstructionsFiles = []string{role}
	return home, inst
}

func codexPointerIdentityFile(t *testing.T, inst *Instance) string {
	t.Helper()
	file, err := inst.IdentityFilePath()
	require.NoError(t, err)
	return file
}

func TestCodexIdentityAppend_PointerKeepsTextOffArgv(t *testing.T) {
	for name, extra := range map[string]string{
		"default (unset)":    "",
		"pointer":            "codex_identity_append = \"pointer\"\n",
		"pointer mixed case": "codex_identity_append = \" Pointer \"\n",
		"unknown value":      "codex_identity_append = \"bogus\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			home, inst := codexPointerSetup(t, extra)

			cmd := inst.buildCodexCommand("codex")
			require.NotContains(t, cmd, codexPointerAppendMarker, "identity_append_file text must not be on the codex command line")
			require.NotContains(t, cmd, codexPointerRoleMarker, "instruction-file text must not be on the codex command line")

			value, ok := inst.codexIdentityOverride(filepath.Join(home, ".codex"), inst.ProjectPath)
			require.True(t, ok)
			got := tomlRoundTrip(t, value)
			require.Contains(t, got, "- session id: abc12345-1700000000", "the identity block stays inline")
			require.NotContains(t, got, codexPointerAppendMarker)
			require.NotContains(t, got, codexPointerRoleMarker)

			file := codexPointerIdentityFile(t, inst)
			require.True(t, filepath.IsAbs(file))
			require.Contains(t, got, "Read "+file+" ", "the override points at the identity file by absolute path")

			st, err := os.Stat(file)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "the pointed-at file is owner-only")
			full, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Contains(t, string(full), codexPointerAppendMarker, "the file carries identity_append_file in full")
			require.Contains(t, string(full), codexPointerRoleMarker, "the file carries the instruction file in full")

			// Delivered through the file, so no inline budget applies: the
			// report says the instruction file is delivered.
			_, files := inst.InstructionsFilesReport()
			require.Len(t, files, 1)
			require.Equal(t, InstructionsStateOK, files[0].State)
		})
	}
}

// A large instruction file no longer gets cut to a pointer line by codex's
// 8 KB inline budget in pointer mode: the file the model reads has it all.
func TestCodexIdentityAppend_PointerDeliversLargeFilesInFull(t *testing.T) {
	_, inst := codexPointerSetup(t, "")
	huge := writeInstructions(t, t.TempDir(), "huge.md", "HUGE-START\n"+strings.Repeat("h", 9000)+"\n")
	inst.InstructionsFiles = append(inst.InstructionsFiles, huge)

	cmd := inst.buildCodexCommand("codex")
	require.NotContains(t, cmd, "HUGE-START")
	full, err := os.ReadFile(codexPointerIdentityFile(t, inst))
	require.NoError(t, err)
	require.Contains(t, string(full), "HUGE-START")
	_, files := inst.InstructionsFilesReport()
	require.Len(t, files, 2)
	require.Equal(t, InstructionsStateOK, files[1].State)
}

// The operator's configured developer_instructions still leads in pointer
// mode, as codexIdentityOverride does for every local spawn.
func TestCodexIdentityAppend_PointerMergesConfiguredDeveloperInstructions(t *testing.T) {
	home, inst := codexPointerSetup(t, "")
	codexHome := filepath.Join(home, ".codex")
	writeCodexDeveloperInstructions(t, codexHome, "Operator rule: keep it green.")
	value, ok := inst.codexIdentityOverride(codexHome, inst.ProjectPath)
	require.True(t, ok)
	got := tomlRoundTrip(t, value)
	require.True(t, strings.HasPrefix(got, "Operator rule: keep it green.\n\n"), got)
	require.Contains(t, got, codexPointerIdentityFile(t, inst))
	require.NotContains(t, got, codexPointerAppendMarker)
}

// "inline" keeps the behaviour from before the switch: the text rides in the
// -c override.
func TestCodexIdentityAppend_InlineKeepsTextInOverride(t *testing.T) {
	home, inst := codexPointerSetup(t, "codex_identity_append = \"inline\"\n")
	value, ok := inst.codexIdentityOverride(filepath.Join(home, ".codex"), inst.ProjectPath)
	require.True(t, ok)
	got := tomlRoundTrip(t, value)
	require.Contains(t, got, codexPointerAppendMarker)
	require.Contains(t, got, codexPointerRoleMarker)
	require.NotContains(t, got, "Read "+codexPointerIdentityFile(t, inst)+" ")
}

// Without identity_append_file or instruction files there is nothing to keep
// off the command line: the override is the plain block, unchanged.
func TestCodexIdentityAppend_NoUserTextNoPointer(t *testing.T) {
	home := identityTestEnv(t)
	t.Setenv("CODEX_HOME", "")
	inst := identityTestInstance("codex")
	value, ok := inst.codexIdentityOverride(filepath.Join(home, ".codex"), inst.ProjectPath)
	require.True(t, ok)
	require.Equal(t, inst.BuildIdentityPrompt(), tomlRoundTrip(t, value))
}

// SSH and sandboxed codex are unchanged: the block reaches the remote side
// only through the launch command, so a pointer would not keep the text off
// the local command line.
func TestCodexIdentityAppend_RemoteUnchanged(t *testing.T) {
	_, inst := codexPointerSetup(t, "")
	inst.SSHHost = "remote.example"
	text, ok := inst.identityRemoteText()
	require.True(t, ok)
	require.Contains(t, text, codexPointerAppendMarker)
}

// End to end: a real local codex spawn through tmux. The recorded argv of the
// harness carries neither text, and its override points at the 0600 file.
func TestCodexIdentityAppend_RealSpawnArgvHasNoUserText(t *testing.T) {
	testutil.RequireTmux(t)
	home := isolatedHomeDir(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("CODEX_HOME", "")
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	binDir := filepath.Join(home, "bin")
	recDir := filepath.Join(home, "record")
	stub := issue3206FakeHarness(t, binDir, recDir, "codex")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	require.NoError(t, os.WriteFile(filepath.Join(home, "owner-rules.md"), []byte("Owner rule "+codexPointerAppendMarker+"\n"), 0o600))
	role := filepath.Join(t.TempDir(), "role.md")
	require.NoError(t, os.WriteFile(role, []byte("Role "+codexPointerRoleMarker+"\n"), 0o600))
	cfgPath, err := GetUserConfigPath()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o755))
	require.NoError(t, os.WriteFile(cfgPath, []byte(fmt.Sprintf("[codex]\ncommand = %q\n\n[launch]\nidentity_append_file = \"~/owner-rules.md\"\n", stub)), 0o600))
	ClearUserConfigCache()

	projectPath := filepath.Join(home, "project")
	require.NoError(t, os.MkdirAll(projectPath, 0o755))
	inst := NewInstanceWithTool("codex-pointer-spawn", projectPath, "codex")
	inst.InstructionsFiles = []string{role}
	waitCodexDetectionDone(t)
	t.Cleanup(func() { _ = inst.Kill() })
	require.NoError(t, inst.Start())

	s := issue3206WaitSpawn(t, recDir, 1, 15*time.Second)
	argv := strings.Join(s.argv, "\x00")
	require.NotContains(t, argv, codexPointerAppendMarker, "argv: %q", issue3206ShortArgv(s.argv))
	require.NotContains(t, argv, codexPointerRoleMarker, "argv: %q", issue3206ShortArgv(s.argv))
	require.Contains(t, s.identity, "You are running inside agent-deck")

	file, err := inst.IdentityFilePath()
	require.NoError(t, err)
	require.Contains(t, s.identity, file)
	st, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm())
	full, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Contains(t, string(full), codexPointerAppendMarker)
	require.Contains(t, string(full), codexPointerRoleMarker)
}

// Next to a configured developer_instructions that nearly fills the inline
// budget, the pointer must still be there: without it the session runs with
// no hint that operator instructions exist, while the report says they were
// delivered. Checked over the whole range around the budget.
func TestCodexIdentityAppend_PointerKeptNextToLargeConfiguredInstructions(t *testing.T) {
	home, inst := codexPointerSetup(t, "")
	codexHome := filepath.Join(home, ".codex")
	baseLen := len(identityTOMLString(inst.BuildIdentityPrompt()))
	for size := identityInlineMaxBytes - baseLen - 700; size <= identityInlineMaxBytes-baseLen+100; size += 50 {
		writeCodexDeveloperInstructions(t, codexHome, strings.Repeat("c", size))
		value, ok := inst.codexIdentityOverride(codexHome, inst.ProjectPath)
		require.True(t, ok)
		got := tomlRoundTrip(t, value)
		require.Contains(t, got, "Read "+codexPointerIdentityFile(t, inst)+" ", "configured developer_instructions of %d bytes", size)
		require.NotContains(t, got, codexPointerAppendMarker)
		require.NotContains(t, got, codexPointerRoleMarker)
	}
}

// A session switched to codex, and a codex restart by resume, are built on
// other paths than a first start: neither may carry the text.
func TestCodexIdentityAppend_SwitchAndResumeKeepTextOffArgv(t *testing.T) {
	_, inst := codexPointerSetup(t, "")

	export := syntheticTransferExport("claude")
	export.Manifest.Source.SessionID = "source-session"
	plan, err := BuildFreshTargetLaunchPlan(export, FreshTargetLaunchOptions{TargetHarness: "codex", TargetTitle: "switched"})
	require.NoError(t, err)
	plan.Prompt = []byte("carried context")
	require.NoError(t, stageCrossHarnessPayload(plan))
	target := &Instance{ID: plan.Target.InstanceID, Tool: "codex", Account: plan.Target.Account, ProjectPath: plan.Target.ProjectPath, Title: plan.Target.Title, GroupPath: plan.Target.GroupPath, InstructionsFiles: inst.InstructionsFiles}
	switched, _, err := crossHarnessPlanCommand(target, plan, "")
	require.NoError(t, err)

	inst.CodexSessionID = "0197aaaa-bbbb-7ccc-8ddd-eeeeffff0001"
	for name, c := range map[string]struct {
		cmd  string
		inst *Instance
	}{
		"switch": {switched, target},
		"resume": {inst.buildCodexCommand("codex"), inst},
	} {
		require.Contains(t, c.cmd, codexPointerIdentityFile(t, c.inst), name)
		require.NotContains(t, c.cmd, codexPointerAppendMarker, name)
		require.NotContains(t, c.cmd, codexPointerRoleMarker, name)
	}
}
