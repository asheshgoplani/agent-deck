package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// Exercise the dispatch even on CI runners without fish. A quoted copy of
// the read in a prompt must not change the interpreter.
func TestCodexStagedShellDispatch(t *testing.T) {
	remoteTestEnv(t)
	t.Setenv("SHELL", "/bin/fish")
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writeCodexDeveloperInstructions(t, home, largeSpawnPrompt())
	inst := &Instance{ID: "dispatch", Tool: "codex", ProjectPath: t.TempDir(), LaunchShell: boolPtr(true)}
	raw := inst.buildCodexCommand("codex")
	require.Contains(t, inst.wrapLaunchShell(`export PATH="/bin:$PATH" && `+raw), "exec bash")
	require.NotContains(t, inst.wrapLaunchShell("codex -- 'if ! IFS= read -r _ad_codex_override < file'"), "exec bash")
	// A smaller inline override can still overflow when the prompt is added.
	writeCodexDeveloperInstructions(t, home, identityGoldenConfiguredDeveloperInstructions())
	cmd, embedded := inst.buildCodexCommandWithPrompt("codex", strings.Repeat("x", maxInlineSpawnPromptBytes))
	require.True(t, embedded)
	require.Less(t, len(inst.wrapLaunchShell(cmd)), tmuxCommandLimitBytes)
	require.Contains(t, inst.wrapLaunchShell(cmd), "exec bash")
}

// Use all three builders. The fork gets its override on the first launch
// only when it carries instructions, and a handoff appends its own payload.
func stagedCodexLaunch(t *testing.T, inst *Instance, kind string) (string, []string) {
	t.Helper()
	var raw string
	var err error
	var before, after []string
	switch kind {
	case "fresh":
		const prompt = "review 'this' $HOME"
		raw, _ = inst.buildCodexCommandWithPrompt("codex", prompt)
		after = []string{"--", prompt}
	case "fork":
		parent := identityTestInstance("codex")
		parent.ProjectPath = inst.ProjectPath
		parent.CodexSessionID = "019a3206-0000-7000-8000-000000000001"
		writeRollout(t, os.Getenv("CODEX_HOME"), parent.CodexSessionID, parent.ProjectPath, "", "", time.Now())
		inst.InstructionsFiles = []string{writeInstructions(t, t.TempDir(), "role.md", "fork role")}
		raw, err = parent.buildCodexForkCommandForTarget(inst, "codex")
		after = []string{"fork", parent.CodexSessionID}
	case "handoff":
		plan := &FreshTargetLaunchPlan{
			Target:        FreshTargetIdentity{InstanceID: inst.ID, Tool: inst.Tool, Title: inst.Title, ProjectPath: inst.ProjectPath},
			NativeCommand: "codex", NativeArgs: []string{"-C", inst.ProjectPath}, Prompt: []byte("carried context"),
		}
		before, after = plan.NativeArgs, []string{string(plan.Prompt)}
		require.NoError(t, stageCrossHarnessPayload(plan))
		raw, _, err = crossHarnessPlanCommand(inst, plan, "")
	}
	require.NoError(t, err)
	want, ok := inst.codexIdentityOverride(os.Getenv("CODEX_HOME"), inst.ProjectPath)
	require.True(t, ok)
	return raw, append(append(before, "-c", want), after...)
}

// Fish 3.6 can print the entire staged line and still launch Codex with an
// empty -c value. Check stdout and the actual argument vector independently.
func TestCodexStagedOverrideLaunchShell(t *testing.T) {
	for _, shell := range []string{"fish", "zsh", "csh", "tcsh", "bash"} {
		for _, kind := range []string{"fresh", "fork", "handoff"} {
			t.Run(shell+"/"+kind, func(t *testing.T) {
				path, err := exec.LookPath(shell)
				if err != nil {
					t.Skip(shell + " not installed")
				}
				bin := remoteTestEnv(t)
				t.Setenv("SHELL", path)
				t.Setenv("TERM", "xterm")
				t.Setenv("ZDOTDIR", os.Getenv("HOME"))
				t.Setenv("CODEX_HOME", t.TempDir())
				writeCodexDeveloperInstructions(t, os.Getenv("CODEX_HOME"), largeSpawnPrompt()+"\nζ $(touch MUST_NOT_EXIST)\n")
				if shell == "bash" {
					t.Setenv("RECORDER_BIN", bin)
					writeInstructions(t, os.Getenv("HOME"), ".bashrc", "export PATH=\"$RECORDER_BIN:$PATH\"\n")
				}
				if shell == "fish" {
					t.Setenv("CHECK_FISH", "yes")
					config := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "fish")
					require.NoError(t, os.MkdirAll(config, 0o700))
					// Support the existing unset prelude so a broken read can
					// actually reach the recorder and return success.
					const startup = "set -gx FROM_FISH yes\nfunction unset; set -e $argv; return 0; end\n"
					require.NoError(t, os.WriteFile(filepath.Join(config, "config.fish"), []byte(startup), 0o600))
				}
				record := filepath.Join(t.TempDir(), "argv")
				t.Setenv("RECORD", record)
				const recorder = "#!/bin/sh\n" + `test "$CHECK_FISH" = "$FROM_FISH" || exit 1
printf '%s\0' "$@" >> "$RECORD"`
				require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(recorder), 0o700))
				inst := &Instance{ID: "shell-test", Tool: "codex", Title: "a 'quoted' title", ProjectPath: t.TempDir(), LaunchShell: boolPtr(true)}
				raw, args := stagedCodexLaunch(t, inst, kind)
				cmd, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)
				require.Less(t, len(cmd), tmuxCommandLimitBytes)
				run := exec.Command("bash", "-c", cmd)
				run.Dir = inst.ProjectPath
				out, err := run.Output()
				if len(out) != 0 {
					t.Errorf("unexpected stdout: %d bytes", len(out))
				}
				require.NoError(t, err)
				got, err := os.ReadFile(record)
				require.NoError(t, err)
				if string(got) != strings.Join(args, "\x00")+"\x00" {
					t.Errorf("expected exactly one complete argv, got %d bytes", len(got))
				}
				require.NoFileExists(t, filepath.Join(inst.ProjectPath, "MUST_NOT_EXIST"))
			})
		}
	}
}

func TestCodexStagedOverrideFailure(t *testing.T) {
	for _, kind := range []string{"fresh", "fork", "handoff"} {
		for _, problem := range []string{"missing", "empty", "blank", "unwritable"} {
			t.Run(kind+"/"+problem, func(t *testing.T) {
				bin := remoteTestEnv(t)
				store := secretsUseConfig(t, &UserConfig{Shell: ShellSettings{InitScript: "export ONE=1; export TWO=2"}})
				t.Setenv("CODEX_HOME", t.TempDir())
				writeCodexDeveloperInstructions(t, os.Getenv("CODEX_HOME"), largeSpawnPrompt())
				inst := &Instance{ID: "failure", Tool: "codex", ProjectPath: t.TempDir()}
				dir, err := runtimeDataPath(launchEnvDirName)
				require.NoError(t, err)
				if problem == "unwritable" {
					require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o700))
					require.NoError(t, os.WriteFile(dir, nil, 0o600))
				} else {
					secretsSet(t, store, "example", "synthetic")
					inst.restartEnv = map[string]string{"DEMO": "secret:example"}
				}
				raw, _ := stagedCodexLaunch(t, inst, kind)
				if problem != "unwritable" {
					require.Equal(t, 1, secretLaunchFileCount(t))
					files, err := filepath.Glob(filepath.Join(dir, "*-codex-*.sh"))
					require.NoError(t, err)
					require.Len(t, files, 1)
					switch problem {
					case "missing":
						require.NoError(t, os.Remove(files[0]))
					case "empty":
						require.NoError(t, os.WriteFile(files[0], nil, 0o600))
					case "blank":
						require.NoError(t, os.WriteFile(files[0], []byte("\n"), 0o600))
					}
				}
				record := remoteHarnessRecorder(t, bin, "codex")
				t.Setenv("RECORD", record)
				out, runErr := exec.Command("bash", "-c", raw).Output()
				require.Zero(t, len(out))
				require.NoFileExists(t, record)
				var exit *exec.ExitError
				require.ErrorAs(t, runErr, &exit)
				require.Contains(t, string(exit.Stderr), "Codex instructions file")
				if problem != "unwritable" {
					require.Zero(t, secretLaunchFileCount(t))
				}
			})
		}
	}
}

func TestCodexOverrideWholeLaunchBudget(t *testing.T) {
	for _, kind := range []string{"fresh", "fork", "handoff"} {
		t.Run(kind, func(t *testing.T) {
			bin := remoteTestEnv(t)
			secretsUseConfig(t, &UserConfig{Shell: ShellSettings{InitScript: "export PAD=" + strings.Repeat("x", 2800)}})
			t.Setenv("CODEX_HOME", t.TempDir())
			writeCodexDeveloperInstructions(t, os.Getenv("CODEX_HOME"), strings.Repeat("a", 9000))
			project := filepath.Join(t.TempDir(), strings.Repeat("worktree/", 65))
			inst := &Instance{ID: "budget", Tool: "codex", ProjectPath: project, Wrapper: "env LAUNCH=yes {command}"}
			raw, args := stagedCodexLaunch(t, inst, kind)
			cmd, _, err := inst.prepareCommand(raw)
			require.NoError(t, err)
			// tmux receives the cwd twice, as new-session -c and in cd --.
			require.Less(t, len(cmd)+2*len(project)+128, tmuxCommandLimitBytes)
			got := runLaunch(t, cmd, remoteHarnessRecorder(t, bin, "codex"), t.TempDir())
			require.Equal(t, args, got.args)
		})
	}
}

func TestCodexStaleOverridePruned(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		remoteTestEnv(t)
		home := t.TempDir()
		t.Setenv("CODEX_HOME", home)
		inst := &Instance{ID: "stale", Tool: "codex", ProjectPath: t.TempDir()}
		writeCodexDeveloperInstructions(t, home, largeSpawnPrompt())
		_ = inst.buildCodexCommand("codex")
		require.Len(t, launchEnvFileNames(t), 1)
		ageLaunchEnvFiles(t, launchEnvPruneGrace+time.Minute)
		writeCodexDeveloperInstructions(t, home, "small")
		inst.IdentityInjectionDisabled = disabled
		_ = inst.buildCodexCommand("codex")
		require.Empty(t, launchEnvFileNames(t))
	}
}
