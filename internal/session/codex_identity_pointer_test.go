package session

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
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

// codexLaunchOverride is the decoded developer_instructions the launch command
// gives codex, and whether it goes through #3764's private file.
func codexLaunchOverride(t *testing.T, cmd string) (text string, staged bool) {
	t.Helper()
	if m := regexp.MustCompile(`_ad_codex_override < '?([^' ]+)'? `).FindStringSubmatch(cmd); m != nil {
		st, err := os.Stat(m[1])
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), st.Mode().Perm())
		data, err := os.ReadFile(m[1])
		require.NoError(t, err)
		return tomlRoundTrip(t, string(data)), true
	}
	m := regexp.MustCompile(`'(developer_instructions="[^']*)'`).FindStringSubmatch(cmd)
	require.NotNil(t, m, "no developer_instructions in the launch command")
	return tomlRoundTrip(t, m[1]), false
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
	hugeText := "HUGE-START\n" + strings.Repeat("h", 9000) + "\nHUGE-END\n"
	huge := writeInstructions(t, t.TempDir(), "huge.md", hugeText)
	inst.InstructionsFiles = append(inst.InstructionsFiles, huge)

	cmd := inst.buildCodexCommand("codex")
	require.NotContains(t, cmd, "HUGE-START")
	full, err := os.ReadFile(codexPointerIdentityFile(t, inst))
	require.NoError(t, err)
	require.Contains(t, string(full), hugeText, "from the first line to the last")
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
// With a large developer_instructions of the user's own, the override reaches
// the pane through #3764's private file; codex must get the same text.
func TestCodexIdentityAppend_RealSpawnArgvHasNoUserText(t *testing.T) {
	for name, configured := range map[string]string{
		"inline": "",
		"staged": "USER-RULES-START\n" + largeSpawnPrompt(),
	} {
		t.Run(name, func(t *testing.T) { testCodexPointerRealSpawn(t, configured) })
	}
}

func testCodexPointerRealSpawn(t *testing.T, configured string) {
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

	if configured != "" {
		writeCodexDeveloperInstructions(t, filepath.Join(home, ".codex"), configured)
	}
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
	var values []string
	for k, a := range s.argv {
		if k > 0 && s.argv[k-1] == "-c" && strings.HasPrefix(a, "developer_instructions=") {
			values = append(values, a)
		}
	}
	require.Len(t, values, 1)
	got := tomlRoundTrip(t, values[0])
	require.True(t, strings.HasSuffix(got, codexIdentityPointerLine(file)), "the override ends with the pointer line")
	if configured == "" {
		require.Empty(t, launchEnvFileNames(t), "a small override stays inline")
	} else {
		require.Contains(t, inst.codexLaunch.raw, codexOverrideRead, "the launch must go through the private file")
		require.Len(t, launchEnvFileNames(t), 1)
		require.True(t, strings.HasPrefix(got, configured+"\n\n"), "the user's own instructions lead, complete")
	}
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

// A switch to codex, a restart by resume and a fork are built on other paths
// than a first start: none may carry the text, and each must tell the model
// to read its own identity file. The path alone proves nothing, because the
// command exports it as AGENTDECK_IDENTITY_FILE too.
func TestCodexIdentityAppend_SwitchResumeForkKeepTextOffArgv(t *testing.T) {
	const sid = "0197aaaa-bbbb-7ccc-8ddd-eeeeffff0001"
	for name, configured := range map[string]string{"inline": "", "staged": largeSpawnPrompt()} {
		t.Run(name, func(t *testing.T) {
			home, inst := codexPointerSetup(t, "")
			codexHome := filepath.Join(home, ".codex")
			if configured != "" {
				writeCodexDeveloperInstructions(t, codexHome, configured)
			}
			check := func(kind, cmd string, inst *Instance) {
				t.Helper()
				require.NotContains(t, cmd, codexPointerAppendMarker, kind)
				require.NotContains(t, cmd, codexPointerRoleMarker, kind)
				got, staged := codexLaunchOverride(t, cmd)
				require.Equal(t, configured != "", staged, kind)
				require.True(t, strings.HasPrefix(got, configured), kind)
				require.True(t, strings.HasSuffix(got, codexIdentityPointerLine(codexPointerIdentityFile(t, inst))), "%s: the override ends with the pointer line", kind)
				require.NotContains(t, got, codexPointerAppendMarker, kind)
				require.NotContains(t, got, codexPointerRoleMarker, kind)
			}

			export := syntheticTransferExport("claude")
			export.Manifest.Source.SessionID = "source-session"
			plan, err := BuildFreshTargetLaunchPlan(export, FreshTargetLaunchOptions{TargetHarness: "codex", TargetTitle: "switched"})
			require.NoError(t, err)
			plan.Prompt = []byte("carried context")
			require.NoError(t, stageCrossHarnessPayload(plan))
			target := &Instance{ID: plan.Target.InstanceID, Tool: "codex", Account: plan.Target.Account, ProjectPath: plan.Target.ProjectPath, Title: plan.Target.Title, GroupPath: plan.Target.GroupPath, InstructionsFiles: inst.InstructionsFiles}
			switched, _, err := crossHarnessPlanCommand(target, plan, "")
			require.NoError(t, err)
			check("switch", switched, target)

			// Without its rollout file the id is dropped and a fresh start is built.
			writeRollout(t, codexHome, sid, inst.ProjectPath, "", "", time.Now())
			inst.CodexSessionID = sid
			resumed := inst.buildCodexCommand("codex")
			require.Contains(t, resumed, " resume "+sid)
			check("resume", resumed, inst)

			fork := identityTestInstance("codex")
			fork.ID, fork.InstructionsFiles = "def12345-1700000001", inst.InstructionsFiles
			forked, err := inst.buildCodexForkCommandForTarget(fork, "codex")
			require.NoError(t, err)
			require.Contains(t, forked, " fork "+sid)
			check("fork", forked, fork)
		})
	}
}

// The pointer line names the identity file exactly, whatever printable
// characters the data folder has. Control characters are refused on purpose:
// identityField turns them into spaces, so that a path cannot add lines to
// the instructions. The line then names no existing file; the exact path is
// still in AGENTDECK_IDENTITY_FILE.
func TestCodexIdentityAppend_PointerPathRoundTrip(t *testing.T) {
	for _, c := range []struct {
		dir   string
		exact bool
	}{
		{"with space", true},
		{"o'brien", true},
		{`say "hi"`, true},
		{`back\slash \n`, true},
		{"Zoë 日本", true},
		{"$(touch MUST_NOT_EXIST) `id` $HOME", true},
		{"exec tools", true},
		{"line\nbreak", false},
		{"tab\there", false},
	} {
		t.Run(fmt.Sprintf("%q", c.dir), func(t *testing.T) {
			home, inst := codexPointerSetup(t, "")
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, c.dir))
			value, ok := inst.codexIdentityOverride(filepath.Join(home, ".codex"), inst.ProjectPath)
			require.True(t, ok)
			got := tomlRoundTrip(t, value)
			file := codexPointerIdentityFile(t, inst)
			require.Contains(t, file, c.dir)
			full, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Contains(t, string(full), codexPointerRoleMarker)
			if c.exact {
				require.Contains(t, got, "Read "+file+" (owner-only")
				return
			}
			require.NotContains(t, got, file)
			require.Contains(t, got, "Read "+strings.NewReplacer("\n", " ", "\t", " ").Replace(file)+" (owner-only")
			require.Contains(t, inst.identityEnvExport(), IdentityFileEnv+"="+shellescape.Quote(file))
		})
	}
}
