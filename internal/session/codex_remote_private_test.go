package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/docker"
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
	require.NoError(t, i.stageRemoteCodexIdentity(docker.GenerateName(i.ID, i.Title), "private"))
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
				require.ErrorContains(t, err, "host unreachable")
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

func TestRemoteCodexTransferProtocol(t *testing.T) {
	for _, transport := range []string{"ssh", "docker"} {
		t.Run(transport, func(t *testing.T) {
			bin := remoteTestEnv(t)
			i := sshIdentityInstance("codex", "worker")
			i.ID = "fixture-path-123"
			container := ""
			if transport == "docker" {
				i.SSHHost = ""
				i.Sandbox = &SandboxConfig{Enabled: true, Image: "fixture"}
				container = docker.GenerateName(i.ID, i.Title)
			}
			i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "fixture-private-text\n")}
			dir := t.TempDir()
			t.Setenv("TRANSFER_RECORD", dir)
			require.NoError(t, os.WriteFile(filepath.Join(bin, transport), []byte(`#!/bin/bash
printf '%s\n' "$@" > "$TRANSFER_RECORD/argv"
cat > "$TRANSFER_RECORD/input"
`), 0700))
			if transport == "docker" {
				for _, bad := range []string{"-t", "other", "agent-deck-test/other", "agent-deck-other-session"} {
					require.ErrorContains(t, i.stageRemoteCodexIdentity(bad, "private"), "invalid container")
				}
				require.NoFileExists(t, filepath.Join(dir, "argv"))
			}
			require.NoError(t, i.stageRemoteCodexIdentity(container, "private"))
			args, err := os.ReadFile(filepath.Join(dir, "argv"))
			require.NoError(t, err)
			data, err := os.ReadFile(filepath.Join(dir, "input"))
			require.NoError(t, err)
			require.NotContains(t, string(args), i.ID)
			require.Contains(t, string(data), i.ID)
			require.Contains(t, string(data), "fixture-private-text")
			// Keep the eight-character Docker suffix stable while changing the private path.
			i.ID = "fixture-second"
			i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "other.md", "other text\n")}
			require.NoError(t, i.stageRemoteCodexIdentity(container, "private"))
			again, err := os.ReadFile(filepath.Join(dir, "argv"))
			require.NoError(t, err)
			require.Equal(t, string(args), string(again))
		})
	}
}

func TestRemoteCodexUserLiteral(t *testing.T) {
	remoteTestEnv(t)
	i := sshIdentityInstance("codex", "worker")
	i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "fixture-private-text\n")}
	literal := identityShellVar + "=$(printf "
	i.Title = literal
	cmd := i.buildCodexCommand("codex") + " 'one " + literal + "two'"
	_, _, err := i.prepareCommand(cmd)
	require.NoError(t, err)
}

func TestRemoteCodexShortStream(t *testing.T) {
	bin := remoteTestEnv(t)
	i := sshIdentityInstance("codex", "worker")
	i.ID = "fixture-'$name\nsecond line"
	i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "previous text\n")}
	require.NoError(t, i.stageRemoteCodexIdentity("", "private"))
	path := filepath.Join(os.Getenv("HOME"), ".local/share/agent-deck/identity", sanitizeInboxName(i.ID), identityFileName)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(before), "previous text")
	i.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "next text\n")}
	const interrupt = `#!/bin/bash
for arg; do last=$arg; done
IFS= read -r -d "" dir || exit 2
IFS= read -r -d "" size || exit 2
{ printf '%s\0%s\0' "$dir" "$size"; head -c 1; } | sh -c "$last"
`
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte(interrupt), 0700))
	require.Error(t, i.stageRemoteCodexIdentity("", "private"))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestRemoteCodexAppearingAppend(t *testing.T) {
	remoteTestEnv(t)
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/appears.md\"\n")
	i := sshIdentityInstance("codex", "worker")
	// Model a build without an identity export, e.g. injection temporarily disabled.
	i.ContextLevel = ContextLevelNone
	cmd := i.buildCodexCommand("codex")
	require.NotContains(t, cmd, i.remoteCodexExport())
	i.ContextLevel = ContextLevelFull
	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv("HOME"), "appears.md"), []byte("new instructions"), 0600))
	require.True(t, i.RemoteCodexIdentityFile())
	launch, _, err := i.prepareCommand(cmd)
	require.ErrorContains(t, err, "operator files changed")
	require.Empty(t, launch)
}

// Same call order as `session fork --sandbox` and the TUI fork dialog.
func TestRemoteCodexSandboxForkFiles(t *testing.T) {
	for _, src := range []string{"none", "append", "instructions", "both"} {
		t.Run(src, func(t *testing.T) {
			home := identityTestEnv(t)
			t.Setenv("CODEX_HOME", "")
			bin := t.TempDir()
			record := remoteHarnessRecorder(t, bin, "codex")
			dock := `#!/bin/sh
case "$1" in
 info|version|image) echo 27.0 ;;
 inspect) echo true ;;
 exec) [ "$2" = "-i" ] || exit 0; shift 3; exec "$@" ;;
 *) exit 3 ;;
esac
`
			require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(dock), 0o755))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			const sid = "0197aaaa-bbbb-7ccc-8ddd-eeeeffff0001"
			day := filepath.Join(home, ".codex", "sessions", "2026", "09", "23")
			require.NoError(t, os.MkdirAll(day, 0o755))
			meta := fmt.Sprintf(`{"timestamp":"2026-09-23T07:59:36.742Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"cli"}}`+"\n", sid, home)
			require.NoError(t, os.WriteFile(filepath.Join(day, "rollout-2026-09-23T09-58-25-"+sid+".jsonl"), []byte(meta), 0o600))
			parent := NewInstanceWithGroupAndTool("cdx-parent", home, "g", "codex")
			parent.Command, parent.CodexSessionID = "codex", sid
			if src == "append" || src == "both" {
				require.NoError(t, os.WriteFile(filepath.Join(home, "own.md"), []byte("F5APPEND\n"), 0o600))
				writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/own.md\"\n")
			}
			if src == "instructions" || src == "both" {
				parent.InstructionsFiles = []string{writeInstructions(t, home, "role.md", "F5ROLE\n")}
			}
			forked, _, err := parent.CreateForkedInstanceForTool("child", "g", nil)
			require.NoError(t, err)
			forked.Sandbox = NewSandboxConfig("fixture")
			require.NoError(t, parent.RebuildForkForSandbox(forked))
			hostFile, _ := forked.IdentityFilePath()
			dir := "/tmp/agent-deck-identity-" + forked.ID
			if src != "none" {
				require.NoError(t, os.Mkdir(dir, 0700))
				t.Cleanup(func() {
					_ = os.Remove(filepath.Join(dir, "identity.md"))
					require.NoError(t, os.Remove(dir))
				})
			}
			start := forked.ForkStartCommand
			out, ctr, err := forked.prepareCommand(forked.consumeForkStartCommand())
			require.NoError(t, err)
			require.NotEmpty(t, ctr)
			require.NotContains(t, out, "F5APPEND")
			require.NotContains(t, out, "F5ROLE")
			require.NotContains(t, start, hostFile)
			// Run the inner fork command against the receiver's filesystem.
			runtimeDir := t.TempDir()
			r := runLaunch(t, start, record, runtimeDir)
			want := filepath.Join(dir, "identity.md")
			if src == "none" {
				want = filepath.Join(runtimeDir, "agent-deck", "identity", forked.ID, "identity.md")
			}
			require.Equal(t, want, r.idFile)
			require.NotEmpty(t, r.file)
			require.Equal(t, src == "append" || src == "both", strings.Contains(r.file, "F5APPEND"))
			require.Equal(t, src == "instructions" || src == "both", strings.Contains(r.file, "F5ROLE"))
		})
	}
}
