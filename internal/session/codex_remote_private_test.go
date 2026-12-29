package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRemoteCodexPrivateLaunch(t *testing.T) {
	for _, kind := range []string{"ssh", "sandbox"} {
		t.Run(kind, func(t *testing.T) {
			_, i := codexPointerSetup(t, "")
			if kind == "ssh" {
				i.SSHHost = "lab.example"
			} else {
				i.Sandbox = &SandboxConfig{Enabled: true, Image: "fixture"}
			}
			cmd := i.buildCodexCommand("codex")
			for _, marker := range []string{codexPointerAppendMarker, codexPointerRoleMarker} {
				if strings.Contains(cmd, marker) {
					t.Errorf("%s launch exposes operator text", kind)
				}
			}
			require.Contains(t, cmd, IdentityFileEnv)
		})
	}
}

func TestRemoteCodexPrivateSSH(t *testing.T) {
	bin := remoteTestEnv(t)
	record := remoteHarnessRecorder(t, bin, "codex")
	i := sshIdentityInstance("codex", "worker")
	text := "INSTRUCTION-FIXTURE ' $(touch MUST_NOT_EXIST)\n" + strings.Repeat("x", 13000) + "\nend-marker\n"
	i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", text)}
	launch, _, err := i.prepareCommand(i.buildCodexCommand("codex"))
	require.NoError(t, err)
	require.NotContains(t, launch, "INSTRUCTION-FIXTURE")
	r := runLaunch(t, launch, record, t.TempDir())
	require.Contains(t, r.file, "end-marker")
	info, err := os.Stat(r.idFile)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	require.True(t, filepath.IsAbs(r.idFile))
	value, ok := r.flagValue("-c")
	require.True(t, ok)
	require.NotContains(t, value, "INSTRUCTION-FIXTURE")
	require.Contains(t, value, IdentityFileEnv)
}

func TestRemoteCodexPrivateSandbox(t *testing.T) {
	_, i := codexPointerSetup(t, "codex_identity_append = \"inline\"\n")
	bin := t.TempDir()
	installHopShims(t, bin)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	record := remoteHarnessRecorder(t, bin, "codex")
	i.Sandbox = &SandboxConfig{Enabled: true, Image: "img"}
	i.ID = filepath.Base(t.TempDir()) + "-" + filepath.Base(filepath.Dir(bin))
	require.True(t, strings.HasPrefix(i.remoteCodexDir(), "/tmp/agent-deck-"))
	require.NoError(t, i.stageRemoteCodexIdentity("agent-deck-test", ""))
	cmd := sandboxCodexLaunch(t, i)
	require.NotContains(t, cmd, codexPointerRoleMarker)
	r := runLaunch(t, cmd, record, t.TempDir())
	require.Contains(t, r.file, codexPointerRoleMarker)
	require.Contains(t, r.file, codexPointerAppendMarker)
	value, ok := r.flagValue("-c")
	require.True(t, ok)
	require.NotContains(t, value, codexPointerAppendMarker)
	require.Contains(t, value, IdentityFileEnv)
	st, err := os.Stat(filepath.Dir(r.idFile))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), st.Mode().Perm())
}

func TestRemoteCodexPrivateFailureStopsLaunch(t *testing.T) {
	bin := remoteTestEnv(t)
	i := sshIdentityInstance("codex", "worker")
	i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "fixture-private-text\n")}
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\ncase \"$*\" in *BatchMode=yes*) cat >&2; exit 9;; esac\nexit 0\n"), 0700))
	launch, _, err := i.prepareCommand(i.buildCodexCommand("codex"))
	require.Error(t, err)
	require.Empty(t, launch)
	require.NotContains(t, err.Error(), "fixture-private-text")
	i.ContextLevel = ContextLevelNone
	require.False(t, i.RemoteCodexIdentityFile())
	require.NoError(t, i.stageRemoteCodexIdentity("", ""))
}

func TestRemoteCodexPrivateMissingAppend(t *testing.T) {
	remoteTestEnv(t)
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/missing.md\"\n")
	i := sshIdentityInstance("codex", "worker")
	require.False(t, i.RemoteCodexIdentityFile())
	text, ok := i.identityRemoteText()
	require.True(t, ok)
	require.NotEmpty(t, text)
	require.NotContains(t, i.buildCodexCommand("codex"), "the file named by $"+IdentityFileEnv)
}

func TestRemoteCodexSSHLogin(t *testing.T) {
	for _, mode := range []string{"pointer", "inline"} {
		t.Run(mode, func(t *testing.T) {
			bin := remoteTestEnv(t)
			if mode == "inline" {
				home, err := os.UserHomeDir()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(home, "example.md"), []byte("synthetic-append"), 0600))
				writeIdentityAppendConfig(t, "[launch]\ncodex_identity_append = \"inline\"\nidentity_append_file = \"~/example.md\"\n")
			}
			record := remoteHarnessRecorder(t, bin, "codex")
			i := sshIdentityInstance("codex", "worker")
			i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "synthetic-role\n")}
			shim := filepath.Join(bin, "ssh")
			original, err := os.ReadFile(shim)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(shim, []byte("#!/bin/sh\ncat >&2; echo ssh-diagnostic >&2; exit 255\n"), 0700))
			launch, _, err := i.prepareCommand(i.buildCodexCommand("codex"))
			if mode == "pointer" {
				require.ErrorContains(t, err, "without a prompt")
				require.ErrorContains(t, err, "codex_identity_append")
				require.NotContains(t, err.Error(), "ssh-diagnostic")
				require.NotContains(t, err.Error(), "synthetic-role")
				require.Empty(t, launch)
				return
			}
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(shim, original, 0700))
			r := runLaunch(t, launch, record, t.TempDir())
			value, ok := r.flagValue("-c")
			require.True(t, ok)
			require.Contains(t, value, "synthetic-role")
			require.Contains(t, value, "synthetic-append")
		})
	}
}
