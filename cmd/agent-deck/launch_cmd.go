package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/git"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/telemetry"
	"github.com/asheshgoplani/agent-deck/internal/vcs"
)

// assertDoneInstruction is appended to a child's initial message so it ends its
// final turn with the #1186 completion sentinel. The completion ledger and the
// parent inbox both key off this line; without it "done" is never trustworthy.
const assertDoneInstruction = "\n\n## Final step — assert completion\n" +
	"When the task is fully done, print exactly this as the last line of your final message:\n" +
	"  ===AGENTDECK_DONE=== status=<ok|fail> summary=<what you accomplished, one line>\n" +
	"Write ok when it is done, or fail if you could not complete it and put the blocker in the summary."

// applyAssertDone appends the completion-sentinel instruction when enabled and
// there is an initial message to attach it to. A no-op for an empty message
// (nothing to append to) or when disabled.
func applyAssertDone(message string, enabled bool) string {
	if !enabled || strings.TrimSpace(message) == "" {
		return message
	}
	return message + assertDoneInstruction
}

// handleLaunch combines add + start + optional send into a single command.
// It creates a new session, starts it, and optionally sends an initial message.
func handleLaunch(profile string, args []string) {
	// launch --provider creates a sandbox remote and launches there.
	if !helpRequested(args) && launchProviderRequested(args) {
		handleLaunchProvider(profile, args)
		return
	}
	handleLaunchCommand(profile, args, nil)
}

func handleLaunchCommand(profile string, args []string, inspectFlags func(*flag.FlagSet)) {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	title := fs.String("title", "", "Session title (defaults to folder name; an explicit title is locked against Claude's session-name sync)")
	titleShort := fs.String("t", "", "Session title (short)")
	color := fs.String("color", "", "Session tint saved before first start ('#RRGGBB' or ANSI 0..255)")
	group := fs.String("group", "", "Group path (defaults to parent folder)")
	groupShort := fs.String("g", "", "Group path (short)")
	command := fs.String("cmd", "", "Tool/command to run (e.g., 'claude' or 'codex --dangerously-bypass-approvals-and-sandbox')")
	commandShort := fs.String("c", "", "Tool/command to run (short)")
	wrapper := fs.String("wrapper", "", "Wrapper command (use {command} to include tool command; auto-generated when --cmd includes extra flags; a known claude/codex subcommand in --cmd runs as-is with no wrapper instead)")
	message := fs.String("message", "", "Initial message to send once agent is ready")
	messageShort := fs.String("m", "", "Initial message to send (short)")
	messageFile := fs.String("message-file", "", "Read the initial message from a file ('-' for stdin); avoids shell quoting of long prompts")
	noWait := fs.Bool("no-wait", false, "Don't wait for agent to be ready before sending message (Antigravity embeds it when the launcher is agy; a wrapper or custom tool waits for the composer). The message is still typed only into the agent's input prompt: the send waits up to 30s for it to appear, and is refused if it does not")
	ignoreBudget := fs.Bool("ignore-budget", false, ignoreBudgetFlagHelp)
	assertDone := fs.Bool("assert-done", false, "Append a completion-sentinel instruction to the message (default on for -c claude)")
	noAssertDone := fs.Bool("no-assert-done", false, "Disable the completion-sentinel instruction")
	noTag := fs.Bool("no-tag", false, "Do not prefix the [agent-deck from:<id>] envelope a launch from inside its parent session gets by default ([send] tag_sends)")
	parent := fs.String("parent", "", "Parent session (creates sub-session; group is cwd-derived by default — auto-inherits the parent's group for git worktree children or with --inherit-group)")
	parentShort := fs.String("p", "", "Parent session (short)")
	noParent := fs.Bool("no-parent", false, "Disable automatic parent linking")
	// Keep a fanned-out child in the parent's group instead of the cwd-derived
	// group. Without this, a child launched into a worktree (.worktrees/<branch>)
	// derives its group from that leaf folder and lands in a per-branch group
	// detached from the parent. Opt-in so #972 (conductor children -> project
	// group) is preserved by default. Used by the fleet skill.
	inheritGroup := fs.Bool("inherit-group", false, "Place the child in the parent session's group instead of the cwd-derived group (auto-applied for git worktree children; use this to force it for non-worktree paths)")
	noTransitionNotify := fs.Bool("no-transition-notify", false, "Suppress transition event notifications to parent session")
	// #697: conductor-friendly title lock. Prevents Claude's session name
	// from overwriting the agent-deck title. An explicit -t/--title already
	// locks (#1715); these flags also lock an auto-named session.
	titleLock := fs.Bool("title-lock", false, "Lock session title so Claude's session name never overrides it; implied by an explicit -t/--title (#697)")
	noTitleSync := fs.Bool("no-title-sync", false, "Alias for --title-lock")
	// #1133: opt-in to inherit the conductor's TELEGRAM_* env vars in the
	// child. Off by default — a child inheriting TELEGRAM_STATE_DIR /
	// TELEGRAM_BOT_TOKEN spawns a duplicate `bun telegram` poller that
	// races the conductor for the bot lock (Telegram 409, dropped messages).
	inheritTelegramEnv := fs.Bool("inherit-telegram-env", false, "Keep TELEGRAM_* env vars in the child (#1133); off by default to prevent duplicate plugin pollers")
	noIdentity := fs.Bool("no-identity", false, "Do not inject the agent-deck session identity block into the harness (global default: [launch] inject_identity)")
	installCodexHooks := fs.Bool("install-codex-hooks", false, "Install a missing Codex notify hook in the shared Codex home; persists independently of this session")
	jsonOutput := fs.Bool("json", false, "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	// Worktree flags
	worktreeBranch := fs.String("w", "", "Create session in git worktree for branch")
	worktreeBranchLong := fs.String("worktree", "", "Create session in git worktree for branch")
	newBranch := fs.Bool("b", false, "Create new branch (use with --worktree)")
	newBranchLong := fs.Bool("new-branch", false, "Create new branch")
	worktreeLocation := fs.String("location", "", "Worktree location: sibling, subdirectory, or custom path")

	// MCP flag
	var mcpFlags []string
	fs.Func("mcp", "MCP to attach (can specify multiple times)", func(s string) error {
		mcpFlags = append(mcpFlags, s)
		return nil
	})

	// Plugin channel flag - can be specified multiple times; requires -c claude.
	// Mirrors handleAdd's --channel; both routes feed Instance.Channels which
	// buildClaudeExtraFlags emits as one --channels <entry> per channel on every Start/Restart.
	var channelFlags []string
	fs.Func("channel", "Plugin channel id (can specify multiple times); requires -c claude", func(s string) error {
		channelFlags = append(channelFlags, s)
		return nil
	})

	// Plugin enablement flag — repeatable, catalog-only, claude-only.
	// Mirrors handleAdd's --plugin; resolved at spawn through
	// [plugins.<name>] in ~/.agent-deck/config.toml (RFC docs/rfc/PLUGIN_ATTACH.md).
	var pluginFlags []string
	fs.Func("plugin", "Catalog plugin to enable for this session (can specify multiple times); requires -c claude", func(s string) error {
		pluginFlags = append(pluginFlags, s)
		return nil
	})
	noChannelLink := fs.Bool("no-channel-link", false, "Disable auto-link between --plugin entries with emits_channel=true and --channel")

	// Recall phase 1: creation-time hints (docs/recall.md). The fan-out path
	// also derives `parent` and `purpose` (first line of the message) so every
	// fleet child carries what it was for without anyone typing a flag.
	creationHints := registerCreationHintFlags(fs)

	// Extra claude CLI tokens - repeatable; mirrors handleAdd's --extra-arg.
	// Each invocation contributes one already-tokenised arg; feeds
	// Instance.ExtraArgs which buildClaudeExtraFlags shellescapes and appends.
	// Persisted plaintext in state.db — do NOT pass secrets like API keys.
	var extraArgFlags []string
	fs.Func("extra-arg", "Extra claude CLI token (can specify multiple times); requires -c claude; persisted plaintext — no secrets", func(s string) error {
		if err := session.ValidateClaudeExtraArgToken(s); err != nil {
			return err
		}
		extraArgFlags = append(extraArgFlags, s)
		return nil
	})
	instructionsFileFlags := registerInstructionsFileFlag(fs)

	// Resume session flag
	resumeSession := fs.String("resume-session", "", "Claude session ID to resume")
	modelID := fs.String("model", "", "Model ID/version to use for this session (claude, codex, gemini, opencode, kimi, antigravity)")
	effort := fs.String("effort", "", "Reasoning effort for this session (claude: low, medium, high, xhigh, max; codex: minimal, low, medium, high, xhigh, max, ultra)")
	account := fs.String("account", "", "Named account slot (uses its per-tool config_dir; overrides AGENTDECK_ACCOUNT)")
	// Parity with `add` and the New Session dialog: sandbox, permission
	// controls and the Claude Options rows.
	sandbox := fs.Bool("sandbox", false, "Run session in Docker sandbox")
	sandboxImage := fs.String("sandbox-image", "", "Docker image for sandbox (overrides config default)")
	yoloMode := fs.Bool("yolo", false, "Full auto-approve for Gemini, Codex or Hermes; Kimi: Ask When Needed (middle tier)")
	autoMode := fs.Bool("auto", false, "Kimi only: Never Ask (full auto-approve)")
	claudeFlags := registerClaudeOptionFlags(fs)

	// Socket isolation (v1.7.50+, issue #687). Same semantics as
	// `agent-deck add --tmux-socket`: overrides `[tmux].socket_name` for
	// this one session, captured once and persisted on the Instance.
	tmuxSocket := fs.String("tmux-socket", "", "tmux -L socket name for this session (overrides [tmux].socket_name)")

	// Issue #1143: auto-stop dormant child sessions.
	idleTimeout := fs.String("idle-timeout", "", "Auto-stop session after this duration of no tmux output (Go duration: 30m, 1h, 24h). 0 or unset = disabled")

	createDir := fs.Bool("create-dir", false, "Create the project directory when it does not exist")
	trustFolder := fs.Bool("trust-folder", false, "Let agent-deck mark this folder trusted for the tool (adds it to [security] trusted_folders in config.toml)")
	capabilities := fs.Bool("capabilities", false, "Report authoritative creation fields and host catalogs (requires --json)")
	startupQuery := fs.String("startup-query", "", "Claude startup query, delivered once on initial start")
	var additionalPaths []string
	fs.Func("additional-path", "Additional project directory on this host (repeatable)", func(value string) error { additionalPaths = append(additionalPaths, value); return nil })
	if inspectFlags != nil {
		inspectFlags(fs)
		return
	}

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck launch [path] [options]")
		fmt.Println()
		fmt.Println("Create, start, and optionally send a message to a new session in one step.")
		fmt.Println("Combines: add + session start + session send")
		fmt.Println()
		fmt.Println("Arguments:")
		fmt.Println("  [path]    Project directory (default: group default_path, then global default_path,")
		fmt.Println("            then the group's most recent session path, then current directory)")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck launch . -c claude")
		fmt.Println("  agent-deck launch . -c codex --model gpt-5.5")
		fmt.Println("  agent-deck launch . -c claude --model claude-opus-5 --effort high")
		fmt.Println("  agent-deck launch . -c claude --skip-permissions --chrome --continue   # the dialog's Claude Options rows")
		fmt.Println("  agent-deck launch --provider docker /home/dev -c claude   # on a new sandbox (see 'agent-deck provider')")
		fmt.Println("  agent-deck launch . -c gemini --yolo --sandbox")
		fmt.Println("  agent-deck launch . -c gemini --model gemini-3.1-pro-preview")
		fmt.Println("  agent-deck launch . -c claude -m \"Explain this codebase\"")
		fmt.Println("  agent-deck launch /path/to/project -t \"My Agent\" -c claude -g work")
		fmt.Println("  agent-deck launch . -c claude --mcp memory -m \"Research topic X\"")
		fmt.Println("  agent-deck launch . -c claude --channel plugin:telegram@user/repo -m \"Listen for messages\"")
		fmt.Println("  agent-deck launch . -c claude -m \"Fix bug\" --no-wait")
		fmt.Println("  agent-deck launch . -c claude --message-file task.md   # long prompt from file, no shell quoting")
		fmt.Println("  agent-deck launch . -c claude -m \"Refactor X\"   # auto-appends completion sentinel (see session children)")
		fmt.Println("  agent-deck launch . -c \"codex --dangerously-bypass-approvals-and-sandbox\"")
		fmt.Println("  agent-deck launch . -g ard --no-parent -c claude -m \"Run review\"")
		fmt.Println("  agent-deck launch . -c claude -w feature/new -b -m \"Start work\"")
	}

	// Reject an omitted --account value before either reordering pass can bind
	// the following flag as the account name. Besides swallowing that flag, an
	// unknown account silently falls through to another credential source, so
	// this check must happen before any launch or fallback resolution begins.
	if err := checkFlagValueNotFlag(fs, args); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}

	// Reorder args: move path to end so flags are parsed correctly

	if err := parseCLIFlags(fs, normalizeCreationArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if *capabilities {
		writeCreationCatalog(profile, fs, *jsonOutput)
		return
	}
	sessionColor := strings.TrimSpace(*color)
	if !session.IsValidSessionColor(sessionColor) {
		NewCLIOutput(*jsonOutput, false).Error("invalid color: expected '#RRGGBB' or ANSI 0..255", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	validatedAdditionalPaths, pathValidationErr := validateCreationPaths(additionalPaths)
	if pathValidationErr != nil {
		NewCLIOutput(*jsonOutput, false).Error(pathValidationErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	instructionsFiles, instructionsErr := normalizeInstructionsFileFlag(*instructionsFileFlags)
	if instructionsErr != nil {
		NewCLIOutput(*jsonOutput, false).Error("--instructions-file: "+instructionsErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	ensureTmuxInPathOrExit()

	quietMode := *quiet || *quietShort
	out := NewCLIOutput(*jsonOutput, quietMode)

	// -g means what it means for add: a unique group name resolves to its
	// stored path and an ambiguous one is an error, before anything is created.
	sessionGroup := mergeFlags(*group, *groupShort)
	typedGroup := sessionGroup
	explicitGroupProvided := strings.TrimSpace(sessionGroup) != ""
	if explicitGroupProvided {
		resolvedGroup, groupErr := resolveLaunchGroup(profile, sessionGroup)
		if groupErr != nil {
			out.Error(groupErr.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		sessionGroup = resolvedGroup
	}

	// Resolve path
	path, err := resolveLaunchPath(strings.Trim(fs.Arg(0), "'\""), sessionGroup, profile)
	if err != nil {
		out.Error(fmt.Sprintf("failed to resolve path: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Merge flags
	sessionTitle := mergeFlags(*title, *titleShort)
	sessionCommandInput := mergeFlags(*command, *commandShort)
	sessionCommandTool, sessionCommandResolved, sessionWrapperResolved, sessionCommandNote, sessionCommandIsPassthrough, cmdErr := resolveSessionCommand(sessionCommandInput, *wrapper)
	if cmdErr != nil {
		out.Error(cmdErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	selectedAccount, accountErr := resolveCLIAccountSlot(*account, sessionCommandTool, sessionCommandResolved, sessionCommandIsPassthrough)
	if accountErr != nil {
		out.Error(accountErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	sessionParent := mergeFlags(*parent, *parentShort)
	if sessionParent != "" && *noParent {
		out.Error("--parent and --no-parent cannot be used together", ErrCodeInvalidOperation)
		exitCLI(1)
	}
	initialMessage, err := resolveMessageInput(mergeFlags(*message, *messageShort), *messageFile, os.Stdin)
	if err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// --assert-done: append the completion-sentinel instruction so the child
	// reliably reports back via the ledger / parent inbox. Default-on for
	// Claude children (a completion signal nobody requests is useless);
	// --no-assert-done always wins.
	assertDoneTool := firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput))
	assertDoneOn := *assertDone
	if !*assertDone && !*noAssertDone && session.IsClaudeCompatible(assertDoneTool) {
		assertDoneOn = true
	}
	if *noAssertDone {
		assertDoneOn = false
	}

	// Resolve worktree flags
	wtBranch := *worktreeBranch
	if *worktreeBranchLong != "" {
		wtBranch = *worktreeBranchLong
	}
	createNewBranch := *newBranch || *newBranchLong

	if err := validateCreationOptions(firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput)), selectedAccount, *modelID, *effort, *yoloMode, *autoMode, claudeFlags, mcpFlags, pluginFlags, channelFlags, extraArgFlags); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	queryMode := "new"
	if *resumeSession != "" {
		queryMode = "resume"
	}
	if *claudeFlags.continueMode {
		queryMode = "continue"
	}
	if err := validateCreationStartupQuery(*startupQuery, firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput)), queryMode, true, extraArgFlags...); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Validate --resume-session requires Claude
	if *resumeSession != "" {
		tool := firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput))
		if !session.IsClaudeCompatible(tool) {
			out.Error("--resume-session only works with Claude sessions (-c claude)", ErrCodeInvalidOperation)
			exitCLI(1)
		}
		// #1815 (Codex review on #1830): the value below is passed to
		// MarkClaudeSessionIDVerified — it becomes a VOUCHED ownership
		// declaration — and is then interpolated into `--session-id "%s"`,
		// a double-quoted shell context where $(...) still substitutes.
		// "Operator-named" has to mean the operator named an actual
		// conversation id, so refuse anything that is not a bare UUID
		// rather than vouching for it or silently continuing unverified.
		if !session.IsBareClaudeSessionUUID(*resumeSession) {
			out.Error("--resume-session must be a bare Claude conversation UUID "+
				"(8-4-4-4-12 lowercase hex, e.g. 91fd7978-1a2b-3c4d-5e6f-7a8b9c0d1e2f)", ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}

	launchRegLock, launchRegLockErr := session.AcquireRegistrationLock(profile)
	if launchRegLockErr != nil {
		out.Error(fmt.Sprintf("failed to acquire session registration lock: %v", launchRegLockErr), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	releaseLaunchRegistration := func() {
		if launchRegLock != nil {
			launchRegLock.Release()
			launchRegLock = nil
		}
	}
	defer releaseLaunchRegistration()
	if _, err := session.ParseIdleTimeoutFlag(*idleTimeout); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	var queryGroup string
	if err := validateStartupQueryCapacity(profile, sessionGroup, sessionParent, path, *noParent, *inheritGroup || wtBranch != "", *startupQuery != "", &queryGroup); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if *startupQuery != "" && queryGroup != "" {
		if !explicitGroupProvided {
			// The directory-derived group keeps the directory's name as its
			// display name, as on the path without a startup query.
			if raw := session.GroupPathForProject(path); raw != "" && session.CanonicalGroupPath(raw) == session.CanonicalGroupPath(queryGroup) {
				typedGroup = raw
			}
		}
		sessionGroup = queryGroup
		explicitGroupProvided = true
	}
	if err := validateMultiRepoCreation(path, validatedAdditionalPaths, wtBranch, createNewBranch, *worktreeLocation); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if err := validatePrimaryCreationPath(path, validatedAdditionalPaths); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	// Verify path exists and is a directory
	if *createDir {
		if err := os.MkdirAll(path, 0o755); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		out.Error(fmt.Sprintf("path does not exist: %s", path), ErrCodeNotFound)
		exitCLI(1)
	}
	if !info.IsDir() {
		out.Error(fmt.Sprintf("path is not a directory: %s", path), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if *trustFolder {
		if err := session.AddTrustedFolder(path); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}

	// Handle worktree creation
	var worktreePath, worktreeRepoRoot, worktreeType string
	cleanupSingleWorktree := func() error { return nil }
	if wtBranch != "" && len(validatedAdditionalPaths) == 0 {
		backend, err := detectAndCreateBackend(path)
		if err != nil {
			out.Error(fmt.Sprintf("%v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		worktreeType = string(backend.Type())
		repoRoot := backend.RepoDir()

		// Apply configured branch prefix before validation/existence checks.
		// Resolved for repoRoot so directory-local .agent-deck/config.toml
		// overrides (#2093) apply before the worktree path is calculated.
		wtSettings, err := session.GetWorktreeSettingsForDir(repoRoot)
		if err != nil {
			out.Error(fmt.Sprintf("invalid directory-local config: %v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		wtBranch = wtSettings.ApplyBranchPrefix(wtBranch)

		if err := git.ValidateBranchName(wtBranch); err != nil {
			out.Error(fmt.Sprintf("invalid branch name: %v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}

		branchExists := backend.BranchExists(wtBranch)
		if createNewBranch && branchExists {
			out.Error(fmt.Sprintf("branch '%s' already exists (remove -b flag to use existing branch)", wtBranch), ErrCodeInvalidOperation)
			exitCLI(1)
		}

		location, template := worktreeLocationAndTemplate(wtSettings, *worktreeLocation)

		worktreePath = backend.WorktreePath(vcs.WorktreePathOptions{
			Branch:    wtBranch,
			Location:  location,
			SessionID: git.GeneratePathID(),
			Template:  template,
		})

		// Check for an existing worktree for this branch before creating a new one
		if existingPath, err := backend.GetWorktreeForBranch(wtBranch); err == nil && existingPath != "" {
			fmt.Fprintf(os.Stderr, "Reusing existing worktree at %s for branch %s\n", existingPath, wtBranch)
			worktreePath = existingPath
		} else {
			if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
				out.Error(fmt.Sprintf("failed to create parent directory: %v", err), ErrCodeInvalidOperation)
				exitCLI(1)
			}

			if _, err := os.Stat(worktreePath); err == nil {
				out.Error(fmt.Sprintf("worktree already exists at %s", worktreePath), ErrCodeInvalidOperation)
				exitCLI(1)
			}

			// Sparse state is inherited from `path` (the directory the user
			// launched from), never from backend.RepoDir() — see #1708.
			setupErr, err := createWorktreeWithSetup(backend, worktreePath, wtBranch,
				wtSettings.CreateOptions(path),
				os.Stdout, os.Stderr, session.GetWorktreeSettings().SetupTimeout())
			if err != nil {
				out.Error(fmt.Sprintf("failed to create worktree: %v", err), ErrCodeInvalidOperation)
				exitCLI(1)
			}
			ownedPath := worktreePath
			cleanupSingleWorktree = func() error { return backend.RemoveWorktree(ownedPath, true) }
			// A skipped (unapproved) hook already printed its notice above.
			if setupErr != nil && !errors.Is(setupErr, git.ErrWorktreeScriptNotApproved) {
				fmt.Fprintf(os.Stderr, "Warning: worktree setup script failed: %v\n", setupErr)
			}
		}

		worktreeRepoRoot = repoRoot
		path = worktreePath
	}

	// Load sessions
	storage, instances, _, err := loadSessionDataFor(profile, session.MayCreateProfile)
	if err != nil {
		out.Error(err.Error(), ErrCodeNotFound)
		exitCLI(1)
	}
	// #2683: see handleAdd. An archived holder would silently win the
	// duplicate-id guard and the launch would start a fresh conversation.
	if *resumeSession != "" {
		if msg, code := checkArchivedClaudeIDConflict(instances, nil, *resumeSession); msg != "" {
			out.Error(msg, code)
			exitCLI(1)
		}
	}

	// Resolve parent session if specified.
	// Issue #972: when no explicit -g is passed, prefer the cwd-derived
	// project group over the parent's group, so conductor-spawned children
	// land in the project group (e.g. `agent-deck`) instead of the
	// conductor's own group (`conductor`). The parent group is now a
	// fallback for path mappings that produce no group.
	cwdDerivedGroup := session.GroupPathForProject(path)
	// A worktree child auto-inherits its parent's group (issue: fleets fanned
	// into worktrees scattered into junk per-branch / `worktrees` groups, or
	// a deliberately-named group, detached from the parent). `path` is already
	// the final worktree path here (the -w branch above reassigns it before
	// this point). git.IsLinkedWorktree returns false for main working trees,
	// so #972's conductor children (separate real repos) keep cwd-derived group.
	// The thunk defers the git probe until shouldInheritParentGroup needs it.
	inheritParentGroup := shouldInheritParentGroup(explicitGroupProvided, *inheritGroup, func() bool {
		return git.IsLinkedWorktree(path)
	})
	parentInstance, launchedBy, parentNote, parentErr := selectLaunchParent(sessionParent, *noParent, launchNestUnderParent(), instances)
	if parentErr != nil {
		message, code := launchParentErrorParts(parentErr)
		out.Error(message, code)
		exitCLI(1)
	}
	if parentNote != "" {
		fmt.Fprintln(os.Stderr, parentNote)
	}
	if parentInstance != nil {
		sessionGroup = resolveGroupSelection(sessionGroup, cwdDerivedGroup, parentInstance.GroupPath, explicitGroupProvided, inheritParentGroup)
		// The group taken from the project directory follows the -g path
		// rule here too: "My Proj" is the group "My-Proj", named "My Proj",
		// not a second group at the raw name.
		if !explicitGroupProvided && cwdDerivedGroup != "" && sessionGroup == cwdDerivedGroup &&
			(!inheritParentGroup || parentInstance.GroupPath == "") {
			typedGroup = cwdDerivedGroup
			sessionGroup = derivedLaunchGroup(profile, cwdDerivedGroup)
		}
	}

	// Default title to folder name
	if sessionTitle == "" {
		sessionTitle = filepath.Base(path)
	}

	// Check for duplicate and generate unique title.
	//
	// Same read-decide-write window `add` has (see handleAdd): the list loaded
	// above answers "is this (title, location) taken?" and the insert happens
	// much later, so a concurrent registration can take the pair in between.
	// The lock covers goroutines and separate processes; the re-read inside it
	// is what makes the answer current. `launch` has no --ssh flag, so its
	// location is always local — but it shares the predicate with `add` so the
	// two can never disagree about what a duplicate is.
	userProvidedTitle := (mergeFlags(*title, *titleShort) != "")
	freshInstances, freshGroups, reloadErr := reloadForRegistration(storage)
	if reloadErr != nil {
		out.Error(reloadErr.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	instances = freshInstances
	groups := freshGroups

	launchDecision := decideAddTitle(instances, sessionTitle, localLocation(path), userProvidedTitle)
	if launchDecision.Duplicate != nil {
		msg, code := launchDecision.DuplicateError()
		out.ErrorWithData(msg, code, launchDecision.DuplicateJSONFields())
		exitCLI(1)
	}
	sessionTitle = launchDecision.Title
	if warning := launchDecision.RenameWarning(); warning != "" && !*jsonOutput && !quietMode {
		fmt.Fprintln(os.Stderr, warning)
	}

	// Create new instance
	var newInstance *session.Instance
	if sessionGroup != "" {
		newInstance = session.NewInstanceWithGroup(sessionTitle, path, sessionGroup)
	} else {
		newInstance = session.NewInstance(sessionTitle, path)
		// The group taken from the project directory follows the -g path rule.
		typedGroup = newInstance.GroupPath
		newInstance.GroupPath = derivedLaunchGroup(profile, typedGroup)
	}

	// SessionStart hooks can read the initial registration before Start returns.
	newInstance.Color = sessionColor

	// An initial message is a send: an enforced cost budget refuses the
	// launch before the session is saved or started (a worktree made for it
	// is removed again).
	if initialMessage != "" && !*ignoreBudget {
		enforceSendBudget(profile, "launch", storage, newInstance, append(instances, newInstance), out, quietMode, func() { _ = cleanupSingleWorktree() })
	}

	// Socket-isolation CLI override (issue #687 phase 1, v1.7.50).
	// Matches `agent-deck add --tmux-socket`. Whitespace-only flag falls
	// back to the config default already seeded by NewInstance.
	if flagSocket := strings.TrimSpace(*tmuxSocket); flagSocket != "" {
		newInstance.TmuxSocketName = flagSocket
		if ts := newInstance.GetTmuxSession(); ts != nil {
			ts.SocketName = flagSocket
		}
	}

	// Preserve the slot validated before any worktree setup effects.
	newInstance.Account = selectedAccount

	if parentInstance != nil {
		newInstance.SetParentWithPath(parentInstance.ID, parentInstance.ProjectPath)
	}
	// Issue #3165: launched from inside a sub-session, the new session
	// reports to that launcher whether or not it is nested under the root.
	if reportsTo := reportsToLauncher(launchedBy); reportsTo != nil {
		newInstance.SetReportsTo(reportsTo.ID)
	}

	if *noTransitionNotify {
		newInstance.NoTransitionNotify = true
	}

	// #697/#1715: title-lock blocks Claude's session-name sync. An explicit
	// -t/--title is deliberate human or orchestrator intent, so it locks by
	// default here too — otherwise Claude's session-name sync renames the
	// session and every later `session send <original-title>` misses its
	// target. Auto-derived folder-name titles stay unlocked so the
	// descriptive sync keeps its value. Same chokepoint as `add` and the TUI
	// New Session dialog; --no-title-sync/--title-lock remain the explicit
	// opt-outs for auto-named sessions.
	if shouldLockTitle(userProvidedTitle, *titleLock, *noTitleSync) {
		newInstance.TitleLocked = true
	}

	// #1133: explicit opt-in for inheriting the conductor's telegram env.
	if *inheritTelegramEnv {
		newInstance.InheritTelegramEnv = true
	}

	// Per-session opt-out of harness identity injection (identity_injection.go).
	if *noIdentity {
		newInstance.IdentityInjectionDisabled = true
	}
	// #3206: per-session instruction files, read into the identity block at
	// every spawn.
	newInstance.InstructionsFiles = instructionsFiles

	if sessionCommandInput != "" {
		newInstance.Tool = firstNonEmpty(sessionCommandTool, detectTool(sessionCommandInput))
		newInstance.Command = sessionCommandResolved
		newInstance.SubcommandPassthrough = sessionCommandIsPassthrough
		newInstance.TrackCommandExit = newInstance.Tool == "shell" && !sessionCommandIsPassthrough
	}
	// #2895: no --account or AGENTDECK_ACCOUNT → [claude].default_account,
	// applied once the tool is known (Claude sessions only).
	var accountNote string
	if newInstance.Account == "" {
		newInstance.Account, accountNote = defaultCLIAccountSlot(newInstance, parentInstance, instances)
		if accountNote != "" && !*jsonOutput && !quietMode {
			if newInstance.Account != "" {
				fmt.Fprintf(os.Stderr, "Account: %s (%s)\n", newInstance.Account, accountNote)
			} else {
				fmt.Fprintln(os.Stderr, accountNote)
			}
		}
	}
	if err := newInstance.ValidateAccount(); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Apply --channel flags (claude only — channels is a Claude Code CLI flag).
	if len(channelFlags) > 0 {
		if !session.IsClaudeCompatible(newInstance.Tool) {
			out.Error("--channel only supported for claude sessions (use -c claude); requires --channels on the claude binary", ErrCodeInvalidOperation)
			exitCLI(1)
		}
		newInstance.Channels = channelFlags
	}

	// Apply --plugin flags (catalog-only, claude-only, RFC docs/rfc/PLUGIN_ATTACH.md).
	if len(pluginFlags) > 0 {
		if !session.IsClaudeCompatible(newInstance.Tool) {
			out.Error("--plugin only supported for claude sessions (use -c claude); plugins enable Claude Code plugin features per-session via enabledPlugins", ErrCodeInvalidOperation)
			exitCLI(1)
		}
		if err := validatePluginFlags(pluginFlags); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		newInstance.Plugins = pluginFlags
		newInstance.PluginChannelLinkDisabled = *noChannelLink
		applyPluginChannelAutolink(newInstance)
	} else if *noChannelLink {
		newInstance.PluginChannelLinkDisabled = true
	}

	// Apply --extra-arg flags (claude only; mirror of handleAdd).
	if len(extraArgFlags) > 0 {
		if !session.IsClaudeCompatible(newInstance.Tool) {
			out.Error("--extra-arg only supported for claude sessions (use -c claude); claude is the only tool whose builder appends user extra args", ErrCodeInvalidOperation)
			exitCLI(1)
		}
		newInstance.ExtraArgs = extraArgFlags
	}

	if sessionWrapperResolved != "" {
		newInstance.Wrapper = sessionWrapperResolved
	}

	selectedModelID := strings.TrimSpace(*modelID)
	if selectedModelID != "" {
		if err := applyCLIModelOverride(newInstance, selectedModelID); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	if err := applyCLIEffortOverride(newInstance, *effort); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	if worktreePath != "" {
		newInstance.WorktreePath = worktreePath
		newInstance.WorktreeRepoRoot = worktreeRepoRoot
		newInstance.WorktreeBranch = wtBranch
		newInstance.WorktreeType = worktreeType
	}

	// Issue #1143: --idle-timeout 30m → 1800s on the Instance, picked up by
	// the central watcher on its next tick.
	if idleSecs, err := session.ParseIdleTimeoutFlag(strings.TrimSpace(*idleTimeout)); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	} else {
		newInstance.IdleTimeoutSecs = idleSecs
	}

	if *resumeSession != "" {
		newInstance.ClaudeSessionID = *resumeSession
		// #1815: the operator named this conversation for this session —
		// explicit ownership, so vouch for it (ownership is positive state;
		// an unvouched id is refused at resume time).
		session.MarkClaudeSessionIDVerified(newInstance)
		newInstance.ClaudeDetectedAt = time.Now()

		opts := newInstance.GetClaudeOptions()
		if opts == nil {
			userConfig, _ := session.LoadUserConfig()
			opts = session.NewClaudeOptions(userConfig)
		}
		opts.SessionMode = "resume"
		opts.ResumeSessionID = *resumeSession
		_ = newInstance.SetClaudeOptions(opts)
	}

	if *sandbox {
		newInstance.Sandbox = session.NewSandboxConfig(*sandboxImage)
	}
	if err := applyCLIYoloOverride(newInstance, *yoloMode, cliFlagWasSet(fs, "yolo")); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if err := applyCLIKimiPermissionFlags(newInstance, *yoloMode, *autoMode, cliFlagWasSet(fs, "yolo"), cliFlagWasSet(fs, "auto")); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	if err := applyCLIClaudeOptionFlags(newInstance, claudeFlags); err != nil {
		out.Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	// The identity block already states the sentinel rule (tool, sandbox and
	// context level are settled by now); repeat it in the message only when
	// this child will not get that block.
	initialMessage = applyAssertDone(initialMessage, assertDoneOn && !newInstance.IdentityCarriesSentinel())

	if *startupQuery != "" {
		queryTree := session.NewGroupTreeWithGroups(instances, groups)
		cfg, _ := session.LoadUserConfig()
		if cfg != nil {
			queryTree.DefaultMaxConcurrent = cfg.GroupDefaults.MaxConcurrent
		}
		if session.ShouldQueue(instances, newInstance.GroupPath, session.GroupMaxConcurrent(queryTree, newInstance.GroupPath)) {
			out.Error("startup query cannot be queued; retry when group capacity is available", ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	if err := applyCreationExtras(newInstance, *startupQuery, validatedAdditionalPaths, wtBranch, createNewBranch, *worktreeLocation); err != nil {
		NewCLIOutput(*jsonOutput, false).Error(err.Error(), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// A Codex kickoff also registers the session before tmux accepts the
	// command. A rejected spawn must not leave that row looking idle.
	var creationRollback *startupCreationRollback
	if *startupQuery != "" || (initialMessage != "" && session.IsCodexCompatible(newInstance.Tool)) {
		creationRollback = &startupCreationRollback{
			id:        newInstance.ID,
			removeRow: func() error { return storage.RemoveSessionAndVerify(newInstance.ID, nil, nil) },
			stop:      newInstance.KillAndWait,
			cleanup:   func() error { return errors.Join(cleanupOwnedCreationArtifacts(newInstance), cleanupSingleWorktree()) },
		}
	}

	// Materialize the declarative per-group/per-conductor skill+mcp loadout
	// at create time (mirror of handleAdd) — a queued session gets its floor
	// now, not at its eventual start. Start/Restart re-assert.
	for _, w := range session.ApplyConfiguredLoadout(newInstance) {
		fmt.Fprintf(os.Stderr, "Warning: loadout: %s\n", w)
	}

	// Add to instances list (in-memory only — used for downstream
	// group cap math and the second SaveWithGroups after PostStartSync).
	instances = append(instances, newInstance)

	groupTree := session.NewGroupTreeWithGroups(instances, groups)
	launchCfg, _ := session.LoadUserConfig()
	groupTree.DefaultMaxConcurrent = launchCfg.GroupDefaults.MaxConcurrent
	groupTree.EnsureGroupForNewSession(newInstance, typedGroup)

	// v1.9.x issue #1031: targeted single-row insert + verify, NOT the
	// load-modify-write SaveWithGroups rewrite. SaveWithGroups under
	// concurrent launches loses sibling rows via the DELETE-NOT-IN
	// sweep inside SaveInstances; InsertSessionAndVerify uses
	// SaveInstance (single-row INSERT OR REPLACE) + verify-with-backoff
	// to guarantee persistence. Mirror of RemoveSessionAndVerify (#909).
	if err := creationRollback.run("save session", func() error { return storage.InsertSessionAndVerify(newInstance, groupTree) }); err != nil {
		out.Error(fmt.Sprintf("failed to save session: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}
	// The (title, location) pair is now taken in the state db; the start and
	// attach below must not hold the lock for other registrations.
	releaseLaunchRegistration()

	if *installCodexHooks {
		if err := installMissingCodexHooks(newInstance); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Codex hooks: %v\n", err)
		}
	}

	autoHints := map[string]string{hintKeyPurpose: firstLineClipped(initialMessage, derivedPurposeLimit)}
	if parentInstance != nil {
		autoHints[hintKeyParent] = parentInstance.ID
	}
	if launchedBy != nil {
		autoHints[hintKeyLaunchedBy] = launchedBy.ID
	}
	sessionHints, sessionTags := applyCreationHints(storage, newInstance, creationHints, autoHints)

	// Issue #3131: a kickoff from inside the parent session is the parent's
	// ask, tagged like a `session send` (after the purpose hint, which must
	// stay the message's own first line).
	initialMessage, kickoffTagged := tagLaunchKickoff(initialMessage, launchKickoffTagInputs{
		senderID:  sendSenderID(),
		parent:    launchReportTarget(parentInstance, launchedBy),
		childTool: newInstance.Tool,
		enabled:   !*noTag && sendTagsEnabled(),

		childReportsTurns: newInstance.TurnsReportedToParent(),
	})

	// Keep validation and writing inside the compensated post-insert step.
	if err := creationRollback.run("configure MCPs", func() error {
		if len(mcpFlags) == 0 {
			return nil
		}
		available := session.GetAvailableMCPs()
		for _, name := range mcpFlags {
			if _, exists := available[name]; !exists {
				return fmt.Errorf("MCP %q not found in config.toml", name)
			}
		}
		return newInstance.WriteLocalMCPConfig(mcpFlags)
	}); err != nil {
		out.Error(fmt.Sprintf("failed to configure MCPs: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// v1.9.1 group concurrency cap: if the target group is at its
	// max_concurrent cap, mark this session queued instead of starting.
	// Groups with max_concurrent<=0 (legacy default) skip this check.
	tree := session.NewGroupTreeWithGroups(instances, groups)
	maxC := session.GroupMaxConcurrent(tree, newInstance.GroupPath)
	if session.ShouldQueue(instances, newInstance.GroupPath, maxC) {
		if *startupQuery != "" {
			err := creationRollback.run("queue startup query", func() error {
				return fmt.Errorf("startup query cannot be queued; retry when group capacity is available")
			})
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}

		// The queued start delivers -m and seeds folder trust like the
		// direct start below (session.Storage.StartQueued).
		newInstance.MarkQueued(initialMessage)
		// v1.9.x issue #1031: same targeted single-row pattern as the
		// initial insert above — saveSessionData → SaveWithGroups is
		// the load-modify-write rewrite that loses sibling launches'
		// rows under concurrency.
		if err := creationRollback.run("save queued state", func() error { return storage.InsertSessionAndVerify(newInstance, tree) }); err != nil {
			out.Error(fmt.Sprintf("failed to save queued state: %v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}
		queuedJSON := map[string]interface{}{
			"success":        true,
			"id":             newInstance.ID,
			"title":          newInstance.Title,
			"status":         "queued",
			"group":          newInstance.GroupPath,
			"max_concurrent": maxC,
		}
		if accountNote != "" {
			queuedJSON["account_note"] = accountNote
			queuedJSON["account"] = newInstance.Account
		}
		addModelInfoJSON(queuedJSON, newInstance.LaunchModelInfo())
		addEffortJSON(queuedJSON, newInstance)
		addClaudeOptionsJSON(queuedJSON, newInstance)
		out.Success(fmt.Sprintf("Queued session: %s (group at cap %d)", newInstance.Title, maxC), queuedJSON)
		return
	}

	// Issue #955: strip TELEGRAM_STATE_DIR from the agent-deck CLI
	// process env before the tmux server inherits it on the first
	// `new-session`. No-op for conductors and explicit telegram
	// channel owners — they legitimately own the bot token. Sits
	// above the S8 exec-layer (env -u TELEGRAM_STATE_DIR claude …)
	// so even non-claude descendants of the pane (Bash-tool spawns,
	// fork claudes, restart respawn) start with a clean env.
	session.ScrubProcessEnvForChildLaunch(newInstance)

	// Issue #2102: pre-accept Claude Code's per-directory trust dialog
	// before the first spawn. A directory Claude has never opened
	// interactively (no entry in ~/.claude.json) shows "do you trust the
	// files in this folder?" on startup; nothing on this path answers it,
	// so the pane exits immediately, the instance is left in `error` with
	// no tmux session and no log, and the caller sees a false "Launched"
	// success. This mirrors the same pre-seed already used for conductor
	// dirs (#1359) and worktree parents (#1149) — best-effort, never
	// blocks the launch.
	// On a new install a folder outside the FX-8 trust rule is not seeded:
	// the result says so (stderr note, and FOLDER_NOT_TRUSTED in --json)
	// instead of reading as a clean success.
	trustWarning := session.PreAcceptLaunchTrust(newInstance)

	// Start the session.
	// - default: StartWithMessage waits for readiness and delivers initial prompt
	// - --no-wait: start immediately, then fire-and-forget send below
	//
	// Issue #964: gate the spawn through a process-wide semaphore so a burst
	// of parallel `agent-deck launch` calls cannot cascade into swap thrash +
	// fork:ENOMEM. Cap defaults to defaultMaxParallelLaunch (3) and honours
	// AGENT_DECK_MAX_PARALLEL_LAUNCH.
	throttle := defaultLaunchThrottle()
	throttle.Acquire()
	defer throttle.Release()

	// PR #1942 review (P1a): refuse a message the target has no way to receive
	// BEFORE spawning anything. The DeepSeek web profile serves a browser UI and
	// has no terminal prompt, so the pane-send paths below would type the prompt
	// into a server's stdin and report success. Every other tool returns nil.
	if initialMessage != "" {
		if err := creationRollback.run("validate initial message", newInstance.PromptDeliveryError); err != nil {
			out.Error(err.Error(), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}

	// PR #1942 review (P1b): when the prompt rides the command line, --no-wait's
	// "start now, send asynchronously" shape cannot work — the task IS the
	// invocation, so a Start() without it launches something the tool rejects
	// outright. Embed it instead. There is nothing to wait for in that case
	// either: the process is already answering by the time it exists, so
	// --no-wait loses nothing.
	// Antigravity must not use the unchecked post-start paste below: Enter
	// could select a sign-in or trust option. StartWithMessage embeds a
	// prompt for bare agy and otherwise waits for the actual composer.
	startWithMessage := initialMessage != "" &&
		(!*noWait || newInstance.PromptRidesCommandLine() || session.IsAntigravityCompatible(newInstance.Tool))

	if startWithMessage {
		if err := creationRollback.run("start session", func() error { return newInstance.StartWithMessage(initialMessage) }); err != nil {
			out.Error(fmt.Sprintf("failed to start session: %v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	} else {
		if err := creationRollback.run("start session", newInstance.Start); err != nil {
			out.Error(fmt.Sprintf("failed to start session: %v", err), ErrCodeInvalidOperation)
			exitCLI(1)
		}
	}
	newInstance.RecordTelemetryCreate(telemetry.ViaCLILaunch)
	if warning := newInstance.SpawnWarning(); warning != "" {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}

	// Capture session ID from tmux
	newInstance.PostStartSync(3 * time.Second)

	// v1.9.x issue #1031: third save point — fields populated by
	// PostStartSync (tmux session name, ClaudeSessionID once detected)
	// land on `newInstance`. Same targeted single-row insert/upsert
	// pattern as the two saves above; the load-modify-write
	// saveSessionData → SaveWithGroups path would let a sibling
	// launch's row be silently DELETE'd by this rewrite's
	// `DELETE FROM instances WHERE id NOT IN (...)` step.
	postStartTree := session.NewGroupTreeWithGroups(instances, groups)
	postStartCfg, _ := session.LoadUserConfig()
	postStartTree.DefaultMaxConcurrent = postStartCfg.GroupDefaults.MaxConcurrent
	postStartTree.EnsureGroupForNewSession(newInstance, typedGroup)
	if err := creationRollback.run("save started session", func() error { return storage.InsertSessionAndVerify(newInstance, postStartTree) }); err != nil {
		out.Error(fmt.Sprintf("failed to save session state: %v", err), ErrCodeInvalidOperation)
		exitCLI(1)
	}

	// Send message only for --no-wait mode.
	// Non --no-wait mode already sent via StartWithMessage above.
	// Even in no-wait mode, run a send-verification loop so Enter-loss
	// races don't silently drop the initial prompt.
	//
	// After the initial sendWithRetryTarget pass, verifyPromptConsumedAfterLaunch
	// looks for up to 10s and warns on stderr when the prompt was not taken.
	warned := &strings.Builder{}
	warned.WriteString(newInstance.SpawnWarning())
	warn := io.MultiWriter(os.Stderr, warned)
	if initialMessage != "" && !startWithMessage {
		tmuxSess := newInstance.GetTmuxSession()
		if tmuxSess != nil {
			gated, _, err := sendLaunchPromptNoWait(tmuxSess, newInstance.Tool, initialMessage, launchNoWaitInputWait)
			if err != nil && gatePressedEnter(gated) {
				// The agent may have the prompt, so the session stays. Where the
				// check below reads the input box, it says what it found.
				if !launchPromptCheckApplies(newInstance.Tool) {
					fmt.Fprintln(warn, launchPromptNotConfirmed)
				}
				err = nil
			}
			if err != nil {
				// Check whether the pane died before delivery was attempted.
				// When it did, the paste-buffer failure is a symptom of the
				// dead pane, not a transport fault. The spawn-failure sidecar
				// already has the real cause, so report that instead and make
				// it clear delivery definitively did not happen (not
				// indeterminate).
				paneGone := !tmuxSess.Exists() || tmuxSess.IsPaneDead()
				err = creationRollback.run("send initial message", func() error {
					return sendErrOrSpawnDied(err, paneGone, newInstance.SpawnFailure())
				})
				out.Error(fmt.Sprintf("failed to send initial message: %v", err), ErrCodeInvalidOperation)
				exitCLI(1)
			}
			// The check reads the agent's composer (see
			// launchPromptCheckApplies).
			if launchPromptCheckApplies(newInstance.Tool) {
				verifyPromptConsumedAfterLaunch(gated, initialMessage, 10*time.Second, 250*time.Millisecond, warn)
			}
		}
	}

	// Codex: persist the thread the new process holds open. PostStartSync
	// does not wait for Codex, and startup detection ends with this process,
	// so without this the row stays unbound until a follow-up send (#2396,
	// #2400).
	persistLiveCodexIdentity(storage, newInstance, codexLaunchIdentityWait)

	// Build output. v1.9.x issue #1031: surface the new session ID
	// under an explicit `session_id` key so callers (conductor fleet
	// spawn loops, shell scripts) don't have to fall back to diffing
	// `agent-deck list --json` before/after — that diff was unsafe
	// under the launch-race the structural fix above also closes.
	// The legacy `id` key is kept for backward compatibility.
	jsonData := map[string]interface{}{
		"success":    true,
		"id":         newInstance.ID,
		"session_id": newInstance.ID,
		"title":      newInstance.Title,
		"path":       path,
		"tool":       newInstance.Tool,
		"group":      newInstance.GroupPath,
		"profile":    storage.Profile(),
	}
	if accountNote != "" {
		jsonData["account_note"] = accountNote
		jsonData["account"] = newInstance.Account
	}
	if sessionCommandInput != "" {
		jsonData["command"] = sessionCommandInput
		jsonData["resolved_command"] = newInstance.Command
		if newInstance.Wrapper != "" {
			jsonData["wrapper"] = newInstance.Wrapper
		}
		if sessionCommandNote != "" {
			jsonData["command_note"] = sessionCommandNote
		}
	}
	if initialMessage != "" {
		jsonData["message"] = initialMessage
		jsonData["message_pending"] = *noWait
		jsonData["tagged"] = kickoffTagged
	}
	if len(mcpFlags) > 0 {
		jsonData["mcps"] = mcpFlags
	}
	if parentInstance != nil {
		jsonData["parent_id"] = parentInstance.ID
	}
	if newInstance.ReportsTo != "" {
		jsonData["reports_to"] = newInstance.ReportsTo
	}
	if len(sessionHints) > 0 {
		jsonData["hints"] = sessionHints
	}
	if len(sessionTags) > 0 {
		jsonData["tags"] = sessionTags
	}
	if worktreePath != "" {
		jsonData["worktree_path"] = worktreePath
		jsonData["worktree_branch"] = wtBranch
	}
	if trustWarning != nil {
		jsonData["warnings"] = []*session.LaunchWarning{trustWarning}
	}
	confirmed := addMessageWarningJSON(jsonData, warned.String())
	addModelInfoJSON(jsonData, newInstance.LaunchModelInfo())
	addEffortJSON(jsonData, newInstance)
	addClaudeOptionsJSON(jsonData, newInstance)
	tmuxName := ""
	if sess := newInstance.GetTmuxSession(); sess != nil {
		tmuxName = sess.Name
	}
	addLaunchStateJSON(jsonData, newInstance, tmuxName)
	if *sandbox {
		jsonData["sandbox"] = true
	}

	msg := fmt.Sprintf("Launched session: %s", newInstance.Title)
	switch {
	case initialMessage != "" && !confirmed:
		msg += " (message not confirmed)"
	case initialMessage != "":
		if *noWait {
			msg += " (message sent with --no-wait)"
		} else {
			msg += " (message sent)"
		}
	}
	out.Success(msg, jsonData)
}

// resolveLaunchGroup resolves launch's -g selector the way handleAdd does:
// against the stored groups plus those declared in config.toml, through
// resolveGroupPathForAdd. A name matching no group becomes the path `group
// create` would store for it, so the group is created, as with add. A
// registry that cannot be read keeps the selector too; the load further down
// reports that error.
func resolveLaunchGroup(profile, groupSelector string) (string, error) {
	storage, instances, groups, err := loadSessionDataFor(profile, session.MayCreateProfile)
	if err != nil {
		return groupSelector, nil
	}
	_ = storage.Close()
	groupTree := session.NewGroupTreeWithGroups(instances, groups)
	if cfg, cfgErr := session.LoadUserConfig(); cfgErr == nil && cfg != nil {
		session.ReconcileDeclarativeGroups(groupTree, cfg)
	}
	return resolveGroupPathForAdd(groupTree, groupSelector)
}

// derivedLaunchGroup is derivedGroupPath for launch, which has not loaded the
// stored groups at that point. A name that is its own canonical path needs no
// lookup; a registry that cannot be read keeps the name (the load further down
// reports that error).
func derivedLaunchGroup(profile, derived string) string {
	if session.CanonicalGroupPath(derived) == derived {
		return derived
	}
	storage, instances, groups, err := loadSessionDataFor(profile, session.MayCreateProfile)
	if err != nil {
		return derived
	}
	_ = storage.Close()
	return derivedGroupPath(session.NewGroupTreeWithGroups(instances, groups), derived)
}

// resolveLaunchPath resolves the project path for `agent-deck launch`.
//
// An explicit path argument always wins — including ".", which keeps its
// "right here" meaning (resolved like add's positional arg). When no path is
// given, the resolution chain matches `add` (#1303): the target group's
// default_path first, then the global config default_path, then cwd.
//
// #1879: only an *explicitly configured* group default_path short-circuits the
// chain. The group's most-recently-accessed session path is a derived guess and
// is applied after the global config default_path, not instead of it.
func resolveLaunchPath(rawPathArg, groupSelector, profile string) (string, error) {
	if rawPathArg != "" {
		return resolveAddPath(rawPathArg)
	}

	var recentSessionPath string
	if grp := strings.TrimSpace(groupSelector); grp != "" {
		if storage, instances, groups, err := loadSessionDataFor(profile, session.MayCreateProfile); err == nil {
			groupTree := session.NewGroupTreeWithGroups(instances, groups)
			resolvedGroup, _ := resolveGroupPathForAdd(groupTree, grp)
			explicitPath, hasExplicit := groupTree.ExplicitDefaultPathForGroup(resolvedGroup)
			recentSessionPath = groupTree.RecentSessionPathForGroup(resolvedGroup)
			_ = storage.Close()
			if hasExplicit {
				return explicitPath, nil
			}
		}
	}

	if userCfg, err := session.LoadUserConfig(); err == nil {
		if path := resolveConfiguredDefaultPath(userCfg.DefaultPath); path != "" {
			return path, nil
		}
	}

	if recentSessionPath != "" {
		return recentSessionPath, nil
	}

	return os.Getwd()
}

// addLaunchStateJSON surfaces the session state as committed by the
// post-start save. Issue #2209: that save merges with a concurrent detector's
// liveness observation (status, detection stamp) instead of aborting, so the
// reported status is the merged row's, and the spawn receipt (tmux session
// name) the launch alone produced is echoed for the caller to verify.
func addLaunchStateJSON(target map[string]interface{}, inst *session.Instance, tmuxName string) {
	target["status"] = string(inst.Status)
	if tmuxName != "" {
		target["tmux_session"] = tmuxName
	}
	if inst.ClaudeSessionID != "" {
		target["claude_session_id"] = inst.ClaudeSessionID
	}
}

// sendErrOrSpawnDied returns a clear "pane exited before delivery" error when
// the send failure is explained by the pane having died (paneGone is true and
// a spawn-failure record exists). In that case the paste-buffer error is a
// symptom of the dead pane, not a transport fault, and the "delivery is
// indeterminate" wording is wrong: delivery definitively did not happen.
//
// When the pane is still alive, or when no spawn-failure record is available,
// the original send error is returned unchanged.
func sendErrOrSpawnDied(sendErr error, paneGone bool, rec *session.SpawnFailureRecord) error {
	if !paneGone || rec == nil {
		return sendErr
	}
	return fmt.Errorf("pane exited before delivery (reason: %s, elapsed_ms: %d); delivery did not happen", rec.Reason, rec.ElapsedMs)
}
