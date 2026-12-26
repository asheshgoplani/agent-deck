package session

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
)

func (i *Instance) buildPiForkCommandForTarget(target *Instance, baseCommand string) (string, error) {
	if target == nil {
		return "", fmt.Errorf("cannot build Pi fork command: target instance is nil")
	}
	if !i.CanForkPi() {
		return "", fmt.Errorf("cannot fork: no Agent Deck Pi session directory")
	}

	envPrefix := target.buildEnvSourceCommand()
	cmd := strings.TrimSpace(baseCommand)
	if cmd == "" {
		cmd = "pi"
	}

	parentSessionDir := piAgentDeckSessionDirExpr(i.ID)
	sessionDir := piAgentDeckSessionDirExpr(target.ID)
	quotedInstanceID := shellescape.Quote(target.ID)
	quotedProfile := shellescape.Quote(sessionProfileEnvValue())

	return envPrefix + fmt.Sprintf(
		"parent_session_dir=%s; session_dir=%s; mkdir -p \"$session_dir\" && source_file=$(find \"$parent_session_dir\" -type f -name '*.jsonl' -exec ls -t {} + 2>/dev/null | head -n 1); if [ -z \"$source_file\" ]; then echo \"No Pi session file found in $parent_session_dir\" >&2; exit 1; fi; AGENTDECK_INSTANCE_ID=%s AGENTDECK_PROFILE=%s %s%s --fork \"$source_file\" --session-dir \"$session_dir\"%s",
		parentSessionDir,
		sessionDir,
		quotedInstanceID,
		quotedProfile,
		target.piSocketLaunchPrefix(cmd),
		cmd,
		target.piIdentityFlag(),
	), nil
}

// SupportsNativeFork reports whether tool has a concrete native fork
// dispatcher. Keep CLI/API capability gates routed through this helper so a
// newly supported tool cannot be admitted by Instance.CanFork while remaining
// rejected or hidden at another surface.
func SupportsNativeFork(tool string) bool {
	tool = CanonicalToolName(tool)
	return IsClaudeCompatible(tool) || tool == "pi" || tool == "opencode" ||
		IsCodexCompatible(tool) || tool == "omp" || tool == "antigravity"
}

// CanFork returns true if this session currently has the source state needed
// by its native fork implementation.
func (i *Instance) CanFork() bool {
	return i.CanForkWith(i.DisplayFieldsThreadSafe())
}

// CanForkWith is CanFork decided on f, a copy of the session's fields taken
// under its lock (DisplayFieldsThreadSafe, or the TUI's non-blocking copy),
// so the tool, session ids and path SetField writes under that lock are
// never read live (#3639).
func (i *Instance) CanForkWith(f DisplayFields) bool {
	// Gemini CLI doesn't support forking
	if f.Tool == "gemini" {
		return false
	}

	// Antigravity CLI sessions fork from a bound or explicit --conversation ID
	// via `agy --conversation <id>` + `/fork`.
	if f.Tool == "antigravity" {
		return i.canForkAntigravity(f)
	}

	// DeepSeek Harness 0.1.0-rc.6 has no fork/branch command: the launcher owns
	// --profile/--patch/the dumps, and neither shipped app exposes one. Falling
	// through to the Claude branch below would also return false, but only by
	// accident (empty ClaudeSessionID) — say it explicitly so a future Claude
	// change cannot silently start offering a fork dsh cannot perform.
	if f.Tool == "deepseek" {
		return false
	}

	// OpenCode sessions can fork if session ID is recent
	if f.Tool == "opencode" {
		return i.canForkOpenCode(f)
	}

	// Pi sessions fork by source JSONL path under Agent Deck's per-instance
	// Pi session directory. The launch command validates that a JSONL exists.
	if f.Tool == "pi" {
		return i.canForkPi(f.Tool)
	}

	// omp sessions fork by source JSONL path under Agent Deck's per-instance
	// omp session directory, identical shape to Pi's fork gate.
	if f.Tool == "omp" {
		return i.canForkOMP(f.Tool)
	}

	// Codex-compatible sessions fork via `codex fork <sid>`, gated on a
	// flushed on-disk rollout (same invariant as `codex resume`).
	if IsCodexCompatible(f.Tool) {
		return i.canForkCodex(f)
	}

	// Claude sessions can fork if the session ID was detected recently, or if
	// its transcript is on disk: a fork is `claude --resume <id>
	// --fork-session`, which needs the transcript, not a fresh detection.
	// #3032: a one-shot CLI never refreshes ClaudeDetectedAt for a session that
	// already has an id, so the clock alone refused every session older than
	// five minutes.
	if f.ClaudeSessionID == "" {
		return false
	}
	if time.Since(i.ClaudeDetectedAt) < 5*time.Minute {
		return true
	}
	return i.claudeForkTranscriptOnDisk(f)
}

// claudeForkTranscriptOnDisk reports whether this session's Claude transcript
// sits where the fork's `claude --resume` looks for it: the instance's own
// config dir, under the project dir Claude derives from ProjectPath or
// EffectiveWorkingDir. Only exact paths are stat'ed (no projects/* glob, no
// global config-dir fallback): CanFork runs on TUI render and web snapshot
// paths. Remote (--ssh) sessions have no local transcript, so the clock alone
// still decides for them; non-Claude tools never get here with a Claude id
// that matters.
func (i *Instance) claudeForkTranscriptOnDisk(f DisplayFields) bool {
	if !IsClaudeCompatible(f.Tool) || !i.TranscriptIsResolvableLocally() {
		return false
	}
	workDir := f.ProjectPath
	if i.MultiRepoEnabled && i.MultiRepoTempDir != "" {
		workDir = i.MultiRepoTempDir
	}
	return exactClaudeTranscriptPath(GetClaudeConfigDirForFields(i, f), f.ProjectPath, f.ClaudeSessionID, workDir) != ""
}

// CanForkPi returns true if this Pi session can be forked by Agent Deck.
func (i *Instance) CanForkPi() bool {
	return i.canForkPi(i.GetToolThreadSafe())
}

func (i *Instance) canForkPi(tool string) bool {
	if tool != "pi" || i.ID == "" {
		return false
	}
	// For local non-sandboxed Pi sessions, require an actual source JSONL so
	// CLI/TUI fork attempts fail before creating an immediately-dead child tmux
	// pane. Remote/sandboxed sessions use target-side $HOME, which this process
	// cannot inspect, so the launch command performs the runtime validation.
	if i.SSHHost == "" && !i.IsSandboxed() {
		return i.hasLocalPiSessionFile()
	}
	return true
}

func (i *Instance) hasLocalPiSessionFile() bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	sessionDir := sandboxguard.MustHome("Pi instance session dir (~/.pi/agent-deck)", filepath.Join(home, ".pi", "agent-deck", i.ID))
	found := false
	_ = filepath.WalkDir(sessionDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".jsonl") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// Fork returns the command to create a forked Claude session
// Uses capture-resume pattern: starts fork in print mode to get new session ID,
// stores in tmux environment, then resumes interactively
// Deprecated: Use ForkWithOptions instead
func (i *Instance) Fork(newTitle, newGroupPath string) (string, error) {
	return i.ForkWithOptions(newTitle, newGroupPath, nil)
}

// ForkWithOptions returns the command to create a forked Claude session with custom options
// Uses capture-resume pattern: starts fork in print mode to get new session ID,
// stores in tmux environment, then resumes interactively
func (i *Instance) ForkWithOptions(newTitle, newGroupPath string, opts *ClaudeOptions) (string, error) {
	projectPath := i.ProjectPath
	if opts != nil && opts.WorkDir != "" {
		projectPath = opts.WorkDir
	}
	target := NewInstance(newTitle, projectPath)
	target.Account = i.Account
	if newGroupPath != "" {
		target.GroupPath = newGroupPath
	} else {
		target.GroupPath = i.GroupPath
	}
	target.tmuxSession.SetGroupPath(target.GroupPath)
	target.Tool = "claude"

	return i.buildClaudeForkCommandForTarget(target, opts)
}

func (i *Instance) buildClaudeForkCommandForTarget(target *Instance, opts *ClaudeOptions) (string, error) {
	if target == nil {
		return "", fmt.Errorf("cannot build fork command: target instance is nil")
	}

	if !i.CanFork() {
		return "", fmt.Errorf("cannot fork: no active Claude session")
	}

	// #1815: a fork is a `--resume <source id> --fork-session`, so it needs
	// the same identity verification as any other resume — forking a
	// transcript this session does not own would clone another session's
	// context (and its authority) into a new pane.
	if decision := i.resumeIdentityAllowed(i.ClaudeSessionID); !decision.Allow {
		i.logResumeRefusal(i.ClaudeSessionID, "fork_"+decision.Reason)
		return "", fmt.Errorf("cannot fork: conversation id %q is not verified as this session's own (%s)",
			i.ClaudeSessionID, decision.Reason)
	}

	workDir := target.ProjectPath

	// A local fork needs the same gateway as its source. It keeps the
	// source's command as written for restart, separate from the one-shot
	// fork selectors.
	var wrapper string
	if !i.identityRunsElsewhere() && !target.identityRunsElsewhere() {
		wrapper = i.claudeLaunchWrapper(i.Command)
	}
	claudeCmd := wrapper
	if wrapper == "" {
		claudeCmd = forkClaudeCommand(target)
	} else {
		target.Command = i.Command
	}
	bashExportPrefix := target.buildBashExportPrefix(wrapper == "" && claudeCmd != "claude")

	// If no options provided, use defaults from config
	if opts == nil {
		userConfig, _ := LoadUserConfig()
		opts = NewClaudeOptions(userConfig)
	}

	// Build extra flags from options (for fork, we use ToArgsForFork which excludes session mode)
	launchName := target.ClaudeLaunchName()
	if extraArgsSupplyName(i.ExtraArgs) || extraArgsSelectSession(i.claudeExtraArgsForCommand()) {
		launchName = ""
	}
	extraFlags := i.buildClaudeExtraFlagsWithName(opts, launchName)
	// The flags above are the parent's; the fork must carry its OWN identity
	// block (its id, title and parent), not the parent's, and an SSH or
	// sandboxed parent's inline flag means nothing in the local fork.
	if parentFlag := i.claudeIdentityFlag(); parentFlag != "" {
		extraFlags = strings.Replace(extraFlags, " "+parentFlag, "", 1)
	}
	if targetFlag := target.claudeIdentityFlag(); targetFlag != "" {
		extraFlags += " " + targetFlag
	}
	// #3359: no env prelude here. Start() puts the launch path's own prelude
	// (buildEnvSourceCommand) in front of this command when it runs it
	// (consumeClaudeForkStartCommand), built then, once, for the instance as
	// it is at start. That prelude carries the identity export an SSH/sandboxed
	// fork's inline identity flag expands.

	// Pre-generate UUID for forked session to avoid shell uuidgen dependency.
	// CLAUDE_SESSION_ID is propagated via host-side SetEnvironment after tmux start.
	// Use `exec` before claude so that when this compound command is wrapped
	// in `bash -c` (for fish compatibility), claude replaces the bash process,
	// enabling proper job control (Ctrl+Z suspend / fg resume).
	forkUUID := generateUUID()
	target.ClaudeSessionID = forkUUID
	// #1815: minted for the fork target — vouched ownership.
	target.markClaudeSessionIDVerified()
	// LOC-7: workDir (a project or branch-derived worktree path) and the parent
	// id are quoted, not spliced into the shell: a single quote in either used
	// to break out and run shell. shellQuote keeps the `cd '<path>'` form for
	// ordinary paths; shellescape leaves an ordinary id bare.
	cmd := fmt.Sprintf(
		`cd %s && `+
			`%sexec %s%s --session-id "%s" --resume %s --fork-session%s`,
		shellQuote(workDir),
		bashExportPrefix, claudeExecEnvPrefix(target), claudeCmd, forkUUID, shellescape.Quote(i.ClaudeSessionID), extraFlags)
	cmd, err := i.applyWrapper(cmd)
	if err != nil {
		return "", err
	}

	return cmd, nil
}

// forkClaudeCommand returns the Claude command a fork of target execs: the
// command GetClaudeCommandForInstance resolves when its first word (after any
// VAR=value prefixes) is an executable, else the literal "claude". An alias
// such as "cdw" does not exist in the non-interactive `bash -c` the fork runs
// under. An SSH or sandboxed target runs the command elsewhere, where a local
// lookup says nothing, so it keeps "claude".
//
// The lookup runs in agent-deck's own environment and working directory, not
// the pane's: the fork runs after `cd <workdir>`, and env_file and
// [shell].env_files can change its PATH. A relative path such as
// ./bin/wrapper is therefore checked against agent-deck's cwd. A command only
// the pane's PATH provides falls back to "claude", and one only agent-deck's
// PATH provides is not found when the pane runs it.
//
// A command with leading assignments is returned behind `env`: it is spliced
// after `exec`, and `exec FLAG=1 wrapper` makes bash look for a program named
// "FLAG=1". `exec env FLAG=1 wrapper` sets the variables and runs the wrapper,
// the same shape a fresh start's `exec env -u TELEGRAM_* <command>` takes.
func forkClaudeCommand(target *Instance) string {
	if target.identityRunsElsewhere() {
		return "claude"
	}
	cmd := GetClaudeCommandForInstance(target)
	if cmd == "claude" {
		return cmd
	}
	words, ok := shellwords.Split(cmd)
	if !ok {
		return "claude"
	}
	// isShellEnvAssignment, not stripLeadingEnvAssignments: the hook helper
	// refuses any word containing a path separator, so it would leave
	// CLAUDE_CONFIG_DIR=/tmp/account in command position.
	assignments := 0
	for assignments < len(words) && isShellEnvAssignment(words[assignments]) {
		assignments++
	}
	words = words[assignments:]
	if len(words) == 0 {
		return "claude"
	}
	if _, err := exec.LookPath(words[0]); err != nil {
		return "claude"
	}
	if assignments > 0 {
		return "env " + cmd
	}
	return cmd
}

// GetActualWorkDir returns the actual working directory from tmux, or falls back to ProjectPath
func (i *Instance) GetActualWorkDir() string {
	if i.tmuxSession != nil {
		if workDir := i.tmuxSession.GetWorkDir(); workDir != "" {
			return workDir
		}
	}
	return i.ProjectPath
}

// CreateForkedInstance creates a new Instance configured for forking
// Deprecated: Use CreateForkedInstanceWithOptions instead
func (i *Instance) CreateForkedInstance(newTitle, newGroupPath string) (*Instance, string, error) {
	return i.CreateForkedInstanceWithOptions(newTitle, newGroupPath, nil)
}

// CreateForkedInstanceWithOptions creates a new Instance configured for forking with custom options
func (i *Instance) CreateForkedInstanceWithOptions(
	newTitle, newGroupPath string,
	opts *ClaudeOptions,
) (*Instance, string, error) {
	return i.createForkedClaudeInstance(newTitle, newGroupPath, opts, ForkParent{})
}

// ForkParent names the session a fork is nested under. The zero value is a
// root fork.
type ForkParent struct {
	SessionID   string
	ProjectPath string
}

func (p ForkParent) applyTo(inst *Instance) {
	if p.SessionID != "" {
		inst.SetParentWithPath(p.SessionID, p.ProjectPath)
	}
}

// inheritForkModel gives a fork the source session's own model (one picked
// with `session command /model` or `session set model`) unless the fork was
// given a model explicitly (ClaudeOptions.ModelExplicit), so a fork does not
// revert to the launch or default model. A Model filled from
// [claude].default_model (NewClaudeOptions, as `session fork -w` builds its
// options) is not explicit. opts is copied, never modified.
func inheritForkModel(source *Instance, opts *ClaudeOptions) *ClaudeOptions {
	model := source.LaunchModelID()
	if model == "" || (opts != nil && opts.ModelExplicit && strings.TrimSpace(opts.Model) != "") {
		return opts
	}
	var out ClaudeOptions
	if opts != nil {
		out = *opts
	} else {
		userConfig, _ := LoadUserConfig()
		out = *NewClaudeOptions(userConfig)
	}
	out.Model = model
	return &out
}

// SandboxForkOptions returns the options for forking i into a sandbox. Only
// the fork of a one-word Claude wrapper must know it runs in a sandbox before
// its command is built, so it never inherits the host wrapper; every other
// fork gets opts unchanged and its sandbox afterwards, as before.
func (i *Instance) SandboxForkOptions(opts *ClaudeOptions, image string) *ClaudeOptions {
	if i.claudeLaunchWrapper(i.Command) == "" {
		return opts
	}
	var out ClaudeOptions
	if opts != nil {
		out = *opts
	} else {
		userConfig, _ := LoadUserConfig()
		out = *NewClaudeOptions(userConfig)
	}
	out.ForkSandbox = NewSandboxConfig(image)
	return &out
}

func (i *Instance) createForkedClaudeInstance(
	newTitle, newGroupPath string,
	opts *ClaudeOptions,
	parent ForkParent,
) (*Instance, string, error) {
	// Create new instance - use worktree path if provided, otherwise parent's project path
	projectPath := i.ProjectPath
	if opts != nil && opts.WorkDir != "" {
		projectPath = opts.WorkDir
	}
	forked := NewInstance(newTitle, projectPath)
	if opts != nil {
		forked.Sandbox = opts.ForkSandbox
	}
	forked.InstructionsFiles = append([]string(nil), i.InstructionsFiles...) // #3206: a fork keeps its source's instruction files
	forked.Account = i.Account
	if newGroupPath != "" {
		forked.GroupPath = newGroupPath
	} else {
		forked.GroupPath = i.GroupPath
	}
	forked.tmuxSession.SetGroupPath(forked.GroupPath)
	forked.Tool = "claude"
	if IsClaudeCompatible(i.Tool) {
		forked.Tool = i.Tool
	}
	forked.Wrapper = i.Wrapper

	// #1407: persist the parent's ExtraArgs onto the fork record. The baked
	// one-shot fork command below inherits them implicitly via the builder
	// (which reads the PARENT's ExtraArgs), but without persisting them on
	// the fork they silently drop on the fork's first restart
	// (buildClaudeResumeCommand reads the fork's own ExtraArgs) and a
	// fork-of-a-fork never sees them at all. Mirrors how ClaudeOptions are
	// persisted via SetClaudeOptions further down. Copied, not aliased.
	// Never the parent's session selectors (a stale fork pair would
	// make the fork's own restarts fork the grandparent).
	if args := i.claudeExtraArgsForCommand(); len(args) > 0 {
		forked.ExtraArgs = append([]string(nil), args...)
	}

	// The parent is set before the one-shot command is baked: the launch env
	// depends on it (a parented Claude session starts with prompt
	// suggestions off), and Start() runs the baked command verbatim.
	parent.applyTo(forked)
	markForkOf(forked, i) // #3639: the fork remembers its origin

	opts = inheritForkModel(i, opts)
	cmd, err := i.buildClaudeForkCommandForTarget(forked, opts)
	if err != nil {
		return nil, "", err
	}
	if forked.Command != "" {
		forked.ForkStartCommand = cmd
	} else {
		forked.Command = cmd
	}
	// #745: flag Start() to run cmd verbatim. Without this, Start() rebuilds
	// the command through buildClaudeResumeCommand and silently drops
	// --resume <parent-id> / --fork-session because the brand-new fork UUID
	// has no JSONL on disk yet.
	forked.IsForkAwaitingStart = true

	// Store options in the new instance for persistence
	if opts != nil {
		if err := forked.SetClaudeOptions(opts); err != nil {
			// Log but don't fail - options are not critical for fork
			sessionLog.Warn("set_claude_options_failed", slog.String("error", err.Error()))
		}
		// Copy transient worktree fields to the forked instance
		if opts.WorktreePath != "" {
			forked.WorktreePath = opts.WorktreePath
			forked.WorktreeRepoRoot = opts.WorktreeRepoRoot
			forked.WorktreeBranch = opts.WorktreeBranch
		}
	}

	return forked, cmd, nil
}

// CreateForkedInstanceForTool creates a forked instance using the correct
// tool-specific fork implementation. opts is the shared fork carrier for
// worktree fields; non-Claude tool options continue to come from global config.
func (i *Instance) CreateForkedInstanceForTool(newTitle, newGroupPath string, opts *ClaudeOptions) (*Instance, string, error) {
	return i.CreateForkedInstanceForToolUnder(newTitle, newGroupPath, opts, ForkParent{})
}

// CreateForkedInstanceForToolUnder is CreateForkedInstanceForTool for a fork
// nested under parent. A Claude fork gets the parent before its one-shot
// command is built, so its first start already carries the parented launch
// env; the other tools' fork commands do not depend on the parent.
func (i *Instance) CreateForkedInstanceForToolUnder(newTitle, newGroupPath string, opts *ClaudeOptions, parent ForkParent) (*Instance, string, error) {
	var (
		forked *Instance
		cmd    string
		err    error
	)
	switch {
	case i.Tool == "opencode":
		workDir := i.ProjectPath
		repoRoot := ""
		branch := ""
		if opts != nil && opts.WorkDir != "" {
			workDir = opts.WorkDir
			repoRoot = opts.WorktreeRepoRoot
			branch = opts.WorktreeBranch
		}
		forked, cmd, err = i.CreateForkedOpenCodeInstanceWithOptionsAndWorkDir(newTitle, newGroupPath, nil, workDir, repoRoot, branch)
	case i.Tool == "pi":
		forked, cmd, err = i.CreateForkedPiInstanceWithOptions(newTitle, newGroupPath, opts)
	case i.Tool == "omp":
		forked, cmd, err = i.CreateForkedOMPInstanceWithOptions(newTitle, newGroupPath, opts)
	case IsCodexCompatible(i.Tool):
		forked, cmd, err = i.CreateForkedCodexInstanceWithOptions(newTitle, newGroupPath, opts)
	case i.Tool == "antigravity":
		forked, cmd, err = i.CreateForkedAntigravityInstanceWithOptions(newTitle, newGroupPath, opts)
	default:
		return i.createForkedClaudeInstance(newTitle, newGroupPath, opts, parent)
	}
	if err == nil {
		parent.applyTo(forked)
		markForkOf(forked, i) // #3639: the fork remembers its origin
	}
	return forked, cmd, err
}

// CreateForkedPiInstance creates a new Instance configured for forking a Pi session.
// Deprecated: Use CreateForkedPiInstanceWithOptions instead.
func (i *Instance) CreateForkedPiInstance(newTitle, newGroupPath string) (*Instance, string, error) {
	return i.CreateForkedPiInstanceWithOptions(newTitle, newGroupPath, nil)
}

// CreateForkedPiInstanceWithOptions creates a new Instance configured for forking a Pi session.
// The opts parameter is accepted for the shared fork worktree flow; only WorkDir
// and Worktree* fields are consumed for Pi.
func (i *Instance) CreateForkedPiInstanceWithOptions(
	newTitle, newGroupPath string,
	opts *ClaudeOptions,
) (*Instance, string, error) {
	projectPath := i.ProjectPath
	if opts != nil && opts.WorkDir != "" {
		projectPath = opts.WorkDir
	}

	forked := NewInstance(newTitle, projectPath)
	forked.InstructionsFiles = append([]string(nil), i.InstructionsFiles...) // #3206: a fork keeps its source's instruction files
	if newGroupPath != "" {
		forked.GroupPath = newGroupPath
	} else {
		forked.GroupPath = i.GroupPath
	}
	forked.tmuxSession.SetGroupPath(forked.GroupPath)
	forked.Tool = "pi"
	forked.Wrapper = i.Wrapper

	baseCommand := strings.TrimSpace(i.Command)
	if baseCommand == "" {
		baseCommand = "pi"
	}
	forked.Command = baseCommand

	cmd, err := i.buildPiForkCommandForTarget(forked, baseCommand)
	if err != nil {
		return nil, "", err
	}
	forked.ForkStartCommand = cmd
	forked.IsForkAwaitingStart = true

	if opts != nil && opts.WorktreePath != "" {
		forked.WorktreePath = opts.WorktreePath
		forked.WorktreeRepoRoot = opts.WorktreeRepoRoot
		forked.WorktreeBranch = opts.WorktreeBranch
	}

	return forked, cmd, nil
}

// RebuildForkForSandbox recomputes forked's start command after the caller gave
// it a sandbox, for the tools whose command depends on that; the command was
// built before the fork had one. A codex fork with instruction files would
// otherwise point at an identity file on this host, or read its staged copy
// there, and neither exists in the container.
func (i *Instance) RebuildForkForSandbox(forked *Instance) error {
	switch {
	case forked.Tool == "pi":
		return i.RebuildPiForkCommand(forked)
	case IsCodexCompatible(forked.Tool) && len(forked.InstructionsFiles) > 0:
		cmd, err := i.buildCodexForkCommandForTarget(forked, forked.Command)
		if err != nil {
			return err
		}
		forked.ForkStartCommand = cmd
	}
	return nil
}

// RebuildPiForkCommand recomputes forked's start command after the caller changed
// what a launch exports (a fork given a sandbox after it was created): a sandboxed
// pi never exports the host socket, and the flag is recorded false.
func (i *Instance) RebuildPiForkCommand(forked *Instance) error {
	baseCommand := strings.TrimSpace(i.Command)
	if baseCommand == "" {
		baseCommand = "pi"
	}
	cmd, err := i.buildPiForkCommandForTarget(forked, baseCommand)
	if err != nil {
		return err
	}
	forked.ForkStartCommand = cmd
	return nil
}

// CanForkCodex reports whether this Codex session can be forked. Forkability
// requires a flushed on-disk rollout for the captured session id — the same
// invariant buildCodexCommand uses to gate `codex resume` (#756). `codex fork`
// is a newer codex CLI subcommand; if the installed binary predates it the
// launched command fails into a recoverable error state.
func (i *Instance) CanForkCodex() bool {
	return i.canForkCodex(i.DisplayFieldsThreadSafe())
}

func (i *Instance) canForkCodex(f DisplayFields) bool {
	if !IsCodexCompatible(f.Tool) || f.CodexSessionID == "" {
		return false
	}
	sessionID, err := normalizeToolSessionID(FieldCodexSessionID, f.CodexSessionID)
	return err == nil && sessionID != "" && sessionID == strings.TrimSpace(f.CodexSessionID) && codexRolloutExistsInHome(sessionID, i.codexHomeForCommand(i.resolveCodexCommand(f.Command)))
}

// buildCodexForkCommandForTarget builds the one-time `codex fork <parent-sid>`
// launch command for a forked codex instance. Mirrors buildCodexCommand's resume
// path (instance.go:1374) but uses `fork`, which clones the parent transcript into
// a new thread with a fresh id while leaving the parent intact.
func (i *Instance) buildCodexForkCommandForTarget(target *Instance, baseCommand string) (string, error) {
	if !i.CanForkCodex() {
		return "", fmt.Errorf("cannot fork: no resumable Codex session")
	}
	prelude := target.buildEnvSourceCommand()
	// Shell-quote the injected env values: target.Title is user-editable and could
	// contain shell metacharacters (e.g. $(...) or backticks), and custom Codex-tool
	// identities are config-defined — keep the generated fork command injection-safe.
	envPrefix := target.agentDeckEnvAssignments(target.Tool)
	yoloFlag := target.resolveCodexYoloFlag()
	modelFlag := target.resolveCodexModelFlag()
	reasoningFlag := target.resolveCodexReasoningEffortFlag()
	command := target.resolveCodexCommand(baseCommand)
	if codexHome := target.codexHomeToExport(); codexHome != "" {
		if err := os.MkdirAll(codexHome, 0o755); err != nil {
			sessionLog.Warn("codex_home_mkdir_failed",
				slog.String("path", codexHome),
				slog.String("error", err.Error()))
		}
		envPrefix += "CODEX_HOME=" + shellescape.Quote(codexHome) + " "
	}
	// A codex fork's first spawn carries only AGENTDECK_IDENTITY_FILE, no
	// developer_instructions (its later restarts do carry them). A fork with
	// instruction files (#3206) gets the override on this spawn too, so its
	// standing instructions reach the model from the start; without them the
	// command is unchanged.
	invocation := envPrefix + command + yoloFlag + modelFlag + reasoningFlag
	suffix := " fork " + shellescape.Quote(i.CodexSessionID)
	if len(target.InstructionsFiles) > 0 {
		return target.withLaunchIdentity("codex", target.codexHomeForCommand(command), prelude, invocation, suffix), nil
	}
	target.codexLaunch = codexLaunchState{}
	pruneLaunchEnvKind(target.ID, launchEnvKindCodex)
	return prelude + invocation + suffix, nil
}

// CreateForkedCodexInstanceWithOptions creates a forked Codex instance. Mirrors
// CreateForkedPiInstanceWithOptions: opts is the shared worktree carrier (only
// WorkDir/Worktree* consumed); launch is deferred via ForkStartCommand.
func (i *Instance) CreateForkedCodexInstanceWithOptions(
	newTitle, newGroupPath string,
	opts *ClaudeOptions,
) (*Instance, string, error) {
	projectPath := i.ProjectPath
	if opts != nil && opts.WorkDir != "" {
		projectPath = opts.WorkDir
	}

	forked := NewInstance(newTitle, projectPath)
	forked.InstructionsFiles = append([]string(nil), i.InstructionsFiles...) // #3206: a fork keeps its source's instruction files
	if newGroupPath != "" {
		forked.GroupPath = newGroupPath
	} else {
		forked.GroupPath = i.GroupPath
	}
	forked.tmuxSession.SetGroupPath(forked.GroupPath)
	forked.Tool = i.Tool
	forked.Wrapper = i.Wrapper
	// #1929: a fork runs against the parent's thread, so it must run under the
	// parent's account. Without this the fork resolves its own codex home
	// through the default chain and `codex fork <parent-sid>` cannot find the
	// rollout, which lives under the account's home — the fork starts empty and
	// the account selection is lost from the record too.
	forked.Account = i.Account

	baseCommand := strings.TrimSpace(i.Command)
	if baseCommand == "" {
		baseCommand = "codex"
	}
	forked.Command = baseCommand
	if parentOpts := i.GetCodexOptions(); parentOpts != nil && parentOpts.ReasoningEffort != "" {
		forkOpts := &CodexOptions{ReasoningEffort: parentOpts.ReasoningEffort}
		if err := forked.SetCodexOptions(forkOpts); err != nil {
			return nil, "", fmt.Errorf("persist fork reasoning effort: %w", err)
		}
	}

	cmd, err := i.buildCodexForkCommandForTarget(forked, baseCommand)
	if err != nil {
		return nil, "", err
	}
	forked.ForkStartCommand = cmd
	forked.IsForkAwaitingStart = true

	if opts != nil && opts.WorktreePath != "" {
		forked.WorktreePath = opts.WorktreePath
		forked.WorktreeRepoRoot = opts.WorktreeRepoRoot
		forked.WorktreeBranch = opts.WorktreeBranch
	}

	return forked, cmd, nil
}
