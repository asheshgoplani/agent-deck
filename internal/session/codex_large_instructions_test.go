package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A trusted project's developer_instructions used to ride in the tmux
// new-session command in full, even when the identity alone was small.
func TestCodexLargeProjectInstructionsFitTmux(t *testing.T) {
	bin := remoteTestEnv(t)
	record := remoteHarnessRecorder(t, bin, "codex")
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	require.NoError(t, os.Mkdir(filepath.Join(project, ".git"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(project, ".codex"), 0o700))
	require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(home), project))
	inst := &Instance{ID: "codex-large", Tool: "codex", Title: "sample", ProjectPath: project}

	for _, instructions := range []string{"short rule", largeSpawnPrompt() + "\n$(touch MUST_NOT_EXIST) ζ\n"} {
		writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), instructions)
		cmd := inst.buildCodexCommand("codex")
		require.Less(t, len(cmd), tmuxCommandLimitBytes, "tmux would reject new-session")
		if instructions == "short rule" {
			require.Contains(t, cmd, instructions, "short instructions should stay inline")
			require.Empty(t, launchEnvFileNames(t))
		}

		got := runLaunch(t, cmd, record, t.TempDir())
		require.Len(t, got.args, 2)
		require.Equal(t, "-c", got.args[0])
		require.Equal(t, inst.BuildIdentityPrompt(), got.file)
		require.Equal(t, instructions+"\n\n"+got.file, tomlRoundTrip(t, got.args[1]))
	}

	files := launchEnvFileNames(t)
	require.Len(t, files, 1)
	dir, err := runtimeDataPath(launchEnvDirName)
	require.NoError(t, err)
	info, err := os.Stat(filepath.Join(dir, files[0]))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// A saved command must not launch Codex without its instructions.
	cmd := inst.buildCodexCommand("codex")
	removeLaunchEnvFiles(inst.ID)
	require.Empty(t, launchEnvFileNames(t))
	t.Setenv("RECORD", filepath.Join(t.TempDir(), "missing"))
	require.Error(t, exec.Command("bash", "-c", cmd).Run())
	require.NoFileExists(t, os.Getenv("RECORD"))
}

func TestCodexInstructionsAndShortPromptFitTmuxTogether(t *testing.T) {
	bin := remoteTestEnv(t)
	record := remoteHarnessRecorder(t, bin, "codex")
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	instructions := identityGoldenConfiguredDeveloperInstructions()
	writeCodexDeveloperInstructions(t, home, instructions)
	inst := &Instance{ID: "codex-combined", Tool: "codex", ProjectPath: t.TempDir()}
	prompt := strings.Repeat("x", maxInlineSpawnPromptBytes)
	cmd, embedded := inst.buildCodexCommandWithPrompt("codex", prompt)
	require.True(t, embedded)
	require.Less(t, len(cmd), tmuxCommandLimitBytes)
	got := runLaunch(t, cmd, record, t.TempDir())
	require.Len(t, got.args, 4)
	require.Equal(t, instructions+"\n\n"+got.file, tomlRoundTrip(t, got.args[1]))
	require.Equal(t, []string{"--", prompt}, got.args[2:])
}
