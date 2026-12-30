package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Field names accepted by SetField. Kept as raw strings to match the
// `agent-deck session set <field>` CLI surface verbatim.
const (
	FieldTitle                = "title"
	FieldPath                 = "path"
	FieldCommand              = "command"
	FieldTool                 = "tool"
	FieldWrapper              = "wrapper"
	FieldChannels             = "channels"
	FieldPlugins              = "plugins"
	FieldExtraArgs            = "extra-args"
	FieldColor                = "color"
	FieldNotes                = "notes"
	FieldClaudeSessionID      = "claude-session-id"
	FieldGeminiSessionID      = "gemini-session-id"
	FieldAntigravitySessionID = "antigravity-session-id"
	FieldOpenCodeSessionID    = "opencode-session-id"
	FieldCodexSessionID       = "codex-session-id"
	// FieldToolSessionID binds a custom [tools.*] conversation id so restart
	// after reboot can pass resume_flag <id>. Alias of the tool_data key
	// generic_session_id.
	FieldToolSessionID      = "tool-session-id"
	FieldTitleLocked        = "title-locked"
	FieldNoTransitionNotify = "no-transition-notify"
	FieldSkipPermissions    = "skip-permissions"
	FieldAutoMode           = "auto-mode"
	FieldAccount            = "account"      // #924 per-session named account slot
	FieldIdleTimeout        = "idle-timeout" // #1143 auto-stop dormant sessions
	FieldPin                = "pin"          // pin-sessions: anchor top/bottom of group
	// FieldModel persists the operator's selected per-session model (#1436,
	// follow-up to #1431). Tool-agnostic: routes to each tool's existing model
	// store (ClaudeOptions.Model, GeminiModel, OpenCodeOptions.Model,
	// CodexOptions.Model) via Instance.ApplyLaunchModel, so a model switched
	// after launch survives `session restart` instead of reverting to the
	// baked/default model. Restart-required (the running process keeps the
	// model it launched with).
	FieldModel = "model"
	// FieldContextLevel persists the per-session override of the harness
	// context-level (issue #2260): "none", "primer", or "full". Empty
	// clears the override (back to group/global resolution). See
	// Instance.EffectiveContextLevel.
	FieldContextLevel = "context-level"
	// FieldInstructionsFile replaces the per-session list of instruction
	// files (issue #3206): comma-separated absolute paths (~ and $VAR
	// expanded); empty clears. Read at every spawn and appended to the
	// identity block. See instructions_files.go.
	FieldInstructionsFile = "instructions-file"
	// FieldPromptSuggestions persists the per-session override for Claude
	// Code prompt suggestions: children-off, on or off. Empty clears it (back
	// to the profile/[launch] config). See prompt_suggestions.go.
	FieldPromptSuggestions = "prompt-suggestions"
	// FieldWaitTimeout sets the per-session wait timer (ASK-119): a Go
	// duration of at least 1m, "off" (or 0) to disable it for this session,
	// or empty to use [sessions] wait_timeout. Live. See wait_timer.go.
	FieldWaitTimeout = "wait-timeout"
	// FieldFavorite marks a session as a favourite (true/false). Live.
	FieldFavorite = "favorite"
	// FieldIntendedSwitch marks the session's current account+model as
	// switched on purpose (value = reason) for DefaultIntendedSwitchTTL, for a
	// switch made in the TUI. Empty clears. Live. See intended_switch.go.
	FieldIntendedSwitch = "intended-switch"
	// FieldTmuxSocket moves a STOPPED session to another tmux -L socket
	// ("" = the default server). The next start creates its tmux session
	// there, with that socket's [tmux.binaries] binary, and resumes the
	// conversation as any start does. Refused while the tmux session runs:
	// the old pane would be stranded on the old server.
	FieldTmuxSocket = "tmux-socket"
)

var ValidMutableFields = []string{
	FieldTitle,
	FieldPath,
	FieldCommand,
	FieldTool,
	FieldWrapper,
	FieldChannels,
	FieldPlugins,
	FieldExtraArgs,
	FieldColor,
	FieldNotes,
	FieldClaudeSessionID,
	FieldGeminiSessionID,
	FieldAntigravitySessionID,
	FieldOpenCodeSessionID,
	FieldCodexSessionID,
	FieldToolSessionID,
	FieldTitleLocked,
	FieldNoTransitionNotify,
	FieldSkipPermissions,
	FieldAutoMode,
	FieldAccount,
	FieldIdleTimeout,
	FieldPin,
	FieldModel,
	FieldContextLevel,
	FieldInstructionsFile,
	FieldPromptSuggestions,
	FieldWaitTimeout,
	FieldFavorite,
	FieldIntendedSwitch,
	FieldTmuxSocket,
}

// tmuxSocketNamePattern is what `tmux -L` accepts as a plain socket name here:
// no path separators, so the socket stays in tmux's own socket directory.
var tmuxSocketNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// tmuxSessionRunning reports whether inst's tmux session exists on its
// current socket. A var so tests can stand in for tmux.
var tmuxSessionRunning = func(inst *Instance) bool { return inst.Exists() }

type FieldRestartPolicy int

const (
	FieldLive FieldRestartPolicy = iota
	FieldRestartRequired
)

func RestartPolicyFor(field string) FieldRestartPolicy {
	switch field {
	case FieldCommand, FieldWrapper, FieldTool, FieldChannels, FieldPlugins, FieldExtraArgs, FieldPath,
		FieldSkipPermissions, FieldAutoMode, FieldAccount, FieldModel, FieldContextLevel, FieldInstructionsFile, FieldPromptSuggestions,
		// Resume flags are baked into the next spawn command.
		FieldToolSessionID:
		return FieldRestartRequired
	default:
		return FieldLive
	}
}

type MutationError struct {
	Field string
	Msg   string
}

func (e *MutationError) Error() string { return e.Msg }

var (
	openCodeSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)
	codexSessionIDPattern    = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
)

func normalizeToolSessionID(field, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	switch field {
	case FieldOpenCodeSessionID:
		if !openCodeSessionIDPattern.MatchString(trimmed) {
			return "", &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("invalid opencode session id %q — expected a shell-safe identifier", trimmed),
			}
		}
	case FieldCodexSessionID:
		if !codexSessionIDPattern.MatchString(trimmed) {
			return "", &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("invalid codex session id %q — expected UUID format", trimmed),
			}
		}
	case FieldAntigravitySessionID:
		if !antigravitySessionIDPattern.MatchString(trimmed) {
			return "", &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("invalid antigravity session id %q — expected a shell-safe identifier", trimmed),
			}
		}
	}
	return trimmed, nil
}

// SetField is the single source of truth for session metadata edits — both
// `agent-deck session set` and the TUI EditSessionDialog call it.
//
// postCommit is non-nil for fields that need a slow tmux subprocess
// (claude/gemini session-id env propagation). TUI callers must drop
// instancesMu before invoking it so the subprocess doesn't stall background
// readers; CLI callers run it inline.
//
// extraArgsTokens supplies pre-tokenized argv for FieldExtraArgs (CLI path);
// when nil, FieldExtraArgs falls back to strings.Fields(value) (TUI path).
//
// Persistence is the caller's responsibility.
func SetField(inst *Instance, field, value string, extraArgsTokens []string) (oldValue string, postCommit func(), err error) {
	switch field {
	case FieldTitle:
		oldValue = inst.GetTitleThreadSafe()
		inst.SetTitleThreadSafe(value)
		inst.SetAutoName(false) // a user/explicit name replaces the auto handle
		// An explicit rename is user intent: lock the title so the #572
		// Claude-name sync (plan titles, /rename) can't revert it on the
		// next hook event. Unlock via `session set <id> title-locked false`.
		inst.withWriteLock(func() { inst.TitleLocked = true })
		inst.SyncTmuxDisplayName()

	case FieldPath:
		inst.withReadLock(func() { oldValue = inst.ProjectPath })
		// #1706: store the canonical absolute path so tmux, the Claude project
		// slug and the #1731 hook-cwd check all read the same directory. An SSH
		// session's path names a directory on the remote host, so this machine's
		// cwd is not a valid anchor for it — leave those verbatim.
		if inst.IsSSH() {
			inst.withWriteLock(func() { inst.ProjectPath = value })
			break
		}
		resolved, resErr := ResolveProjectPath(value)
		if resErr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: resErr.Error()}
		}
		inst.withWriteLock(func() { inst.ProjectPath = resolved })

	case FieldCommand:
		inst.withReadLock(func() { oldValue = inst.Command })
		// #1821: any direct command edit through this generic mutator
		// invalidates the SubcommandPassthrough provenance guarantee —
		// that flag means "resolveSessionCommand itself validated this
		// exact command's first token as a real claude/codex subcommand",
		// and this path never runs that validation. Without clearing it, a
		// session created via `-c "claude mcp list"` (SubcommandPassthrough
		// = true) whose command is later edited here to something else
		// entirely (e.g. a plain positional prompt) would keep getting
		// claude/codex account-routing treatment on every future restart
		// for a command nobody ever checked (Codex review, PR #1821
		// follow-up). Always clearing — even when the edited text still
		// happens to look like a subcommand — is the safe default; the
		// flag can only become true again through the CLI passthrough
		// route that actually validates it.
		inst.withWriteLock(func() {
			inst.Command = value
			inst.SubcommandPassthrough = false
			inst.TrackCommandExit = false
		})

	case FieldTool:
		inst.withReadLock(func() { oldValue = inst.Tool })
		if inst.Tool == "opencode" {
			oldValue = inst.OpenCodeCommandName()
		}
		// Tool and Command are what displayToolLocked reads under the read
		// lock (TryLabelsThreadSafe, DisplayToolThreadSafe), so they are
		// written under the write lock: a web edit runs on its own goroutine.
		inst.withWriteLock(func() {
			inst.Tool = CanonicalToolName(value)
			if value == "opencode2" || (oldValue == "opencode2" && value == "opencode") {
				inst.Command = value
			} else if oldValue == "opencode2" && inst.Tool != "opencode" {
				inst.Command = ""
			}
			inst.TrackCommandExit = false
			// Leaving claude → drop encoded ClaudeOptions so a same-submit
			// skip/auto toggle (Tool applies last) doesn't leave ghost flags
			// for a future shell→claude switch. UnmarshalClaudeOptions
			// returns nil for non-claude wrappers, so other tools' options
			// pass through.
			if !IsClaudeCompatible(value) {
				if opts, _ := UnmarshalClaudeOptions(inst.ToolOptionsJSON); opts != nil {
					inst.ToolOptionsJSON = nil
				}
			}
		})

	case FieldWrapper:
		inst.withReadLock(func() { oldValue = inst.Wrapper })
		inst.withWriteLock(func() { inst.Wrapper = value })

	case FieldNotes:
		inst.withReadLock(func() { oldValue = inst.Notes })
		inst.withWriteLock(func() { inst.Notes = value })

	case FieldColor:
		inst.withReadLock(func() { oldValue = inst.Color })
		trimmed := strings.TrimSpace(value)
		if !IsValidSessionColor(trimmed) {
			return oldValue, nil, &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("invalid color %q — expected '#RRGGBB', ANSI '0'..'255', or '' to clear", trimmed),
			}
		}
		inst.withWriteLock(func() { inst.Color = trimmed })

	case FieldChannels:
		if inst.Tool != "claude" {
			return "", nil, &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("channels only supported for claude sessions (this session's tool is %q); requires --channels on the claude binary", inst.Tool),
			}
		}
		inst.withReadLock(func() { oldValue = strings.Join(inst.Channels, ",") })
		parsed := []string{}
		for _, raw := range strings.Split(value, ",") {
			if s := strings.TrimSpace(raw); s != "" {
				parsed = append(parsed, s)
			}
		}
		inst.withWriteLock(func() { inst.Channels = parsed })

	case FieldPlugins:
		// RFC docs/rfc/PLUGIN_ATTACH.md §4.5. Catalog-only validation:
		// every name must resolve via GetPluginDef. Telegram-official
		// is filtered at catalog load (§6) so this branch will reject
		// it as "not in catalog".
		if inst.Tool != "claude" {
			return "", nil, &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("plugins only supported for claude sessions (this session's tool is %q); plugins are Claude Code enabledPlugins entries applied per-session via the worker scratch settings.json", inst.Tool),
			}
		}
		inst.withReadLock(func() { oldValue = strings.Join(inst.Plugins, ",") })
		parsed := []string{}
		for _, raw := range strings.Split(value, ",") {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			if IsTelegramOfficialRefusal(s, telegramOfficialRefusalSource) || s == "telegram@"+telegramOfficialRefusalSource {
				return oldValue, nil, &MutationError{
					Field: field,
					Msg:   fmt.Sprintf("plugin %q refused in v1: telegram@claude-plugins-official cannot be enabled via plugins. Use channels instead. See docs/rfc/PLUGIN_TELEGRAM_RETROFIT.md (planned) for the deferred refactor", s),
				}
			}
			if def := GetPluginDef(s); def == nil {
				available := GetAvailablePluginNames()
				if len(available) == 0 {
					return oldValue, nil, &MutationError{
						Field: field,
						Msg:   fmt.Sprintf("plugin %q: catalog is empty. Add a [plugins.%s] table to ~/.agent-deck/config.toml", s, s),
					}
				}
				return oldValue, nil, &MutationError{
					Field: field,
					Msg:   fmt.Sprintf("plugin %q: not in catalog. Available: %s", s, strings.Join(available, ", ")),
				}
			}
			parsed = append(parsed, s)
		}
		inst.withWriteLock(func() { inst.Plugins = parsed })

		// Channel auto-link reconciliation (RFC §4.7, fixes G4+C2).
		// syncPluginChannels handles the opt-out case internally — when
		// PluginChannelLinkDisabled is true, it still removes stale
		// auto-linked channels (otherwise toggling the flag mid-session
		// would leak channels). Always call.
		syncPluginChannels(inst)

	case FieldExtraArgs:
		if inst.Tool != "claude" {
			return "", nil, &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("extra-args only supported for claude sessions (this session's tool is %q); claude is the only tool whose builder appends user extra args", inst.Tool),
			}
		}
		inst.withReadLock(func() { oldValue = strings.Join(inst.ExtraArgs, " ") })
		tokens := extraArgsTokens
		if tokens == nil && value != "" {
			tokens = strings.Fields(value)
		}
		cleaned := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			if tok != "" {
				cleaned = append(cleaned, tok)
			}
		}
		if len(cleaned) == 0 {
			cleaned = nil
		}
		inst.withWriteLock(func() { inst.ExtraArgs = cleaned })

	case FieldClaudeSessionID:
		inst.withReadLock(func() { oldValue = inst.ClaudeSessionID })
		inst.withWriteLock(func() {
			inst.ClaudeSessionID = value
			inst.ClaudeDetectedAt = time.Now()
		})
		// #1815: an operator naming the conversation id for this session is
		// an explicit ownership declaration.
		inst.markClaudeSessionIDValueVerified(value)
		postCommit = makeSessionEnvPostCommit(inst, "CLAUDE_SESSION_ID", value)
		// Issue #923 (reporter @bautrey): when the user explicitly clears
		// the session id, the hook .sid sidecar at
		// `~/.agent-deck/hooks/<id>.sid` must also be removed. Otherwise
		// the next restart's spawn-env construction reads the stale anchor
		// via ReadHookSessionAnchor and re-injects the old id, undoing the
		// clear. DB is authoritative for the empty case; empty means
		// abandon, not "fall back to last seen".
		if value == "" {
			ClearHookSessionAnchor(inst.ID)
		}

	case FieldGeminiSessionID:
		inst.withReadLock(func() { oldValue = inst.GeminiSessionID })
		inst.withWriteLock(func() {
			inst.GeminiSessionID = value
			inst.GeminiDetectedAt = time.Now()
		})
		postCommit = makeSessionEnvPostCommit(inst, "GEMINI_SESSION_ID", value)

	case FieldAntigravitySessionID:
		inst.antigravitySyncMu.Lock()
		defer inst.antigravitySyncMu.Unlock()
		inst.withReadLock(func() { oldValue = inst.AntigravitySessionID })
		normalized, err := normalizeToolSessionID(field, value)
		if err != nil {
			return oldValue, nil, err
		}
		if err := inst.supersedeAntigravityConversation(); err != nil {
			return oldValue, nil, err
		}
		inst.withWriteLock(func() {
			inst.antigravityBindingPending = false
			inst.AntigravitySessionID = normalized
			if normalized == "" {
				inst.AntigravityDetectedAt = time.Time{}
				inst.antigravitySessionCleared = true
			} else {
				inst.AntigravityDetectedAt = time.Now()
				inst.antigravitySessionCleared = false
			}
		})
		inst.persistAntigravitySessionBinding(normalized, inst.AntigravityDetectedAt)
		if publish := makeSessionEnvPostCommit(inst, "ANTIGRAVITY_SESSION_ID", normalized); publish != nil {
			postCommit = func() {
				inst.antigravitySyncMu.Lock()
				defer inst.antigravitySyncMu.Unlock()
				inst.mu.RLock()
				current := inst.AntigravitySessionID
				inst.mu.RUnlock()
				if current == normalized {
					publish()
				}
			}
		}

	case FieldOpenCodeSessionID:
		inst.withReadLock(func() { oldValue = inst.OpenCodeSessionID })
		normalized, err := normalizeToolSessionID(field, value)
		if err != nil {
			return oldValue, nil, err
		}
		inst.withWriteLock(func() {
			inst.OpenCodeSessionID = normalized
			inst.OpenCodeDetectedAt = time.Now()
		})

	case FieldCodexSessionID:
		inst.withReadLock(func() { oldValue = inst.CodexSessionID })
		normalized, err := normalizeToolSessionID(field, value)
		if err != nil {
			return oldValue, nil, err
		}
		inst.withWriteLock(func() {
			inst.CodexSessionID = normalized
			inst.CodexDetectedAt = time.Now()
		})

	case FieldToolSessionID:
		// Trim so whitespace-only is a clear; resume argv must not inject bare spaces.
		value = strings.TrimSpace(value)
		inst.withReadLock(func() { oldValue = inst.GenericSessionID })
		var scope genericSessionScope
		if value != "" {
			// An operator binding an id binds it for THIS tool running THIS
			// command at THIS location; the id stops being eligible if any of
			// the three changes.
			scope = inst.currentGenericSessionScope()
		}
		inst.withWriteLock(func() {
			inst.GenericSessionID = value
			if value == "" {
				inst.GenericDetectedAt = time.Time{}
				// Mark intentional clear so instanceToRow writes explicit empty
				// into tool_data; sticky merge only preserves on key omission.
				inst.genericSessionIDCleared = true
			} else {
				inst.GenericDetectedAt = time.Now()
				inst.genericSessionIDCleared = false
			}
			inst.GenericSessionTool = scope.Tool
			inst.GenericSessionCommand = scope.Command
			inst.GenericSessionLocation = scope.Location
		})
		// Write-through to the store the instance was loaded from (or the
		// global one for an instance that has none; skipped when neither
		// exists). A later full SaveWithGroups still applies the value via
		// the genericSessionIDCleared flag above. A failure is recorded rather than
		// dropped: the CLI reports it, and nothing else can tell an id that
		// reached disk from one that only ever lived in this process.
		if err := inst.withOwningStateDB(func(db *statedb.StateDB) error {
			return db.WriteGenericSessionBinding(
				inst.ID, value, inst.GenericSessionTool, inst.GenericSessionCommand,
				inst.GenericSessionLocation, inst.GenericDetectedAt)
		}); !errors.Is(err, errNoStateDB) {
			inst.setGenericSessionPersistError(err)
			if err != nil {
				return oldValue, nil, &MutationError{
					Field: field,
					Msg:   fmt.Sprintf("failed to persist tool-session-id: %v", err),
				}
			}
		}
		// Publish into the tool's env var when configured, and into the
		// agent-deck-owned fallback either way, so a live pane sees it.
		postCommit = makeGenericSessionEnvPostCommit(inst, value, inst.genericSessionEnvNames())

	case FieldTitleLocked:
		oldValue = strconv.FormatBool(inst.TitleLocked)
		b, perr := parseFieldBool(value)
		if perr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
		}
		inst.withWriteLock(func() { inst.TitleLocked = b })

	case FieldNoTransitionNotify:
		oldValue = strconv.FormatBool(inst.NoTransitionNotify)
		b, perr := parseFieldBool(value)
		if perr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
		}
		inst.withWriteLock(func() { inst.NoTransitionNotify = b })

	case FieldSkipPermissions:
		oldValue, err = setClaudeOptionBool(inst, field, value,
			func(o *ClaudeOptions) bool { return o.SkipPermissions },
			func(o *ClaudeOptions, b bool) { o.SkipPermissions = b })
		if err != nil {
			return oldValue, nil, err
		}

	case FieldAutoMode:
		oldValue, err = setClaudeOptionBool(inst, field, value,
			func(o *ClaudeOptions) bool { return o.AutoMode },
			func(o *ClaudeOptions, b bool) { o.AutoMode = b })
		if err != nil {
			return oldValue, nil, err
		}

	case FieldAccount:
		candidate := strings.TrimSpace(value)
		if err := ValidateAccountSlot(candidate, inst.accountTool()); err != nil {
			return inst.GetAccountThreadSafe(), nil, &MutationError{Field: field, Msg: err.Error()}
		}
		// #924 per-session named account slot, validated before assignment.
		// Empty string clears the override (back to conductor/group/env).
		// Restart required (see RestartPolicyFor) — the in-flight
		// conversation is lost, that's the documented Option 1 tradeoff.
		oldValue = inst.setAccountThreadSafe(candidate)
		// A new switch is not covered by an earlier intent (the CLI re-marks
		// it after SetField when --intended is given), and the resumed
		// conversation still ends in the old account's rejection, which must
		// not keep the session limited on the new one. A no-op set changes
		// neither.
		if oldValue != candidate {
			inst.IntendedSwitch = nil
			inst.resetLimitVerdict(time.Now())
		}

	case FieldIdleTimeout:
		// #1143: parses a Go duration like "30m"; 0 (or "0", "") disables.
		// Live: the next watcher tick reads the new value.
		oldValue = strconv.FormatInt(inst.IdleTimeoutSecs, 10)
		secs, perr := ParseIdleTimeoutFlag(strings.TrimSpace(value))
		if perr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
		}
		inst.withWriteLock(func() { inst.IdleTimeoutSecs = secs })

	case FieldWaitTimeout:
		// ASK-119: live; the wait timer's next tick reads the new value.
		inst.withReadLock(func() { oldValue = inst.WaitTimeout })
		norm, perr := normalizeWaitTimeout(value)
		if perr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
		}
		inst.withWriteLock(func() { inst.WaitTimeout = norm })

	case FieldContextLevel:
		// #2260: empty clears the override (inherit group/global); anything
		// else must be one of none/primer/full. Restart-required — the level
		// is baked into the spawn command's identity/primer flag.
		inst.withReadLock(func() { oldValue = inst.ContextLevel })
		trimmed := strings.TrimSpace(value)
		level := ""
		if trimmed != "" {
			norm, perr := NormalizeContextLevel(trimmed)
			if perr != nil {
				return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
			}
			level = norm
		}
		inst.withWriteLock(func() { inst.ContextLevel = level })

	case FieldInstructionsFile:
		// #3206: the value replaces the whole list; empty clears it.
		// Restart-required — the files are read into the identity block at
		// the next spawn.
		inst.withReadLock(func() { oldValue = strings.Join(inst.InstructionsFiles, ",") })
		files, perr := NormalizeInstructionsFiles([]string{value})
		if perr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
		}
		inst.withWriteLock(func() { inst.InstructionsFiles = files })

	case FieldPromptSuggestions:
		// Restart-required: the setting is an env var in the spawn command.
		inst.withReadLock(func() { oldValue = inst.PromptSuggestions })
		mode := ""
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			norm, perr := NormalizePromptSuggestions(trimmed)
			if perr != nil {
				inst.withWriteLock(func() { inst.PromptSuggestions = "" })
				return oldValue, nil, &MutationError{Field: field, Msg: perr.Error()}
			}
			mode = norm
		}
		inst.withWriteLock(func() { inst.PromptSuggestions = mode })

	case FieldModel:
		// #1436: persist the operator's selected model into the tool-specific
		// store each builder already reads on start/restart. The restart-side
		// consumption already prefers this per-session model over
		// [claude].default_model (#1431). Empty value clears the override (back
		// to the configured default). Restart-required — the running process
		// keeps the model it launched with.
		if !SupportsLaunchModel(inst.Tool) {
			return "", nil, &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("model selection is not supported for tool %q", inst.Tool),
			}
		}
		oldValue = inst.LaunchModelID()
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			if cerr := inst.ClearLaunchModel(); cerr != nil {
				return oldValue, nil, &MutationError{Field: field, Msg: cerr.Error()}
			}
		} else if aerr := inst.ApplyLaunchModel(trimmed); aerr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: aerr.Error()}
		}
		// Same as FieldAccount: a real change drops the old intent and
		// resets the transcript limit verdict; a no-op set does neither.
		if inst.LaunchModelID() != oldValue {
			inst.IntendedSwitch = nil
			inst.resetLimitVerdict(time.Now())
		}

	case FieldIntendedSwitch:
		if inst.IntendedSwitch != nil {
			oldValue = inst.IntendedSwitch.Reason
		}
		if reason := strings.TrimSpace(value); reason == "" {
			inst.IntendedSwitch = nil
		} else {
			inst.MarkIntendedSwitch(reason, DefaultIntendedSwitchTTL, time.Now())
		}

	case FieldTmuxSocket:
		if _, ok := agentpaths.HomeOverride(); ok {
			return oldValue, nil, &MutationError{Field: field, Msg: "changing the tmux socket is not supported with AGENT_DECK_HOME yet"}
		}
		inst.withReadLock(func() { oldValue = inst.TmuxSocketName })
		name := strings.TrimSpace(value)
		if name != "" && !tmuxSocketNamePattern.MatchString(name) {
			return oldValue, nil, &MutationError{Field: field, Msg: fmt.Sprintf("invalid tmux socket name %q: expected letters, digits, '.', '_' or '-' (max 64), or '' for the default server", name)}
		}
		if name == oldValue {
			break
		}
		if tmuxSessionRunning(inst) {
			return oldValue, nil, &MutationError{Field: field, Msg: "session is running: stop it first (agent-deck session stop <id>), then set tmux-socket and start it"}
		}
		inst.withWriteLock(func() { inst.TmuxSocketName = name })
		if ts := inst.GetTmuxSession(); ts != nil {
			ts.SocketName = name
		}

	case FieldFavorite:
		oldValue = strconv.FormatBool(inst.Favorite)
		fav, perr := strconv.ParseBool(strings.TrimSpace(value))
		if perr != nil {
			return oldValue, nil, &MutationError{Field: field, Msg: fmt.Sprintf("invalid favorite %q — expected true or false", value)}
		}
		inst.withWriteLock(func() {
			inst.favoriteCleared = inst.Favorite && !fav
			inst.Favorite = fav
		})

	case FieldPin:
		// pin-sessions: anchor the session to the top/bottom of its group,
		// exempt from the status/recency sort. "" clears the pin. Live: the
		// next rebuildFlatItems re-sorts and the row lands in its band.
		inst.withReadLock(func() { oldValue = string(inst.Pin) })
		switch PinMode(strings.TrimSpace(value)) {
		case PinNone, PinTop, PinBottom:
			inst.withWriteLock(func() { inst.Pin = PinMode(strings.TrimSpace(value)) })
		default:
			return oldValue, nil, &MutationError{
				Field: field,
				Msg:   fmt.Sprintf("invalid pin %q — expected 'top', 'bottom', or '' to unpin", value),
			}
		}

	default:
		return "", nil, &MutationError{
			Field: field,
			Msg:   fmt.Sprintf("invalid field: %s\nValid fields: %s", field, strings.Join(ValidMutableFields, ", ")),
		}
	}

	// A custom-tool conversation id belongs to one tool running one command at
	// one location. The three fields above are exactly the ones that can move a
	// live session out from under a binding it already holds, so the binding is
	// dropped here rather than merely disqualified at read time: the id is also
	// sitting in the pane's environment, and an id left there comes back the
	// moment anything reads the pane. Checked after the switch so it sees the
	// mutation that just happened, and skipped for tool-session-id itself,
	// which is establishing a binding rather than invalidating one.
	if field == FieldTool || field == FieldCommand || field == FieldPath {
		if invalidate := inst.invalidateGenericSessionBindingOnScopeChange(); invalidate != nil {
			postCommit = chainPostCommit(postCommit, invalidate)
		}
	}
	return oldValue, postCommit, nil
}

// chainPostCommit runs two post-commit side effects in order, dropping nils.
func chainPostCommit(first, second func()) func() {
	switch {
	case first == nil:
		return second
	case second == nil:
		return first
	}
	return func() {
		first()
		second()
	}
}

// setClaudeOptionBool flips a single bool inside the ClaudeOptions JSON
// wrapper. Empty wrapper → fresh ClaudeOptions{}, so legacy sessions
// (created before any options panel touched them) get a populated blob.
// Rejects on non-claude tools, since the launcher would never read it.
//
// The read-modify-write runs under the session's write lock: the TUI's
// preview reads ToolOptionsJSON under that lock (DisplayFields), and a web
// PATCH runs on its own goroutine (#3639).
func setClaudeOptionBool(inst *Instance, field, value string, get func(*ClaudeOptions) bool, set func(*ClaudeOptions, bool)) (oldVal string, err error) {
	inst.withWriteLock(func() { oldVal, err = setClaudeOptionBoolLocked(inst, field, value, get, set) })
	return oldVal, err
}

// setClaudeOptionBoolLocked is setClaudeOptionBool; the caller holds mu.
func setClaudeOptionBoolLocked(inst *Instance, field, value string, get func(*ClaudeOptions) bool, set func(*ClaudeOptions, bool)) (string, error) {
	if !IsClaudeCompatible(inst.Tool) {
		return "", &MutationError{
			Field: field,
			Msg:   fmt.Sprintf("%s only supported for claude-compatible tools (this session's tool is %q)", field, inst.Tool),
		}
	}
	opts, err := UnmarshalClaudeOptions(inst.ToolOptionsJSON)
	if err != nil {
		return "", &MutationError{Field: field, Msg: fmt.Sprintf("failed to read existing claude options: %v", err)}
	}
	if opts == nil {
		opts = &ClaudeOptions{}
	}
	oldVal := strconv.FormatBool(get(opts))
	b, perr := parseFieldBool(value)
	if perr != nil {
		return oldVal, &MutationError{Field: field, Msg: perr.Error()}
	}
	set(opts, b)
	raw, merr := MarshalToolOptions(opts)
	if merr != nil {
		return oldVal, &MutationError{Field: field, Msg: fmt.Sprintf("failed to serialize claude options: %v", merr)}
	}
	inst.ToolOptionsJSON = json.RawMessage(raw)
	return oldVal, nil
}

// makeSessionEnvPostCommit returns a closure that propagates the new session
// ID to a running tmux session via `tmux set-environment`. nil when no
// tmux session is bound; captures sess+socket+value so the closure can run
// after the caller drops instancesMu.
func makeSessionEnvPostCommit(inst *Instance, envName, value string) func() {
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess == nil {
		return nil
	}
	socket := inst.TmuxSocketName
	return func() {
		if tmuxSess.Exists() {
			_ = tmux.Exec(socket, "set-environment", "-t", tmuxSess.Name, envName, value).Run()
			// The write bypasses Session.SetEnvironment, so drop this
			// handle's env cache too: a status pass in this process would
			// otherwise read the old id back from the cache and rebind to
			// it (CLAUDE_SESSION_ID is cached for minutes since #3657).
			tmuxSess.InvalidateEnvCache()
		}
	}
}

// makeGenericSessionEnvPostCommit publishes a custom-tool conversation id into
// every tmux variable that can carry it: the tool's own session_id_env when
// configured, and always the agent-deck-owned fallback, so a pane restarted
// without a config-declared variable can still surrender its id.
func makeGenericSessionEnvPostCommit(inst *Instance, value string, names []string) func() {
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess == nil || len(names) == 0 {
		return nil
	}
	socket := inst.TmuxSocketName
	return func() {
		if !tmuxSess.Exists() {
			return
		}
		for _, envName := range names {
			// An empty value is a removal, not a variable set to "". Left set,
			// the pane still answers "yes, I have an id" with an empty string,
			// and the read side has to treat that as a value it must reason
			// about rather than as an absence.
			if value == "" {
				_ = tmux.Exec(socket, "set-environment", "-u", "-t", tmuxSess.Name, envName).Run()
				continue
			}
			_ = tmux.Exec(socket, "set-environment", "-t", tmuxSess.Name, envName, value).Run()
		}
		tmuxSess.InvalidateEnvCache()
	}
}

// IsValidSessionColor validates a per-session color tint (issue #391).
// Accepts "", "#RRGGBB" hex, or ANSI 256-palette decimal "0".."255".
func IsValidSessionColor(v string) bool {
	if v == "" {
		return true
	}
	if len(v) == 7 && v[0] == '#' {
		for i := 1; i < 7; i++ {
			c := v[i]
			ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !ok {
				return false
			}
		}
		return true
	}
	if len(v) == 0 || len(v) > 3 {
		return false
	}
	n := 0
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n >= 0 && n <= 255
}

func parseFieldBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off", "":
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean %q — expected true/false", v)
}
