package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
	t.Setenv("SHELL", "/bin/bash")
	require.NotContains(t, inst.wrapLaunchShell("codex -- 'if ! IFS= read -r _ad_codex_override < file'"), "exec bash")
	t.Setenv("SHELL", "/bin/fish")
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

// F-1: Valid bash init_script syntax that shellwords cannot parse must never
// suppress the bash handoff for a staged Codex launch on fish/csh/tcsh, and
// arbitrary text in init_script, title or short prompt must never trigger it.
func TestCodexStagedInitScriptDoesNotBypassLaunchShellWrap(t *testing.T) {
	const overrideRead = "if ! IFS= read -r _ad_codex_override < "
	initCases := []struct {
		name       string
		initScript string
		wantA      string
	}{
		{"ansi_c_single_quote", `export A=$'it\'s'`, "it's"},
		{"nested_cmdsub_apostrophe", `export A="$(printf "%s" "don't")"`, "don't"},
	}

	for _, tc := range initCases {
		for _, shName := range []string{"fish", "csh", "tcsh"} {
			t.Run(tc.name+"/"+shName, func(t *testing.T) {
				require.NoError(t, exec.Command("bash", "-n", "-c", tc.initScript).Run())
				bin := remoteTestEnv(t)
				shPath, lookupErr := exec.LookPath(shName)
				if lookupErr != nil {
					shPath = "/bin/" + shName
				}
				codexHome := t.TempDir()
				project := t.TempDir()
				t.Setenv("CODEX_HOME", codexHome)
				t.Setenv("SHELL", shPath)
				t.Setenv("TERM", "xterm")
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
				require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))
				instructions := largeSpawnPrompt() + "\nF1_OK\n"
				writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), instructions)

				withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: tc.initScript}})
				inst := &Instance{
					ID:          "f1-" + tc.name + "-" + shName,
					Tool:        "codex",
					Title:       "f1",
					ProjectPath: project,
					LaunchShell: boolPtr(true),
				}
				raw := inst.buildCodexCommand("codex")
				require.Len(t, launchEnvFileNames(t), 1)
				require.Contains(t, raw, overrideRead)

				prepared, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)
				require.Contains(t, prepared, "exec bash -c",
					"staged Codex launch with init_script %q on %s must wrap in bash", tc.initScript, shName)

				if lookupErr == nil {
					envDump := filepath.Join(t.TempDir(), "a.txt")
					argDump := filepath.Join(t.TempDir(), "argv.txt")
					recorder := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$A\" > %s\nprintf '%%s\\0' \"$@\" > %s\n",
						shellescape.Quote(envDump), shellescape.Quote(argDump))
					require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(recorder), 0o700))

					cmd := exec.Command("bash", "-c", prepared)
					cmd.Dir = project
					out, runErr := cmd.CombinedOutput()
					require.NoError(t, runErr, "real %s run failed: %s", shName, string(out))
					gotA, err := os.ReadFile(envDump)
					require.NoError(t, err)
					require.Equal(t, tc.wantA, string(gotA))
					gotArgv, err := os.ReadFile(argDump)
					require.NoError(t, err)
					parts := strings.Split(strings.TrimSuffix(string(gotArgv), "\x00"), "\x00")
					require.Len(t, parts, 2)
					require.Equal(t, "-c", parts[0])
					require.Equal(t, instructions+"\n\n"+inst.BuildIdentityPrompt(), tomlRoundTrip(t, parts[1]))
				}
			})
		}
	}

	// Negative check: staged-looking text in title, init_script and prompt
	// must NEVER trigger the hand-off for a shell that does not need it.
	t.Run("short_launch_text_never_triggers_wrap", func(t *testing.T) {
		remoteTestEnv(t)
		codexHome := t.TempDir()
		project := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("SHELL", "/bin/bash")
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
		require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

		const decoy = overrideRead + "/tmp/fake; _ad_prompt=$(command -p cat < /tmp/p); " +
			"{ echo 'agent-deck: cannot write Codex instructions file' >&2; exit 1; }"
		writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), "short "+decoy)
		withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: "export NOTE=" + shellescape.Quote(decoy)}})
		inst := &Instance{
			ID:          "f1-decoy",
			Tool:        "codex",
			Title:       decoy,
			ProjectPath: project,
			LaunchShell: boolPtr(true),
		}
		raw, embedded := inst.buildCodexCommandWithPrompt("codex", decoy)
		require.True(t, embedded)
		require.Empty(t, launchEnvFileNames(t))
		prepared, _, err := inst.prepareCommand(raw)
		require.NoError(t, err)
		require.NotContains(t, prepared, "exec bash -c")
	})
}

// exit_to_shell can strip exec from an init script. A staged launch still
// needs its Bash handoff even though the resulting command text has changed.
func TestCodexStagedExitToShell(t *testing.T) {
	for _, name := range []string{"fish", "csh", "tcsh", "bash", "zsh", "sh"} {
		t.Run(name, func(t *testing.T) {
			bin := remoteTestEnv(t)
			shell, lookupErr := exec.LookPath(name)
			if lookupErr != nil {
				shell = "/bin/" + name
			}
			t.Setenv("SHELL", shell)
			t.Setenv("TERM", "xterm")
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: "exec 8</dev/null"}})
			instructions := largeSpawnPrompt()
			writeCodexDeveloperInstructions(t, home, instructions)
			inst := &Instance{
				ID: "exit-" + name, Tool: "codex", ProjectPath: t.TempDir(),
				LaunchShell: boolPtr(true), ExitToShell: boolPtr(true),
			}
			const prompt = "review 'this' $HOME"
			raw, embedded := inst.buildCodexCommandWithPrompt("codex", prompt)
			require.True(t, embedded)
			require.Contains(t, raw, "exec 8</dev/null")
			// prepareCommand uses up the record of the env prelude.
			unwrapped := inst.wrapSpawnPath(inst.wrapExitToShell(raw))
			prepared, _, err := inst.prepareCommand(raw)
			require.NoError(t, err)
			require.Less(t, len(prepared), tmuxCommandLimitBytes)

			switch name {
			case "bash", "zsh", "sh":
				// These shells keep their original byte-for-byte launch shape.
				escaped := strings.ReplaceAll(unwrapped, "'", "'\"'\"'")
				if name == "bash" {
					escaped = "if [ -f ~/.bashrc ]; then source ~/.bashrc; fi; " + escaped
				}
				require.Equal(t, shell+" -il -c '"+escaped+"'", prepared)
			default:
				require.Contains(t, prepared, "exec bash -c")
				if lookupErr == nil {
					got := runLaunch(t, prepared, remoteHarnessRecorder(t, bin, "codex"), t.TempDir())
					require.Len(t, got.args, 4)
					require.Equal(t, "-c", got.args[0])
					require.Equal(t, instructions+"\n\n"+inst.BuildIdentityPrompt(), tomlRoundTrip(t, got.args[1]))
					require.Equal(t, []string{"--", prompt}, got.args[2:])
				}
			}
		})
	}
}

// F-2(a): Tracing turned on by init_script (e.g. fish-style `set -x FOO bar`)
// must be turned off directly before the staged override read and staged prompt
// read so instruction/prompt text never leaks onto stderr or the tmux pane.
func TestCodexStagedXtraceOffBeforeRead(t *testing.T) {
	t.Run("override_read_suppresses_xtrace", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			shell       string
			launchShell bool
		}{
			{"bash_direct", "bash", false},
			{"bash_launch_shell", "bash", true},
			{"fish_launch_shell", "fish", true},
			{"tcsh_launch_shell", "tcsh", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				shPath, err := exec.LookPath(tc.shell)
				if err != nil {
					t.Skip(tc.shell + " not installed")
				}
				bin := remoteTestEnv(t)
				codexHome := t.TempDir()
				project := t.TempDir()
				t.Setenv("CODEX_HOME", codexHome)
				t.Setenv("SHELL", shPath)
				t.Setenv("TERM", "xterm")
				if tc.shell == "bash" && tc.launchShell {
					t.Setenv("RECORDER_BIN", bin)
					writeInstructions(t, os.Getenv("HOME"), ".bashrc", "export PATH=\"$RECORDER_BIN:$PATH\"\n")
				}
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
				require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

				sentinel := "XTRACE_INSTR_SENTINEL_918273"
				instructions := largeSpawnPrompt() + "\n" + sentinel + "\n"
				writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), instructions)

				argDump := filepath.Join(t.TempDir(), "argv.txt")
				recorder := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"$@\" > %s\n", shellescape.Quote(argDump))
				require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(recorder), 0o700))

				withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: "set -x FOO bar"}})
				inst := &Instance{
					ID:          "f2a-" + tc.name,
					Tool:        "codex",
					Title:       "f2a",
					ProjectPath: project,
					LaunchShell: boolPtr(tc.launchShell),
				}
				raw := inst.buildCodexCommand("codex")
				prepared, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)

				cmd := exec.Command("bash", "-c", prepared)
				cmd.Dir = project
				out, runErr := cmd.CombinedOutput()
				require.NoError(t, runErr, "launch failed: %s", string(out))
				require.NotContains(t, string(out), sentinel,
					"staged instructions must not appear on stderr/stdout when init_script runs set -x; got: %q", string(out))
				require.NotContains(t, string(out), "developer_instructions=",
					"developer_instructions must not be traced on stderr; got: %q", string(out))

				gotArgv, err := os.ReadFile(argDump)
				require.NoError(t, err)
				parts := strings.Split(strings.TrimSuffix(string(gotArgv), "\x00"), "\x00")
				require.Len(t, parts, 2)
				require.Equal(t, "-c", parts[0])
				require.Equal(t, instructions+"\n\n"+inst.BuildIdentityPrompt(), tomlRoundTrip(t, parts[1]))
			})
		}
	})

	t.Run("staged_prompt_read_suppresses_xtrace_in_tmux_pane", func(t *testing.T) {
		skipIfNoTmuxBinary(t)
		bin := remoteTestEnv(t)
		codexHome := t.TempDir()
		project := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
		require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

		instrSentinel := "PANE_INSTR_SENTINEL_774411"
		promptSentinel := "PANE_PROMPT_SENTINEL_885522"
		instructions := largeSpawnPrompt() + "\n" + instrSentinel + "\n"
		prompt := largeSpawnPrompt() + "\n" + promptSentinel + "\n"
		writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), instructions)

		argDump := filepath.Join(t.TempDir(), "argv.txt")
		recorder := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"$@\" > %s\n", shellescape.Quote(argDump))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(recorder), 0o700))

		withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: "set -x FOO bar"}})
		inst := &Instance{
			ID:          "f2a-pane",
			Tool:        "codex",
			Title:       "f2a-pane",
			ProjectPath: project,
		}
		raw, embedded := inst.buildCodexCommandWithPrompt("codex", prompt)
		require.True(t, embedded)
		prepared, _, err := inst.prepareCommand(raw)
		require.NoError(t, err)

		sock := fmt.Sprintf("ad-f2a-%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
		ts := tmux.NewSession("f2a-pane", project)
		ts.SocketName = sock
		ts.RunCommandAsInitialProcess = true
		ts.LaunchEnv = []string{"PATH=" + os.Getenv("PATH")}
		ts.OptionOverrides = map[string]string{"remain-on-exit": "on"}
		t.Cleanup(func() {
			_ = ts.Kill()
			_ = exec.Command("tmux", "-L", sock, "kill-server").Run()
		})
		require.NoError(t, ts.Start(prepared))

		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			out, err := exec.Command("tmux", "-L", sock, "list-panes", "-t", ts.Name, "-F", "#{pane_dead}").Output()
			if err == nil && strings.TrimSpace(string(out)) == "1" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		paneOut, err := exec.Command("tmux", "-L", sock, "capture-pane", "-t", ts.Name, "-S", "-200", "-p").Output()
		require.NoError(t, err)
		require.NotContains(t, string(paneOut), instrSentinel, "instruction text must not appear in tmux pane")
		require.NotContains(t, string(paneOut), promptSentinel, "prompt text must not appear in tmux pane")

		gotArgv, err := os.ReadFile(argDump)
		require.NoError(t, err)
		parts := strings.Split(strings.TrimSuffix(string(gotArgv), "\x00"), "\x00")
		require.Len(t, parts, 4)
		require.Equal(t, "-c", parts[0])
		require.Equal(t, instructions+"\n\n"+inst.BuildIdentityPrompt(), tomlRoundTrip(t, parts[1]))
		require.Equal(t, "--", parts[2])
		require.Equal(t, prompt, parts[3])
	})
}

// F-2(b): Foreign-shell init_script syntax (fish/csh) runs in bash on staged
// launches; it may fail with a shell error, but must NEVER start Codex without
// its instructions.
func TestCodexStagedForeignInitScriptNeverStartsCodexWithoutInstructions(t *testing.T) {
	scripts := []struct {
		name       string
		initScript string
	}{
		{"fish_set_gx", "set -gx FOO bar"},
		{"csh_setenv", "setenv FOO bar"},
		{"fish_cmdsub", "set -x FOO (echo bar)"},
	}
	for _, shName := range []string{"bash", "fish", "csh", "tcsh"} {
		for _, sc := range scripts {
			t.Run(shName+"/"+sc.name, func(t *testing.T) {
				shPath, err := exec.LookPath(shName)
				if err != nil {
					t.Skip(shName + " not installed")
				}
				bin := remoteTestEnv(t)
				codexHome := t.TempDir()
				project := t.TempDir()
				t.Setenv("CODEX_HOME", codexHome)
				t.Setenv("SHELL", shPath)
				t.Setenv("TERM", "xterm")
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
				require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))
				writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), largeSpawnPrompt())

				record := remoteHarnessRecorder(t, bin, "codex")
				t.Setenv("RECORD", record)

				withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: sc.initScript}})
				inst := &Instance{
					ID:          "f2b-" + shName + "-" + sc.name,
					Tool:        "codex",
					Title:       "f2b",
					ProjectPath: project,
					LaunchShell: boolPtr(shName != "bash"),
				}
				raw := inst.buildCodexCommand("codex")
				prepared, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)

				cmd := exec.Command("bash", "-c", prepared)
				cmd.Dir = project
				out, runErr := cmd.CombinedOutput()
				require.Error(t, runErr, "expected foreign init_script %q to fail closed on %s; out=%q", sc.initScript, shName, string(out))
				require.NoFileExists(t, record, "Codex must NEVER start when init_script %q fails on %s", sc.initScript, shName)
			})
		}
	}
}

// F-2(c): csh (including tcsh-as-csh as on macOS and BSD csh) and tcsh must
// both get login semantics, and staged prompts containing newlines must survive.
func TestCodexStagedCshAndTcshLoginAndNewlinePrompt(t *testing.T) {
	t.Run("csh_and_tcsh_shape_and_login_semantics", func(t *testing.T) {
		for _, shName := range []string{"csh", "tcsh"} {
			t.Run(shName, func(t *testing.T) {
				remoteTestEnv(t)
				codexHome := t.TempDir()
				project := t.TempDir()
				t.Setenv("CODEX_HOME", codexHome)
				t.Setenv("SHELL", "/bin/"+shName)
				writeCodexDeveloperInstructions(t, codexHome, largeSpawnPrompt())

				inst := &Instance{
					ID:          "f2c-shape-" + shName,
					Tool:        "codex",
					Title:       "f2c",
					ProjectPath: project,
					LaunchShell: boolPtr(true),
				}
				raw := inst.buildCodexCommand("codex")
				wrapped := inst.wrapLaunchShell(raw)
				require.Contains(t, wrapped, "exec -a -"+shName,
					"%s must request login semantics via argv[0] -%s", shName, shName)
				require.NotContains(t, wrapped, " -il -c",
					"%s must not combine -l with -c", shName)
			})
		}
	})

	// Run real tcsh invoked as `csh` (macOS/Fedora/Arch layout), real `tcsh`,
	// and real `bsd-csh` (when available) with both login startup files and
	// a staged prompt containing embedded + trailing newlines.
	t.Run("real_shells_login_and_newline_staged_prompt", func(t *testing.T) {
		type shellVariant struct {
			name        string
			lookup      string
			baseAs      string
			expectLogin bool
		}
		variants := []shellVariant{
			{"tcsh_as_csh", "tcsh", "csh", true},
			{"tcsh", "tcsh", "tcsh", true},
			{"bsd_csh_as_csh", "bsd-csh", "csh", false},
		}
		for _, v := range variants {
			t.Run(v.name, func(t *testing.T) {
				realBin, err := exec.LookPath(v.lookup)
				if err != nil {
					t.Skip(v.lookup + " not installed")
				}
				bin := remoteTestEnv(t)
				shDir := t.TempDir()
				shPath := filepath.Join(shDir, v.baseAs)
				require.NoError(t, os.Symlink(realBin, shPath))

				codexHome := t.TempDir()
				project := t.TempDir()
				t.Setenv("CODEX_HOME", codexHome)
				t.Setenv("SHELL", shPath)
				t.Setenv("TERM", "xterm")
				// An exported variable named like a hand-off temporary must pass
				// through untouched and never receive the launch command.
				t.Setenv("c", "user-value")
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
				require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

				writeInstructions(t, os.Getenv("HOME"), ".login", "setenv FROM_LOGIN yes\n")
				writeInstructions(t, os.Getenv("HOME"), ".cshrc", "setenv FROM_CSHRC yes\n")

				instructions := largeSpawnPrompt() + "\nCSH_NL_OK\n"
				writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), instructions)

				envDump := filepath.Join(t.TempDir(), "env.txt")
				argDump := filepath.Join(t.TempDir(), "argv.txt")
				recorder := fmt.Sprintf("#!/bin/sh\nprintf 'LOGIN=%%s;CSHRC=%%s;LEAK=%%s;C=%%s' \"$FROM_LOGIN\" \"$FROM_CSHRC\" \"$_AD_LAUNCH\" \"$c\" > %s\nprintf '%%s\\0' \"$@\" > %s\n",
					shellescape.Quote(envDump), shellescape.Quote(argDump))
				require.NoError(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(recorder), 0o700))

				inst := &Instance{
					ID:          "f2c-" + v.name,
					Tool:        "codex",
					Title:       "f2c-" + v.name,
					ProjectPath: project,
					LaunchShell: boolPtr(true),
				}
				prompt := strings.Repeat("line with 'quotes' and $VAR\n", 200) + "\n\n"
				raw, embedded := inst.buildCodexCommandWithPrompt("codex", prompt)
				require.True(t, embedded)
				require.NotContains(t, raw, "\n", "staged prompt command must not contain a literal newline")

				prepared, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)
				require.Less(t, len(prepared), tmuxCommandLimitBytes)

				// systemd-run strips ${...} before the pane starts; confirm none exist.
				braced := regexp.MustCompile(`\$\{[^}]*\}`)
				require.Equal(t, prepared, braced.ReplaceAllString(prepared, ""),
					"prepared command must not contain ${...}")

				cmd := exec.Command("bash", "-c", prepared)
				cmd.Dir = project
				out, runErr := cmd.CombinedOutput()
				require.NoError(t, runErr, "staged newline prompt on %s failed: %s", v.name, string(out))
				require.Empty(t, string(out), "unexpected output: %q", string(out))

				gotEnv, err := os.ReadFile(envDump)
				require.NoError(t, err)
				wantLogin := ""
				if v.expectLogin {
					wantLogin = "yes"
				}
				require.Equal(t, "LOGIN="+wantLogin+";CSHRC=yes;LEAK=;C=user-value", string(gotEnv),
					"the hand-off must neither leak the launch command nor clobber an exported variable")

				gotArgv, err := os.ReadFile(argDump)
				require.NoError(t, err)
				parts := strings.Split(strings.TrimSuffix(string(gotArgv), "\x00"), "\x00")
				require.Len(t, parts, 4)
				require.Equal(t, "-c", parts[0])
				require.Equal(t, instructions+"\n\n"+inst.BuildIdentityPrompt(), tomlRoundTrip(t, parts[1]))
				require.Equal(t, "--", parts[2])
				require.Equal(t, prompt, parts[3])
			})
		}
	})
}

// F-3: codexLaunchFits must account for the real tmux session name (doubled
// when remain-on-exit is on) and -e LaunchEnv variables so real tmux never
// fails with "command too long" at, under, or over the budget.
func TestCodexLaunchBudgetIncludesTmuxNameRemainOnExitAndLaunchEnv(t *testing.T) {
	skipIfNoTmuxBinary(t)
	const inlineBudget = tmuxCommandLimitBytes - (3 << 10) // Reserve 3 KiB for tmux framing and fixed options.

	newPrivateTmux := func(t *testing.T, name, workDir string) *tmux.Session {
		t.Helper()
		sock := fmt.Sprintf("ad-f3-%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
		ts := tmux.NewSession(name, workDir)
		ts.SocketName = sock
		ts.RunCommandAsInitialProcess = true
		ts.LaunchEnv = nil
		t.Cleanup(func() {
			_ = ts.Kill()
			_ = exec.Command("tmux", "-L", sock, "kill-server").Run()
		})
		return ts
	}

	measureWrappedAndCwd := func(t *testing.T, inst *Instance, inline string) int {
		t.Helper()
		dir := inst.EffectiveWorkingDir()
		cwdBytes := len(tmux.FormatLiteral(dir)) + len(shellescape.Quote(dir))
		wrapped, _, err := inst.prepareCommand(inline)
		require.NoError(t, err)
		return len(wrapped) + cwdBytes
	}

	tuneInstructions := func(t *testing.T, inst *Instance, codexHome, project string, wantWrappedAndCwd int) string {
		t.Helper()
		prelude := inst.buildEnvSourceCommand()
		envPrefix := inst.agentDeckEnvAssignments(inst.Tool)
		if ch := inst.codexHomeToExport(); ch != "" {
			envPrefix += "CODEX_HOME=" + shellescape.Quote(ch) + " "
		}
		baseCmd := envPrefix + inst.resolveCodexCommand("codex") + inst.resolveCodexYoloFlag() + inst.resolveCodexModelFlag() + inst.resolveCodexReasoningEffortFlag()

		writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), strings.Repeat("a", 100))
		args0 := inst.identityNativeArgs("codex", codexHome)
		require.Len(t, args0, 2)
		b0 := measureWrappedAndCwd(t, inst, prelude+baseCmd+" "+shellescape.Quote(args0[0])+" "+shellescape.Quote(args0[1]))
		n := 100 + (wantWrappedAndCwd - b0)
		require.Greater(t, n, 10, "base command already exceeds target %d (b0=%d)", wantWrappedAndCwd, b0)
		for try := n - 8; try <= n+8; try++ {
			if try < 1 {
				continue
			}
			instr := strings.Repeat("a", try)
			writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), instr)
			args := inst.identityNativeArgs("codex", codexHome)
			if measureWrappedAndCwd(t, inst, prelude+baseCmd+" "+shellescape.Quote(args[0])+" "+shellescape.Quote(args[1])) == wantWrappedAndCwd {
				return instr
			}
		}
		t.Fatalf("could not tune instructions to exact wrapped+cwd=%d (b0=%d, n=%d)", wantWrappedAndCwd, b0, n)
		return ""
	}

	t.Run("long_title_3200B_real_tmux", func(t *testing.T) {
		bin := remoteTestEnv(t)
		_ = remoteHarnessRecorder(t, bin, "codex")
		codexHome := t.TempDir()
		project := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
		require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

		longTitle := strings.Repeat("t", 3200)
		ts := newPrivateTmux(t, longTitle, project)
		inst := &Instance{ID: "f3-title", Tool: "codex", Title: longTitle, ProjectPath: project, tmuxSession: ts}
		tuneInstructions(t, inst, codexHome, project, inlineBudget)

		raw := inst.buildCodexCommand("codex")
		require.Len(t, launchEnvFileNames(t), 1, "3200B tmux session name must trigger staging")
		prepared, _, err := inst.prepareCommand(raw)
		require.NoError(t, err)
		require.NoError(t, ts.Start(prepared), "real tmux must accept launch with 3200B session name")
	})

	t.Run("long_title_1500B_remain_on_exit_real_tmux", func(t *testing.T) {
		bin := remoteTestEnv(t)
		_ = remoteHarnessRecorder(t, bin, "codex")
		codexHome := t.TempDir()
		project := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
		require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

		longTitle := strings.Repeat("r", 1500)
		ts := newPrivateTmux(t, longTitle, project)
		ts.OptionOverrides = map[string]string{"remain-on-exit": "on"}
		inst := &Instance{ID: "f3-roe", Tool: "codex", Title: longTitle, ProjectPath: project, tmuxSession: ts}
		tuneInstructions(t, inst, codexHome, project, inlineBudget)

		raw := inst.buildCodexCommand("codex")
		require.Len(t, launchEnvFileNames(t), 1, "doubled tmux session name with remain-on-exit must trigger staging")
		prepared, _, err := inst.prepareCommand(raw)
		require.NoError(t, err)
		require.NoError(t, ts.Start(prepared), "real tmux must accept launch with 1500B name + remain-on-exit")
	})

	t.Run("many_launch_env_vars_3200B_real_tmux", func(t *testing.T) {
		bin := remoteTestEnv(t)
		_ = remoteHarnessRecorder(t, bin, "codex")
		codexHome := t.TempDir()
		project := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
		require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

		ts := newPrivateTmux(t, "short", project)
		var launchEnv []string
		for k := 0; k < 40; k++ {
			launchEnv = append(launchEnv, fmt.Sprintf("AD_EXTRA_VAR_%02d=%s", k, strings.Repeat("v", 65)))
		}
		ts.LaunchEnv = launchEnv
		inst := &Instance{ID: "f3-env", Tool: "codex", Title: "short", ProjectPath: project, tmuxSession: ts}
		tuneInstructions(t, inst, codexHome, project, inlineBudget)

		raw := inst.buildCodexCommand("codex")
		require.Len(t, launchEnvFileNames(t), 1, "3200B of -e LaunchEnv vars must trigger staging")
		prepared, _, err := inst.prepareCommand(raw)
		require.NoError(t, err)
		require.NoError(t, ts.Start(prepared), "real tmux must accept launch with 3200B of -e LaunchEnv vars")
	})

	t.Run("boundary_under_at_over_effective_budget_real_tmux", func(t *testing.T) {
		for _, delta := range []int{-1, 0, +1} {
			t.Run(fmt.Sprintf("delta=%+d", delta), func(t *testing.T) {
				bin := remoteTestEnv(t)
				_ = remoteHarnessRecorder(t, bin, "codex")
				codexHome := t.TempDir()
				project := t.TempDir()
				t.Setenv("CODEX_HOME", codexHome)
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
				require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
				require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))

				title := strings.Repeat("b", 1000)
				ts := newPrivateTmux(t, title, project)
				ts.OptionOverrides = map[string]string{"remain-on-exit": "on"}
				for k := 0; k < 20; k++ {
					ts.LaunchEnv = append(ts.LaunchEnv, fmt.Sprintf("AD_BOUND_%02d=%s", k, strings.Repeat("v", 60)))
				}
				inst := &Instance{ID: fmt.Sprintf("f3-b-%d", delta), Tool: "codex", Title: title, ProjectPath: project, tmuxSession: ts}

				lo, hi := 100, inlineBudget
				prelude := inst.buildEnvSourceCommand()
				envPrefix := inst.agentDeckEnvAssignments(inst.Tool)
				if ch := inst.codexHomeToExport(); ch != "" {
					envPrefix += "CODEX_HOME=" + shellescape.Quote(ch) + " "
				}
				baseCmd := envPrefix + inst.resolveCodexCommand("codex")
				for lo < hi {
					mid := (lo + hi + 1) / 2
					writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), strings.Repeat("a", mid))
					args := inst.identityNativeArgs("codex", codexHome)
					inline := prelude + baseCmd + " " + shellescape.Quote(args[0]) + " " + shellescape.Quote(args[1])
					if inst.buildCodexCommand("codex") == inline {
						lo = mid
					} else {
						hi = mid - 1
					}
				}
				// Discard files staged by the search before checking the actual launch.
				removeLaunchEnvFiles(inst.ID)
				writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), strings.Repeat("a", lo))
				argsAt := inst.identityNativeArgs("codex", codexHome)
				wrappedAt := measureWrappedAndCwd(t, inst, prelude+baseCmd+" "+shellescape.Quote(argsAt[0])+" "+shellescape.Quote(argsAt[1]))
				require.Less(t, wrappedAt, inlineBudget-3000,
					"effective budget must subtract 2*len(ts.Name) + LaunchEnv overhead (wrappedAt=%d)", wrappedAt)

				writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), strings.Repeat("a", lo+delta))
				raw := inst.buildCodexCommand("codex")
				if delta <= 0 {
					require.Empty(t, launchEnvFileNames(t), "delta=%+d must stay inline", delta)
				} else {
					require.Len(t, launchEnvFileNames(t), 1, "delta=%+d must stage override", delta)
				}
				prepared, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)
				require.NoError(t, ts.Start(prepared), "real tmux must succeed at delta=%+d", delta)
			})
		}
	})
}

// Short Codex launches under bash, zsh and sh keep the plain wrapper byte for
// byte. fish, csh and tcsh hand the same command to bash (#3765).
func TestCodexShortAndOtherHarnessLaunchShellParity(t *testing.T) {
	remoteTestEnv(t)
	codexHome := t.TempDir()
	project := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	require.NoError(t, os.MkdirAll(filepath.Join(project, ".git"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(project, ".codex"), 0o700))
	require.NoError(t, PreAcceptCodexTrust(GetCodexConfigPath(codexHome), project))
	writeCodexDeveloperInstructions(t, filepath.Join(project, ".codex"), "short rule")

	for _, tc := range []struct {
		shell string
		init  string
	}{
		{"/bin/bash", "export A=1; export B=2"},
		{"/usr/bin/zsh", "export A=1; export B=2"},
		{"/bin/sh", "export A=1; export B=2"},
		{"/usr/bin/fish", "export A=1; export B=2"},
		{"/bin/csh", "export A=1; export B=2"},
		{"/bin/tcsh", "export A=1; export B=2"},
	} {
		t.Run(filepath.Base(tc.shell), func(t *testing.T) {
			t.Setenv("SHELL", tc.shell)
			withConfig(t, &UserConfig{Shell: ShellSettings{InitScript: tc.init}})
			inst := &Instance{
				ID:          "parity-" + filepath.Base(tc.shell),
				Tool:        "codex",
				Title:       "parity",
				ProjectPath: project,
				LaunchShell: boolPtr(true),
			}
			raw := inst.buildCodexCommand("codex")
			require.Empty(t, launchEnvFileNames(t))
			wrapped := inst.wrapLaunchShell(raw)
			escaped := strings.ReplaceAll(raw, "'", "'\"'\"'")
			want := fmt.Sprintf("%s -il -c '%s'", tc.shell, escaped)
			if filepath.Base(tc.shell) == "bash" {
				want = fmt.Sprintf("%s -il -c 'if [ -f ~/.bashrc ]; then source ~/.bashrc; fi; %s'", tc.shell, escaped)
			}
			switch filepath.Base(tc.shell) {
			case "fish":
				want = tc.shell + ` -il -c 'exec bash -c "$argv[1]"' ` + shellescape.Quote(raw)
			case "csh", "tcsh":
				require.Contains(t, wrapped, "exec -a -"+filepath.Base(tc.shell))
				require.Contains(t, wrapped, " bash "+shellescape.Quote(raw)+" "+tc.shell+" -i -c ")
				require.NotContains(t, wrapped, " -il ")
				return
			}
			require.Equal(t, want, wrapped)
		})
	}
}

// The inline budget must measure the wrapper that is really sent, which is
// longer for fish, csh and tcsh than for bash.
func TestCodexInlineBudgetCountsShellHandoff(t *testing.T) {
	const inlineBudget = tmuxCommandLimitBytes - (3 << 10)
	for _, shell := range []string{"/bin/bash", "/usr/bin/fish", "/bin/csh", "/bin/tcsh"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			remoteTestEnv(t)
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			t.Setenv("SHELL", shell)
			inst := &Instance{ID: "budget", Tool: "codex", Title: "b", ProjectPath: t.TempDir(), LaunchShell: boolPtr(true)}
			largest, staged := 0, false
			for n := 6000; n <= 13000 && !staged; n += 50 {
				writeCodexDeveloperInstructions(t, home, strings.Repeat("a", n))
				raw := inst.buildCodexCommand("codex")
				if staged = strings.Contains(raw, "_ad_codex_override"); staged {
					break
				}
				prepared, _, err := inst.prepareCommand(raw)
				require.NoError(t, err)
				largest = len(prepared) + 2*len(inst.ProjectPath)
				require.LessOrEqual(t, largest, inlineBudget)
			}
			require.True(t, staged, "the sweep must cross the budget")
			require.Greater(t, largest, inlineBudget-200, "staging must not start early")
		})
	}
}
