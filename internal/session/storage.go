package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/health"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var storageLog = logging.ForComponent(logging.CompStorage)

// fixMalformedTildePath fixes paths where the UI textinput suggestion appended
// instead of replacing, producing paths like "/some/path~/actual/path".
// Returns the path starting from the last "~/" occurrence.
func fixMalformedTildePath(path string) string {
	if idx := strings.Index(path, "~/"); idx > 0 {
		return path[idx:]
	}
	return path
}

// normalizeLegacyBakedClaudeCommand rewrites narrow pre-#3008 global-search
// baked command strings stored on claude rows back to the plain "claude" tool
// command so buildClaudeResumeCommand rebuilds the launch line instead of
// splicing the baked string after its own exec (exit 127).
//
// Only these exact baked shapes are rewritten; anything else is untouched:
//   - [CLAUDE_CONFIG_DIR=<dir>] exec claude (--resume|--session-id) <id> [perm-flag]
//   - exec CLAUDE_CONFIG_DIR=<dir> claude [(--resume|--session-id) <id>] [perm-flag]
// where perm-flag is at most one of --dangerously-skip-permissions or
// --allow-dangerously-skip-permissions.
func normalizeLegacyBakedClaudeCommand(tool, command string) string {
	if tool != "claude" || command == "" || command == "claude" {
		return command
	}
	trimmed := strings.TrimSpace(command)
	spans, ok := shellwords.CommandSpans(trimmed)
	if !ok || len(spans) != 1 || spans[0].Text != trimmed {
		return command
	}
	words, ok := shellwords.Split(trimmed)
	if !ok || len(words) < 3 {
		return command
	}

	isClaudeConfigDir := func(w string) bool {
		v, ok := strings.CutPrefix(w, "CLAUDE_CONFIG_DIR=")
		return ok && v != ""
	}

	var rest []string
	requireIDFlag := false
	switch {
	case words[0] == "exec" && words[1] == "claude":
		rest = words[2:]
		requireIDFlag = true
	case isClaudeConfigDir(words[0]) && words[1] == "exec" && len(words) >= 4 && words[2] == "claude":
		rest = words[3:]
		requireIDFlag = true
	case words[0] == "exec" && isClaudeConfigDir(words[1]) && words[2] == "claude":
		rest = words[3:]
	default:
		return command
	}

	if len(rest) >= 2 && (rest[0] == "--resume" || rest[0] == "--session-id") {
		if rest[1] == "" || strings.HasPrefix(rest[1], "-") {
			return command
		}
		rest = rest[2:]
	} else if requireIDFlag {
		return command
	}

	if len(rest) == 1 && (rest[0] == "--dangerously-skip-permissions" || rest[0] == "--allow-dangerously-skip-permissions") {
		rest = rest[1:]
	}
	if len(rest) != 0 {
		return command
	}
	return "claude"
}

// StorageData represents the JSON structure for persistence (kept for migration/compat)
type StorageData struct {
	Instances []*InstanceData `json:"instances"`
	Groups    []*GroupData    `json:"groups,omitempty"` // Persist empty groups
	UpdatedAt time.Time       `json:"updated_at"`
}

// InstanceData represents the serializable session data
type InstanceData struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	ProjectPath        string `json:"project_path"`
	GroupPath          string `json:"group_path"`
	Order              int    `json:"order"`
	ParentSessionID    string `json:"parent_session_id,omitempty"`    // Links to parent session (sub-session support)
	IsConductor        bool   `json:"is_conductor,omitempty"`         // True if this session is a conductor orchestrator
	NoTransitionNotify bool   `json:"no_transition_notify,omitempty"` // Suppress transition event dispatch
	TitleLocked        bool   `json:"title_locked,omitempty"`         // #697: block Claude session-name sync into Title
	// Acknowledged and AcknowledgedAt carry the user's "seen" mark from the
	// acknowledged columns into a rebuilt session, so a reload does not undo it.
	Acknowledged   bool      `json:"-"`
	AcknowledgedAt time.Time `json:"-"`
	// ConductorName mirrors Instance.ConductorName, the stable conductor key.
	// Lives in the tool_data extras zone (conductor_identity.go).
	ConductorName string `json:"conductor_name,omitempty"`
	// ReportsTo mirrors Instance.ReportsTo (tool_data extras zone, issue #3165).
	ReportsTo string `json:"reports_to,omitempty"`
	// SubcommandPassthrough mirrors Instance.SubcommandPassthrough (#1821).
	// Persisted via the tool_data extras zone (see
	// WriteSubcommandPassthroughToToolData), not a dedicated SQL column, so
	// it round-trips across binary versions without a schema migration.
	SubcommandPassthrough bool `json:"subcommand_passthrough,omitempty"`
	TrackCommandExit      bool `json:"track_command_exit,omitempty"`
	// PiSocketExported mirrors Instance.PiSocketExported (tool_data extras zone).
	PiSocketExported bool `json:"pi_socket_exported,omitempty"`
	// LaunchedTool mirrors Instance.LaunchedTool (tool_data extras zone, written
	// only by the launch's targeted write).
	LaunchedTool        string    `json:"launched_tool,omitempty"`
	AutoName            bool      `json:"auto_name,omitempty"`             // marks Title as a machine-generated quick-session handle
	AutoNameDescription string    `json:"auto_name_description,omitempty"` // last captured Claude task description for an AutoName session
	Command             string    `json:"command"`
	Wrapper             string    `json:"wrapper,omitempty"`
	Tool                string    `json:"tool"`
	Status              Status    `json:"status"`
	CreatedAt           time.Time `json:"created_at"`
	LastAccessedAt      time.Time `json:"last_accessed_at,omitempty"`
	// LastStartedAt mirrors Instance.LastStartedAt (issue #30 / #1704 fix).
	// Persisted via the tool_data extras zone (see last_started_persist.go),
	// not a typed SQL column. Zero means unknown (old record or never
	// started).
	LastStartedAt time.Time `json:"last_started_at,omitempty"`
	// GenericSessionID is the custom [tools.*] conversation id (extras zone),
	// with the tool/location scope it is only resumable under.
	GenericSessionID       string    `json:"generic_session_id,omitempty"`
	GenericDetectedAt      time.Time `json:"generic_detected_at,omitempty"`
	GenericSessionTool     string    `json:"generic_session_tool,omitempty"`
	GenericSessionCommand  string    `json:"generic_session_command,omitempty"`
	GenericSessionLocation string    `json:"generic_session_location,omitempty"`
	// LastActivityAt mirrors Instance.lastActivityAt (issue #1846): durable
	// hook-evidenced activity, persisted via the tool_data extras zone (see
	// last_activity_persist.go). Zero means unknown (old record or never
	// active).
	LastActivityAt time.Time `json:"last_activity_at,omitempty"`
	// HookLag mirrors Instance.hookLag (status-light audit defect B): the
	// persisted completed-turn samples, extras zone (see hook_lag.go).
	HookLag      hookLagRecord `json:"hook_lag,omitempty"`
	ArchivedAt   time.Time     `json:"archived_at,omitempty"`
	SupersededBy string        `json:"superseded_by,omitempty"`
	Supersedes   string        `json:"supersedes,omitempty"`
	TmuxSession  string        `json:"tmux_session"`
	// TmuxSocketName is the tmux -L selector captured at Instance creation
	// (issue #687, v1.7.50). Empty for pre-v1.7.50 rows — those keep hitting
	// the default server after upgrade.
	TmuxSocketName string `json:"tmux_socket_name,omitempty"`

	// Worktree support
	WorktreePath     string `json:"worktree_path,omitempty"`
	WorktreeRepoRoot string `json:"worktree_repo_root,omitempty"`
	WorktreeBranch   string `json:"worktree_branch,omitempty"`

	// Account is the per-session named account (issue #924). See
	// Instance.Account for full semantics.
	Account string `json:"account,omitempty"`

	// Pin anchors the session to the top/bottom of its group (pin-sessions).
	// Round-trips through the pin column. Empty = not pinned.
	Pin PinMode `json:"pin,omitempty"`

	// Claude session (persisted for resume after app restart)
	ClaudeSessionID  string    `json:"claude_session_id,omitempty"`
	ClaudeDetectedAt time.Time `json:"claude_detected_at,omitempty"`
	// #1815: true when ClaudeSessionID came from a disk scan and was never
	// verified as this session's own. Persisted so the taint survives a
	// process restart and the id can never launder itself into a resumable
	// one just by being written and read back.
	ClaudeSessionIDUnverified bool `json:"claude_session_id_unverified,omitempty"`

	// Gemini session (persisted for resume after app restart)
	GeminiSessionID  string    `json:"gemini_session_id,omitempty"`
	GeminiDetectedAt time.Time `json:"gemini_detected_at,omitempty"`
	GeminiYoloMode   *bool     `json:"gemini_yolo_mode,omitempty"`
	GeminiModel      string    `json:"gemini_model,omitempty"`

	// Antigravity CLI conversation binding (persisted in tool_data extras zone)
	AntigravitySessionID  string    `json:"antigravity_session_id,omitempty"`
	AntigravityDetectedAt time.Time `json:"antigravity_detected_at,omitempty"`
	// AntigravityForkParentID is the parent conversation a fork child excludes
	// until it binds its own (persisted in tool_data extras zone).
	AntigravityForkParentID string `json:"antigravity_fork_parent_id,omitempty"`

	// OpenCode session (persisted for resume after app restart)
	OpenCodeSessionID  string    `json:"opencode_session_id,omitempty"`
	OpenCodeDetectedAt time.Time `json:"opencode_detected_at,omitempty"`
	// OpenCodeSessionDir rides the tool_data extras zone, keyed to the id.
	OpenCodeSessionDir string `json:"opencode_session_dir,omitempty"`

	// Codex session (persisted for resume after app restart)
	CodexSessionID  string    `json:"codex_session_id,omitempty"`
	CodexDetectedAt time.Time `json:"codex_detected_at,omitempty"`

	// Latest user input for context
	LatestPrompt string `json:"latest_prompt,omitempty"`
	Notes        string `json:"notes,omitempty"`

	// Tool-specific launch options (generic for all tools: claude, codex, etc.)
	ToolOptionsJSON json.RawMessage `json:"tool_options,omitempty"`

	// MCP tracking (persisted for sync status display)
	LoadedMCPNames []string `json:"loaded_mcp_names,omitempty"`

	// Plugin channels (persisted for --channels CLI flag on Claude restart)
	Channels []string `json:"channels,omitempty"`

	// Plugins is the catalog-key list of Claude Code plugins enabled for
	// this session (RFC docs/rfc/PLUGIN_ATTACH.md). Resolved through
	// [plugins.<name>] in ~/.agent-deck/config.toml at spawn time and
	// emitted as enabledPlugins[<id>] = true in the per-session scratch
	// settings.json by EnsureWorkerScratchConfigDir.
	Plugins []string `json:"plugins,omitempty"`

	// PluginChannelLinkDisabled mirrors Instance.PluginChannelLinkDisabled
	// (RFC §4.7) for state.db round-trip.
	PluginChannelLinkDisabled bool `json:"plugin_channel_link_disabled,omitempty"`

	// AutoLinkedChannels mirrors Instance.AutoLinkedChannels (RFC §4.7,
	// fixes G4/C2). Persisted so reconciliation can clean up channels
	// auto-added in a previous session even after the user toggles
	// PluginChannelLinkDisabled or removes the plugin from the catalog.
	AutoLinkedChannels []string `json:"auto_linked_channels,omitempty"`

	// User-supplied claude CLI tokens, appended to every start/resume/fork
	// command. Persisted so restarts preserve custom flags like --agent/--model.
	ExtraArgs []string `json:"extra_args,omitempty"`

	// Color is an optional per-session TUI row tint (issue #391). Empty = no tint.
	Color string `json:"color,omitempty"`

	// Sandbox support
	Sandbox          *SandboxConfig `json:"sandbox,omitempty"`
	SandboxContainer string         `json:"sandbox_container,omitempty"`

	// SSH remote support
	SSHHost       string `json:"ssh_host,omitempty"`
	SSHRemotePath string `json:"ssh_remote_path,omitempty"`

	// Multi-repo support
	MultiRepoEnabled   bool                            `json:"multi_repo_enabled,omitempty"`
	AdditionalPaths    []string                        `json:"additional_paths,omitempty"`
	MultiRepoTempDir   string                          `json:"multi_repo_temp_dir,omitempty"`
	MultiRepoWorktrees []statedb.MultiRepoWorktreeData `json:"multi_repo_worktrees,omitempty"`

	// IdleTimeoutSecs mirrors Instance.IdleTimeoutSecs (#1143). 0 = disabled.
	IdleTimeoutSecs int64 `json:"idle_timeout_secs,omitempty"`
	// Favorite mirrors Instance.Favorite (tool_data extras zone).
	Favorite bool `json:"favorite,omitempty"`

	// IdentityInjectionDisabled mirrors Instance.IdentityInjectionDisabled.
	// Lives in the tool_data extras zone (identity_injection_persist.go).
	IdentityInjectionDisabled bool `json:"identity_injection_disabled,omitempty"`

	// ContextLevel mirrors Instance.ContextLevel (issue #2260). Lives in the
	// tool_data extras zone (context_level_persist.go).
	ContextLevel string `json:"context_level,omitempty"`

	// InstructionsFiles mirrors Instance.InstructionsFiles (issue #3206).
	// Lives in the tool_data extras zone (instructions_files_persist.go).
	InstructionsFiles []string `json:"instructions_files,omitempty"`

	// QueuedMessage mirrors Instance.QueuedMessage (tool_data extras zone,
	// queued_start.go).
	QueuedMessage string `json:"queued_message,omitempty"`

	// PromptSuggestions mirrors Instance.PromptSuggestions (tool_data extras
	// zone, prompt_suggestions.go).
	PromptSuggestions string `json:"prompt_suggestions,omitempty"`

	// WaitTimeout mirrors Instance.WaitTimeout (tool_data extras zone,
	// wait_timer.go).
	WaitTimeout string `json:"wait_timeout,omitempty"`

	// IntendedSwitch mirrors Instance.IntendedSwitch (tool_data extras zone,
	// intended_switch.go).
	IntendedSwitch *IntendedSwitch `json:"intended_switch,omitempty"`

	// LimitVerdictResetAt mirrors Instance.LimitVerdictResetAt (tool_data
	// extras zone, limit_verdict_reset.go).
	LimitVerdictResetAt time.Time `json:"limit_verdict_reset_at,omitempty"`

	// DeepSeekTask mirrors Instance.DeepSeekTask (PR #1942 review, P1c).
	// Persisted via the tool_data extras zone (see deepseek_task_persist.go).
	// Empty for every profile but headless.
	DeepSeekTask string `json:"deepseek_task,omitempty"`

	// HermesSessionID mirrors Instance.HermesSessionID (issue #2582), stored in
	// the tool_data extras zone (hermes_session_persist.go).
	HermesSessionID string `json:"hermes_session_id,omitempty"`
	// HermesDetectedAt is when the binding was recorded (tool_data
	// hermes_detected_at); restart compares it with the hook record.
	HermesDetectedAt time.Time `json:"-"`

	KimiSessionID  string    `json:"kimi_session_id,omitempty"`
	KimiDetectedAt time.Time `json:"-"`
}

// GroupData represents serializable group data
type GroupData struct {
	storageSnapshot *groupStorageSnapshot

	Name        string `json:"name"`
	Path        string `json:"path"`
	Expanded    bool   `json:"expanded"`
	Order       int    `json:"order"`
	DefaultPath string `json:"default_path,omitempty"`
	// MaxConcurrent caps simultaneous running sessions in this group (v1.9.1).
	// 0 = unlimited (legacy default for groups predating this field); 1 = serial
	// (default for newly-created groups); N>=2 = bounded parallelism.
	MaxConcurrent int `json:"max_concurrent,omitempty"`
}

// Storage handles persistence of session data via SQLite.
// Thread-safe with mutex protection for concurrent access within a single process.
// Multiple processes share data via SQLite WAL mode.
type Storage struct {
	db      *statedb.StateDB
	dbPath  string     // Path to state.db (for change detection)
	profile string     // The profile this storage is for
	mu      sync.Mutex // Protects operations during transition
}

// NewStorageWithProfile creates a storage instance for a specific profile.
// If profile is empty, uses the effective profile (from env var or config).
// Automatically runs migration from old layout if needed, then opens SQLite.
// If sessions.json exists and state.db is empty, auto-migrates data.
func NewStorageWithProfile(profile string) (*Storage, error) {
	// Run profile layout migration if needed (safe to call multiple times)
	needsMigration, err := NeedsMigration()
	if err != nil {
		storageLog.Warn("migration_check_failed", slog.String("error", err.Error()))
	} else if needsMigration {
		result, err := MigrateToProfiles()
		if err != nil {
			return nil, fmt.Errorf("migration failed: %w", err)
		}
		if result.Migrated {
			storageLog.Info("migration_complete", slog.String("message", result.Message))
		}
	}

	// Get effective profile, guarding against silently auto-creating a
	// profile that was merely inferred from CLAUDE_CONFIG_DIR (#1790).
	effectiveProfile, err := ResolveProfileForStorage(profile)
	if err != nil {
		return nil, err
	}

	// Get profile directory
	profileDir, err := GetProfileDir(effectiveProfile)
	if err != nil {
		return nil, err
	}

	// A brand-new store is only created when the profile has no store under
	// the other data root (stray XDG store incidents, 2026-09-19/20).
	if err := guardNewProfileStore(effectiveProfile, profileDir); err != nil {
		return nil, err
	}

	// Ensure directory exists with secure permissions (0700 = owner only)
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create storage directory: %w", err)
	}

	// Open SQLite database
	dbPath := filepath.Join(profileDir, "state.db")
	db, err := statedb.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open state database: %w", err)
	}

	// Create tables if they don't exist.
	// Retry transient lock contention because daemon/background writers may hold
	// short-lived transactions during startup.
	if err := migrateStateDBWithRetry(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to migrate state database: %w", err)
	}

	// Identity check after the schema migration (which only creates or
	// upgrades tables) and before any session row is read or written: the
	// store must belong to the profile this process resolved (see
	// statedb.BindProfile).
	if err := db.BindProfile(statedb.ProfileNameForDir(profileDir)); err != nil {
		db.Close()
		return nil, fmt.Errorf("profile %q: %w", effectiveProfile, err)
	}

	// Auto-migrate from sessions.json if state.db is empty
	jsonPath := filepath.Join(profileDir, "sessions.json")
	if _, jsonErr := os.Stat(jsonPath); jsonErr == nil {
		empty, emptyErr := db.IsEmpty()
		if emptyErr == nil && empty {
			nInst, nGroups, migrateErr := statedb.MigrateFromJSON(jsonPath, db)
			if migrateErr != nil {
				storageLog.Warn("json_migration_failed", slog.String("error", migrateErr.Error()))
				// Continue with empty database rather than failing completely
			} else {
				storageLog.Info("migrated_from_json",
					slog.Int("instances", nInst),
					slog.Int("groups", nGroups))
				// Rename sessions.json to sessions.json.migrated as safety backup
				migratedPath := jsonPath + ".migrated"
				if renameErr := os.Rename(jsonPath, migratedPath); renameErr != nil {
					storageLog.Warn("json_rename_failed", slog.String("error", renameErr.Error()))
				}
			}
		}
	}

	if err := pruneImageUploadsOnStartup(profileDir); err != nil {
		storageLog.Warn("image_upload_cleanup_failed", slog.String("error", err.Error()))
	}

	if err := pruneHookArtifactsOnStartup(); err != nil {
		storageLog.Warn("hook_cleanup_failed", slog.String("error", err.Error()))
	}

	return &Storage{
		db:      db,
		dbPath:  dbPath,
		profile: effectiveProfile,
	}, nil
}

// NewReadOnlyStorageWithProfile opens an existing session database without
// creating directories/files, migrating schema, changing SQLite journal
// state, or checkpointing WAL files.
func NewReadOnlyStorageWithProfile(profile string) (*Storage, error) {
	return newReadOnlyStorageWithProfile(profile, statedb.OpenReadOnly)
}

// NewLiveReadOnlyStorageWithProfile reads committed WAL state for authoritative
// live catalogs and preflight. It does not initialize schema or write rows.
func NewLiveReadOnlyStorageWithProfile(profile string) (*Storage, error) {
	return newReadOnlyStorageWithProfile(profile, statedb.OpenReadOnlyLive)
}

func newReadOnlyStorageWithProfile(profile string, open func(string) (*statedb.StateDB, error)) (*Storage, error) {
	effectiveProfile, err := ResolveProfileForStorage(profile)
	if err != nil {
		return nil, err
	}
	dbPath, err := GetDBPathForProfile(effectiveProfile)
	if err != nil {
		return nil, err
	}
	db, err := open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open state database read-only: %w", err)
	}
	// A read-only handle cannot write to the wrong store, so a stamp it cannot
	// confirm is a warning, never a refusal: the statusline, the remote
	// catalog and other readers keep working while the writable open reports
	// the mismatch.
	if err := db.BindProfile(statedb.ProfileNameForDir(filepath.Dir(dbPath))); err != nil {
		storageLog.Warn("profile_stamp_unconfirmed_read_only",
			slog.String("profile", effectiveProfile),
			slog.String("error", err.Error()))
	}
	return &Storage{db: db, dbPath: dbPath, profile: effectiveProfile}, nil
}

// Profile returns the profile name this storage is using
func (s *Storage) Profile() string {
	return s.profile
}

// Path returns the database path this storage is using
func (s *Storage) Path() string {
	return s.dbPath
}

// GetDB returns the underlying StateDB for direct access (status writes, heartbeat, etc.)
func (s *Storage) GetDB() *statedb.StateDB {
	return s.db
}

// Close closes the underlying database connection.
func (s *Storage) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func migrateStateDBWithRetry(db *statedb.StateDB) error {
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		if err := db.Migrate(); err == nil {
			return nil
		} else {
			lastErr = err
			if !isSQLiteBusyError(err) {
				return err
			}
		}
		time.Sleep(time.Duration(100*(attempt+1)) * time.Millisecond)
	}
	return lastErr
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked")
}

// Save persists instances to SQLite
// DEPRECATED: Use SaveWithGroups to ensure groups are not lost
func (s *Storage) Save(instances []*Instance) error {
	return s.SaveWithGroups(instances, nil)
}

// SaveWithGroups persists instances and groups to SQLite.
// Converts Instance objects to database rows, then batch-upserts in a transaction.
//
// UPSERT-ONLY (#1550): this path never deletes rows. It used to route through
// statedb.SaveInstances, whose `DELETE FROM instances WHERE id NOT IN (...)`
// sweep let any process holding a stale snapshot silently delete sessions a
// concurrent process created after that snapshot was loaded (the TUI-side twin
// of #909/#1031). Deletions must be explicit and targeted instead:
// DeleteInstance / RemoveSessionAndVerify at the moment the user deletes a
// session, or statedb.ClearAllInstances for an intentional full wipe.
func (s *Storage) SaveWithGroups(instances []*Instance, groupTree *GroupTree) error {
	rows, err := s.saveWithGroups(instances, groupTree)
	if err == nil {
		s.refreshCommittedGroupTitles(instances, rows)
	}
	return err
}

func (s *Storage) saveWithGroups(instances []*Instance, groupTree *GroupTree) ([]*statedb.InstanceRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("storage database not initialized")
	}
	UpdateClaudeSessionsWithDedup(instances)
	updates := make([]statedb.InstanceSnapshot, len(instances))
	clearIntents := make([]bool, len(instances))
	antigravityClearIntents := make([]bool, len(instances))
	launchesWritten := make([]bool, len(instances))
	for i, inst := range instances {
		if inst == nil {
			return nil, fmt.Errorf("nil instance")
		}
		launchesWritten[i] = inst.launchUnrecorded.Load()
		row, err := instanceToRow(inst)
		if err != nil {
			return nil, err
		}
		updates[i].Desired = row
		clearIntents[i] = inst.genericSessionIDCleared
		inst.mu.RLock()
		antigravityClearIntents[i] = inst.antigravitySessionCleared
		inst.mu.RUnlock()
		if snapshot := inst.storageSnapshot; snapshot != nil && snapshot.dbPath == s.dbPath {
			updates[i].Original = snapshot.original
			updates[i].Stored = snapshot.stored
		}
	}
	groupBatch, err := s.prepareGroupSave(groupTree)
	if err != nil {
		return nil, err
	}
	result, err := s.db.MergeRegistrySnapshots(updates, groupBatch.updates)
	if err != nil {
		return nil, fmt.Errorf("failed to save instances: %w", err)
	}
	for i, inst := range instances {
		// Only the submitted representation was saved. Reading the live model
		// again here could acknowledge edits made while this save was in flight.
		original := statedb.CloneInstanceRow(updates[i].Desired)
		if launchesWritten[i] {
			inst.launchUnrecorded.CompareAndSwap(true, false) // the save recorded the launch
		}
		if clearIntents[i] {
			inst.genericSessionIDCleared = false
			original.ToolData = WriteGenericSessionIDToToolData(original.ToolData, "", time.Time{}, false)
			original.ToolData = WriteGenericSessionScopeToToolData(original.ToolData, "", "", "", false)
		}
		if antigravityClearIntents[i] {
			inst.mu.Lock()
			inst.antigravitySessionCleared = false
			inst.mu.Unlock()
			original.ToolData = stripAntigravityClearFromToolData(original.ToolData)
		}
		s.rememberInstanceSnapshot(inst, original, result.Instances[i])
	}
	s.finishGroupSave(groupBatch, result.Groups)
	_ = s.db.Touch()
	return result.Instances, nil
}

// instanceStorageSnapshot belongs to the returned Instance, not to the Storage
// handle's most recent load. Keep both representations: after a merge the caller
// can still hold stale unedited fields, which must not become future edit intent.
type instanceStorageSnapshot struct {
	dbPath   string
	profile  string // the Storage's profile: where a queued message is sent
	original *statedb.InstanceRow
	stored   *statedb.InstanceRow
}

// ForgetStorageSnapshot drops what the instance remembers of its stored row.
// An undoable delete calls it once the row is gone: an undo then re-saves the
// session as a new row instead of failing the registry's stale-deletion
// check against a row that no longer exists.
func (i *Instance) ForgetStorageSnapshot() {
	if i != nil {
		i.storageSnapshot = nil
	}
}

func (s *Storage) rememberInstanceSnapshot(inst *Instance, original, stored *statedb.InstanceRow) {
	inst.restartDB.Store(s.db)
	inst.storageSnapshot = &instanceStorageSnapshot{
		dbPath:   s.dbPath,
		profile:  s.profile,
		original: statedb.CloneInstanceRow(original),
		stored:   statedb.CloneInstanceRow(stored),
	}
}

// CommitNativeHarnessSwitch persists a same-harness switch after its lifecycle
// work has completed. Unlike SaveWithGroups, it does not replay a full stale
// registry snapshot: it compare-and-swaps the source identity and writes only
// account, tool, and native-ID fields. Monitor status changes and unrelated
// sessions/edits therefore survive, while a changed account, command, path, or
// native ID refuses recovery rather than overwriting a newer operation.
func (s *Storage) CommitNativeHarnessSwitch(inst *Instance, result *HarnessSwitchResult) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}
	if inst == nil || result == nil || !result.Committed || result.nativeSource.InstanceID == "" || result.nativeTarget.InstanceID == "" {
		return fmt.Errorf("native harness switch commit is incomplete")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	source := nativeSwitchStorageIdentity(result.nativeSource)
	target := nativeSwitchStorageIdentity(result.nativeTarget)
	// A move of the conversation to another account or harness resets the
	// transcript limit verdict in the same CAS (the moved transcript still
	// ends in the old account's rejection); a rollback restores what the
	// move replaced. An acknowledgement writes nothing.
	var limitState *limitSwitchState
	if !result.nativeStorageAcknowledgement {
		switch {
		case result.nativeRevert:
			st := result.nativeRevertLimit
			limitState = &st
		case source.Account != target.Account || source.Tool != target.Tool:
			st := limitSwitchStateAfterMove(captureLimitSwitchState(inst), target.Account, time.Now())
			limitState = &st
		}
	}
	if limitState != nil {
		target.ToolDataExtras = limitSwitchToolData(*limitState)
	}
	var (
		committed *statedb.InstanceRow
		err       error
	)
	if result.nativeStorageAcknowledgement {
		// The CAS already succeeded, but writing its journal acknowledgement
		// failed. A reloaded target can only confirm that exact durable target;
		// it must not retry the source-bound CAS or replay lifecycle work.
		committed, err = s.db.ConfirmNativeHarnessSwitchTarget(target)
	} else {
		committed, err = s.db.CommitNativeHarnessSwitch(source, target)
	}
	if err != nil {
		return fmt.Errorf("commit native harness switch: %w", err)
	}
	// A completed-journal retry starts from the old registry row. Reconcile the
	// exact already-executed mutation here; no stop/start/prompt lifecycle work
	// is replayed merely to repair storage.
	inst.Tool, inst.Account = result.nativeTarget.Tool, result.nativeTarget.Account
	inst.ClaudeSessionID, inst.CodexSessionID = result.nativeTarget.ClaudeID, result.nativeTarget.CodexID
	if limitState != nil {
		inst.applyLimitSwitchState(*limitState)
	}
	desired, err := instanceToRow(inst)
	if err != nil {
		return err
	}
	s.rememberInstanceSnapshot(inst, desired, committed)
	if err := completeNativeHarnessSwitchJournal(result); err != nil {
		return err
	}
	_ = s.db.Touch()
	return nil
}

// FinalizeCrossHarnessSupersession is the durable replacement boundary for a
// ready fresh target. It updates only the exact source and target rows in one
// SQLite transaction: source becomes archived with a reversible successor ID,
// and target becomes active with its predecessor ID. No transcript/runtime is
// deleted or overwritten, and a failed CAS leaves the source visible.
func (s *Storage) FinalizeCrossHarnessSupersession(source, target *Instance) error {
	if s == nil || s.db == nil || source == nil || target == nil {
		return fmt.Errorf("cross-harness supersession storage is incomplete")
	}
	if source.ID == "" || target.ID == "" || source.ID == target.ID {
		return fmt.Errorf("cross-harness supersession has invalid source/target IDs")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sourceIdentity := statedb.NativeHarnessSwitchIdentity{
		ID: source.ID, Tool: source.Tool, Account: source.Account, ProjectPath: source.ProjectPath, Command: source.Command,
		ClaudeSessionID: source.ClaudeSessionID, CodexSessionID: source.CodexSessionID, ParentSessionID: source.ParentSessionID,
	}
	targetIdentity := statedb.NativeHarnessSwitchIdentity{
		ID: target.ID, Tool: target.Tool, Account: target.Account, ProjectPath: target.ProjectPath, Command: target.Command,
		ClaudeSessionID: target.ClaudeSessionID, CodexSessionID: target.CodexSessionID, ParentSessionID: target.ParentSessionID,
	}
	_, _, err := s.db.CommitCrossHarnessSupersession(sourceIdentity, targetIdentity, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("commit cross-harness supersession: %w", err)
	}
	_ = s.db.Touch()
	return nil
}

func nativeSwitchStorageIdentity(identity switchIdentity) statedb.NativeHarnessSwitchIdentity {
	tool := identity.StorageTool
	if tool == "" { // version-2 journals stored only the canonical harness.
		tool = identity.Tool
	}
	return statedb.NativeHarnessSwitchIdentity{
		ID: identity.InstanceID, Tool: tool, Account: identity.Account,
		ProjectPath: identity.ProjectPath, Command: identity.Command,
		ClaudeSessionID: identity.ClaudeID, CodexSessionID: identity.CodexID,
	}
}

// UpdateTitleIfUnlocked sets an instance's title with a single conditional
// UPDATE that only applies while the row is still unlocked at write time —
// see StateDB.UpdateTitleIfUnlocked for why this must be a targeted write
// rather than a full instance-list round-trip.
func (s *Storage) UpdateTitleIfUnlocked(id, title string) (applied bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return false, fmt.Errorf("storage database not initialized")
	}

	applied, err = s.db.UpdateTitleIfUnlocked(id, title)
	if err != nil {
		return false, fmt.Errorf("failed to update title for instance %s: %w", id, err)
	}
	if applied {
		_ = s.db.Touch()
	}
	return applied, nil
}

// DeleteInstance removes a single instance from the database by ID.
// This ensures the row is immediately removed, preventing resurrection on reload.
func (s *Storage) DeleteInstance(id string) error {
	cleanup, err := s.DeleteInstanceDeferredCleanup(id)
	if err != nil {
		return err
	}
	cleanup()
	return nil
}

// DeleteInstanceDeferredCleanup commits the registry deletion and returns its
// best-effort hook cleanup separately. UI callers must run cleanup in a command
// so filesystem scans and registry contention cannot block the message handler.
// On deletion failure no cleanup is returned. The cleanup does not use Storage
// and can run after it closes.
func (s *Storage) DeleteInstanceDeferredCleanup(id string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, fmt.Errorf("storage database not initialized")
	}
	if err := s.db.DeleteInstance(id); err != nil {
		return nil, fmt.Errorf("failed to delete instance %s: %w", id, err)
	}
	_ = s.db.Touch()
	profileDir := filepath.Dir(s.dbPath)
	return func() {
		if err := cleanupImageUploads(profileDir, id); err != nil {
			storageLog.Warn("image_upload_cleanup_failed", slog.String("id", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(id), "\n", ""), "\r", "")), slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
		}
		if err := pruneHookArtifacts(id); err != nil {
			storageLog.Warn("hook_cleanup_failed", slog.String("id", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(id), "\n", ""), "\r", "")), slog.String("error", strings.ReplaceAll(strings.ReplaceAll(logging.SanitizeValue(err.Error()), "\n", ""), "\r", "")))
		}
		removeLaunchEnvFiles(id)
	}, nil
}

// DeleteGroupSubtree removes a group and all of its descendants from the groups
// table without snapshot conflict checks. Interactive edits use GroupTree
// mutations with SaveWithGroups so member changes and deletion are atomic.
func (s *Storage) DeleteGroupSubtree(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}

	if err := s.db.DeleteGroupSubtree(path); err != nil {
		return fmt.Errorf("failed to delete group subtree %s: %w", path, err)
	}

	_ = s.db.Touch()
	return nil
}

// WriteAutoNameDescription persists a single auto-named session's last captured
// Claude task description via a targeted column update — no whole-row rewrite,
// no full-table reconcile (see statedb.WriteAutoNameDescription). This lets the
// archive path snapshot the display name without a full save.
func (s *Storage) WriteAutoNameDescription(id, description string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}

	if err := s.db.WriteAutoNameDescription(id, description); err != nil {
		return fmt.Errorf("failed to persist auto-name description for %s: %w", id, err)
	}

	_ = s.db.Touch()
	return nil
}

// InstanceExists returns true iff a row with the given id is currently
// persisted. Used by RemoveSessionAndVerify to confirm a DELETE actually
// landed (issue #909).
func (s *Storage) InstanceExists(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return false, fmt.Errorf("storage database not initialized")
	}
	return s.db.InstanceExists(id)
}

// ErrRemovalNotPersistent is returned by RemoveSessionAndVerify when, after
// retries, the row is still observed in the database. The most likely cause
// is a concurrent SaveInstances rewrite from another agent-deck process
// that loaded the instances slice before this DELETE landed and re-inserted
// the row via INSERT OR REPLACE.
//
// Surfacing this as a real error (rather than silently printing "✓ Removed")
// is the user-facing half of the issue #909 fix.
var ErrRemovalNotPersistent = errors.New("removal not persistent: row resurrected by concurrent writer")

// rmVerifyAttempts and rmVerifyBackoff control the post-commit verify loop
// inside RemoveSessionAndVerify. The defaults absorb the bounded window in
// which a competing rewriter can resurrect the row (parallel xargs -P N).
// Tests override via the package-private setters so they don't sit through
// the production backoff schedule.
var (
	rmVerifyAttempts = 6
	rmVerifyBackoff  = []time.Duration{
		20 * time.Millisecond,
		40 * time.Millisecond,
		80 * time.Millisecond,
		160 * time.Millisecond,
		320 * time.Millisecond,
	}
)

// RemoveSessionAndVerify performs a durable session removal.
//
// Flow (v1.9.1 issue #909 fix):
//  1. DeleteInstance(id) — targeted DELETE, busy-retry inside statedb.
//  2. SaveGroupsOnly(groupTree) — persist any group structure changes
//     WITHOUT rewriting the instances table. Rewriting (SaveWithGroups)
//     is the load-modify-write pattern that lets a concurrent rm
//     resurrect this row via INSERT OR REPLACE; skipping it eliminates
//     the structural race for our own write.
//  3. Verify InstanceExists(id) is false. If still present (because some
//     other process did a SaveInstances rewrite that included the row),
//     re-issue the targeted DELETE and loop with linear backoff.
//  4. After exhausting attempts, return ErrRemovalNotPersistent so the
//     caller can fail loudly instead of printing "✓ Removed" on a row
//     that's still there.
//
// remainingInstances is the post-removal session list, used only to
// compute group sort_order / membership for SaveGroupsOnly. groupTree may
// be nil if the caller doesn't care to persist groups.
func (s *Storage) RemoveSessionAndVerify(id string, remainingInstances []*Instance, groupTree *GroupTree) error {
	if err := s.DeleteInstance(id); err != nil {
		return err
	}
	if groupTree != nil {
		if err := s.SaveGroupsOnly(groupTree); err != nil {
			return fmt.Errorf("failed to save groups during rm: %w", err)
		}
	}

	for attempt := 0; attempt < rmVerifyAttempts; attempt++ {
		exists, err := s.InstanceExists(id)
		if err != nil {
			return fmt.Errorf("verify rm of %s: %w", id, err)
		}
		if !exists {
			return nil
		}
		if attempt < len(rmVerifyBackoff) {
			time.Sleep(rmVerifyBackoff[attempt])
		}
		// Re-issue the targeted DELETE; this races against the resurrecting
		// writer but eventually wins because every retry shrinks the window.
		if err := s.DeleteInstance(id); err != nil {
			return err
		}
	}

	exists, err := s.InstanceExists(id)
	if err != nil {
		return fmt.Errorf("verify rm of %s: %w", id, err)
	}
	if exists {
		return fmt.Errorf("%w: %s", ErrRemovalNotPersistent, id)
	}
	return nil
}

// ErrInsertNotPersistent reports that a successfully inserted row was removed
// before verification. Do not retry the insertion over a deliberate deletion.
var ErrInsertNotPersistent = errors.New("insert not persistent: row dropped by concurrent writer")

// InsertSessionAndVerify inserts one new snapshot and verifies its presence.
// The insert and optional groups commit together. Missing rows are reported to
// the caller; retrying an UPSERT here would undo another writer's deletion.
func (s *Storage) InsertSessionAndVerify(newInstance *Instance, groupTree *GroupTree) error {
	if newInstance == nil {
		return fmt.Errorf("nil instance")
	}
	rows, err := s.saveWithGroups([]*Instance{newInstance}, groupTree)
	if err != nil {
		return err
	}
	s.refreshCommittedGroupTitles([]*Instance{newInstance}, rows)
	// Issue #2209: the post-start save merges with a concurrent detector's
	// committed liveness observation instead of aborting. The instance the
	// launch goes on to report must describe that merged row.
	adoptCommittedLiveness(newInstance, rows[0])
	exists, err := s.InstanceExists(newInstance.ID)
	if err != nil {
		return fmt.Errorf("verify insert of %s: %w", newInstance.ID, err)
	}
	if !exists {
		return fmt.Errorf("%w: concurrent deletion conflict for instance %s", ErrInsertNotPersistent, newInstance.ID)
	}
	return nil
}

// adoptCommittedLiveness copies the liveness values the snapshot merge may
// have resolved in favour of a concurrent writer (statedb liveness_merge.go)
// back onto the in-memory instance: pane-derived status, activity time, and
// the detection stamps. Everything else was written as submitted.
func adoptCommittedLiveness(inst *Instance, row *statedb.InstanceRow) {
	if inst == nil || row == nil {
		return
	}
	inst.Status = Status(row.Status)
	inst.LastAccessedAt = row.LastAccessed
	var stamps struct {
		Claude   int64 `json:"claude_detected_at"`
		Gemini   int64 `json:"gemini_detected_at"`
		OpenCode int64 `json:"opencode_detected_at"`
		Codex    int64 `json:"codex_detected_at"`
	}
	if len(row.ToolData) == 0 || json.Unmarshal(row.ToolData, &stamps) != nil {
		return
	}
	adopt := func(dst *time.Time, unix int64) {
		if unix > 0 && dst.Unix() != unix {
			*dst = time.Unix(unix, 0)
		}
	}
	adopt(&inst.ClaudeDetectedAt, stamps.Claude)
	adopt(&inst.GeminiDetectedAt, stamps.Gemini)
	adopt(&inst.OpenCodeDetectedAt, stamps.OpenCode)
	adopt(&inst.CodexDetectedAt, stamps.Codex)
}

// SyncInstanceCwd swaps the persisted project_path for id to newCwd, but ONLY
// when newCwd is one of the instance's explicitly declared additional_paths
// (the multi-repo primary swap). Reports whether the instance was found in
// this profile.
//
// Issue #1729: project_path is identity, set at creation. It must never be
// silently rewritten from an observed hook-payload cwd — a legitimate `cd`
// into a subdir would relocate the recorded path away from the Claude project
// slug that holds the transcript, breaking the next resume; and foreign
// headless `claude -p` workers (which inherit AGENTDECK_INSTANCE_ID and fire
// hooks with cwd=$TMPDIR) would flap it to their temp dir and back. Membership
// in additional_paths is user-declared, so swapping among those paths is an
// explicit operation; anything else is refused. The only other sanctioned
// mutation is the documented `agent-deck session set <title> path <p>`.
func (s *Storage) SyncInstanceCwd(id, newCwd string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false, fmt.Errorf("storage database not initialized")
	}
	row, err := s.db.LoadInstanceByID(id)
	if err != nil {
		return false, err
	}
	if row == nil {
		return false, nil
	}
	if row.ProjectPath == newCwd {
		return true, nil
	}
	if !toolDataDeclaresAdditionalPath(row.ToolData, newCwd) {
		storageLog.Debug("cwd_sync_refused_undeclared_path",
			slog.String("instance", id),
			slog.String("project_path", row.ProjectPath),
			slog.String("reported_cwd", newCwd),
			slog.String("reason", "project_path_immutable_outside_declared_paths"),
		)
		return true, nil
	}
	original := statedb.CloneInstanceRow(row)
	newToolData, err := swapAdditionalPath(row.ToolData, row.ProjectPath, newCwd)
	if err != nil {
		return true, err
	}
	row.ToolData = newToolData
	row.ProjectPath = newCwd
	row.LastAccessed = time.Now()
	if _, err := s.db.MergeInstanceSnapshots([]statedb.InstanceSnapshot{{Original: original, Stored: original, Desired: row}}, nil); err != nil {
		return true, fmt.Errorf("failed to persist cwd for %s: %w", id, err)
	}
	_ = s.db.Touch()
	return true, nil
}

// toolDataDeclaresAdditionalPath reports whether cwd is an explicitly declared
// additional_paths entry in the tool_data blob. Only these user-declared paths
// are legal targets for the SyncInstanceCwd primary swap (issue #1729).
func toolDataDeclaresAdditionalPath(toolData json.RawMessage, cwd string) bool {
	if len(toolData) == 0 {
		return false
	}
	var blob struct {
		AdditionalPaths []string `json:"additional_paths"`
	}
	if err := json.Unmarshal(toolData, &blob); err != nil {
		return false
	}
	for _, p := range blob.AdditionalPaths {
		if p == cwd {
			return true
		}
	}
	return false
}

// swapAdditionalPath rewrites the additional_paths list in a tool_data blob so
// that if newCwd is present, its slot is replaced by oldCwd (multi-repo swap).
// All other tool_data keys are preserved verbatim.
func swapAdditionalPath(toolData json.RawMessage, oldCwd, newCwd string) (json.RawMessage, error) {
	if len(toolData) == 0 {
		return toolData, nil
	}
	var blob map[string]json.RawMessage
	if err := json.Unmarshal(toolData, &blob); err != nil {
		return toolData, nil
	}
	raw, ok := blob["additional_paths"]
	if !ok || len(raw) == 0 {
		return toolData, nil
	}
	var paths []string
	if err := json.Unmarshal(raw, &paths); err != nil {
		return toolData, nil
	}
	swapped := false
	for i, p := range paths {
		if p == newCwd {
			paths[i] = oldCwd
			swapped = true
			break
		}
	}
	if !swapped {
		return toolData, nil
	}
	updated, err := json.Marshal(paths)
	if err != nil {
		return toolData, err
	}
	blob["additional_paths"] = updated
	out, err := json.Marshal(blob)
	if err != nil {
		return toolData, err
	}
	return out, nil
}

// PersistRevivedInstances durably persists the status heal from a revive sweep
// WITHOUT the full-table rewrite that SaveWithGroups performs and WITHOUT a
// full-row INSERT OR REPLACE.
//
// Why this exists (two races, two guarantees):
//
//  1. Lost-update vs. concurrent `add`. `session revive` is a read-process-write
//     cycle: it loads the full instances snapshot, classifies/heals each one
//     (flipping StatusError → StatusRunning), then persists. If it persisted via
//     SaveWithGroups → SaveInstances, that path's `DELETE FROM instances WHERE
//     id NOT IN (<snapshot ids>)` sweep would delete any session a concurrent
//     process (TUI/CLI `add`) inserted AFTER revive loaded its snapshot — the
//     row is silently lost because it was never in revive's stale id set. The
//     targeted path below issues NO sweep, so rows revive never saw are never
//     touched.
//
//  2. Clobber vs. concurrent edit of a row being revived. A full-row write
//     (INSERT OR REPLACE) would push EVERY column from
//     revive's stale in-memory snapshot, overwriting any field (title, group,
//     tool_data, last_accessed, claude_session_id, …) a concurrent process
//     edited between revive's load and its save. Revive owns exactly ONE field:
//     Instance.Status (see reviver.go defaultReviveAction — it mutates nothing
//     else). So this method persists ONLY status, via the targeted
//     `UPDATE instances SET status = ? WHERE id = ?` batch
//     (PersistInstanceStatusesTx), inside a single transaction for atomicity.
//
// Callers should pass only the instances they actually revived; rows whose id
// is absent are simply not in the batch and stay untouched.
func (s *Storage) PersistRevivedInstances(instances []*Instance) error {
	updates := make([]statedb.InstanceStatusUpdate, 0, len(instances))
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		updates = append(updates, statedb.InstanceStatusUpdate{
			ID:     inst.ID,
			Status: string(inst.GetStatusThreadSafe()),
		})
	}
	if len(updates) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}
	return s.db.PersistInstanceStatusesTx(updates)
}

// PersistRecoveredInstances saves only the recovered sessions, using their
// loaded snapshots to preserve concurrent edits and reject conflicting changes.
// Failures are per-row and joined so one bad session does not hide the rest.
func (s *Storage) PersistRecoveredInstances(instances []*Instance) error {
	var errs []error
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		if err := s.Save([]*Instance{inst}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// instanceToRow converts a session.Instance into the statedb row shape.
// Shared by SaveWithGroups (bulk path) and InsertSessionAndVerify
// (targeted single-row path) so the marshal/normalize logic stays in
// one place.
func instanceToRow(inst *Instance) (*statedb.InstanceRow, error) {
	// Issue #666: belt-and-braces guard. Empty GroupPath should never
	// reach SQLite — the load-time fallback at convertToInstances already
	// covers legacy rows, but a regression in a write path (fork, move,
	// direct mutation) could still slip through. Normalize here so the
	// next load doesn't need to defend.
	if inst.GroupPath == "" {
		storageLog.Warn(
			"empty_group_path_normalized_on_save",
			slog.String("instance_id", inst.ID),
			slog.String("title", inst.Title),
			slog.String("project_path", inst.ProjectPath),
			slog.String("normalized_to", DefaultGroupPath),
		)
		inst.GroupPath = DefaultGroupPath
	}
	tmuxName := ""
	if inst.tmuxSession != nil {
		tmuxName = inst.tmuxSession.TmuxName()
	}
	var sandboxJSON json.RawMessage
	if inst.Sandbox != nil {
		data, err := json.Marshal(inst.Sandbox)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal sandbox for %s: %w", inst.ID, err)
		}
		sandboxJSON = data
	}

	var mrWorktrees []statedb.MultiRepoWorktreeData
	for _, wt := range inst.MultiRepoWorktrees {
		mrWorktrees = append(mrWorktrees, statedb.MultiRepoWorktreeData{
			OriginalPath: wt.OriginalPath,
			WorktreePath: wt.WorktreePath,
			RepoRoot:     wt.RepoRoot,
			Branch:       wt.Branch,
		})
	}
	openCodeSessionID, openCodeDetectedAt, openCodeSessionDir := inst.openCodeBindingSnapshot()
	toolData := statedb.MarshalToolData(
		inst.ClaudeSessionID, inst.ClaudeDetectedAt,
		inst.GeminiSessionID, inst.GeminiDetectedAt,
		inst.GeminiYoloMode, inst.GeminiModel,
		openCodeSessionID, openCodeDetectedAt,
		inst.CodexSessionID, inst.CodexDetectedAt,
		inst.LatestPrompt, inst.Notes, inst.LoadedMCPNames,
		inst.ToolOptionsJSON,
		sandboxJSON, inst.SandboxContainer,
		inst.SSHHost, inst.SSHRemotePath,
		inst.MultiRepoEnabled, inst.AdditionalPaths,
		inst.MultiRepoTempDir, mrWorktrees,
		inst.Channels,
		inst.ExtraArgs,
		inst.Plugins,                   // RFC docs/rfc/PLUGIN_ATTACH.md
		inst.PluginChannelLinkDisabled, // RFC §4.7
		inst.AutoLinkedChannels,        // RFC §4.7 (G4/C2 fix)
		inst.Color,                     // issue #391
	)
	inst.mu.RLock()
	antigravityID := inst.AntigravitySessionID
	antigravityDetectedAt := inst.AntigravityDetectedAt
	antigravityCleared := inst.antigravitySessionCleared
	antigravityForkParent := inst.antigravityForkParentID
	inst.mu.RUnlock()
	// The tool_data extras zone: every key outside MarshalToolData's
	// positional fields, applied as edits to one decoded blob (decoded and
	// encoded once per row, not once per key).
	toolData = editToolData(toolData, func(m toolDataFields) bool {
		// #1143: idle_timeout_secs lives in the tool_data extras zone — outside
		// the positional MarshalToolData signature so legacy binaries that don't
		// know the key preserve it via MergeToolDataExtras.
		applyIdleTimeoutSecs(m, inst.IdleTimeoutSecs)
		applyFavorite(m, inst.Favorite, inst.favoriteCleared)
		// #1821: subcommand_passthrough lives in the same extras zone — see
		// Instance.SubcommandPassthrough's doc for why losing it on reload must
		// never silently re-enable claude/codex account-routing treatment for a
		// command that was never explicitly validated as one.
		applySubcommandPassthrough(m, inst.SubcommandPassthrough)
		applyTrackCommandExit(m, inst.TrackCommandExit)
		// The launch decision is the launch's to write (pi_socket_persist.go); a
		// save writes it only for a launch that found no row (a session started
		// before its first save). Otherwise it is left out, and the stored one is
		// carried forward.
		if inst.launchUnrecorded.Load() {
			applyLaunchDecision(m, tmuxName, inst.LaunchedTool, inst.PiSocketExported)
		}
		// Identity-injection opt-out lives in the same extras zone so a restart
		// from any process honours `--no-identity`.
		applyIdentityInjectionDisabled(m, inst.IdentityInjectionDisabled)
		// Stable conductor identity (conductor_identity.go). Never cleared, so an
		// empty value leaves the stored key to MergeToolDataExtras.
		applyConductorName(m, inst.storedConductorName())
		// Issue #3165: the launcher this session reports to.
		applyReportsTo(m, inst.ReportsTo, inst.reportsToCleared)
		// #2260: the per-session context-level override lives in the same extras
		// zone so a restart from any process honours `session set ... context-level`.
		applyToolDataString(m, toolDataContextLevelKey, inst.ContextLevel)
		// #3206: per-session instruction files, read at every spawn.
		applyInstructionsFiles(m, inst.InstructionsFiles)
		applyToolDataString(m, toolDataQueuedMessageKey, inst.QueuedMessage)
		applyToolDataString(m, toolDataPromptSuggestionsKey, inst.PromptSuggestions)
		applyToolDataString(m, toolDataWaitTimeoutKey, inst.WaitTimeout)
		applyIntendedSwitch(m, inst.IntendedSwitch)
		applyLimitVerdictReset(m, inst.LimitVerdictResetAt)
		// #1815: the resume-identity taint travels with the id it describes, so a
		// writer that saves a discovered conversation id without ever passing
		// through the resume builder (e.g. `switch-account --no-restart`) cannot
		// leave an unverified id on disk that the next process treats as recorded.
		//
		// Only write the marker when there is a current id to describe it. When
		// inst.ClaudeSessionID is empty, claude_session_id is OMITTED from this
		// blob (MarshalToolData's omitempty) and MergeToolDataExtras carries the
		// prior sticky-preserved id forward unchanged; the taint marker must be
		// omitted too so it rides along with that same carried-forward id instead
		// of being overwritten with an explicit `false`. Writing an explicit
		// false here would erase a persisted taint while the tainted id itself
		// survives via the sticky merge -- reopening #1815 through this exact
		// persistence layer (review finding on #1830).
		if inst.ClaudeSessionID != "" {
			applyClaudeSessionUnverified(m, inst.claudeSessionIDIsUnverified())
		}
		// #1704 blocker fix: same extras-zone treatment for last_started_at, so
		// `status --stale` (and ShouldSkipRestart's freshness guard) see a real
		// value from a fresh CLI process instead of always-zero.
		applyLastStartedAt(m, inst.LastStartedAt)
		applyOpenCodeSessionDir(m, openCodeSessionID, openCodeSessionDir)
		// Custom [tools.*] conversation id — reboot-safe resume when resume_flag set.
		// intentionalClear makes sticky MergeToolDataExtras honor operator clears
		// without breaking stale-empty full-table saves (see generic_session_persist.go).
		// The genericSessionIDCleared flag is consumed by the save caller after a
		// successful DB write, not here: converting
		// without persisting must not drop clear intent.
		applyGenericSessionID(m, inst.GenericSessionID, inst.GenericDetectedAt, inst.genericSessionIDCleared)
		// The scope travels with the id, under the same omission/explicit-empty
		// protocol: a writer that has not observed the binding must not state a
		// scope for it either.
		applyGenericSessionScope(m, inst.GenericSessionTool, inst.GenericSessionCommand, inst.GenericSessionLocation, inst.genericSessionIDCleared)
		// #1846: same treatment for the durable last-activity record, so the
		// timestamp badge and preview survive a TUI restart instead of
		// collapsing back to CreatedAt/LastAccessedAt.
		applyLastActivityAt(m, inst.LastActivityAt())
		// PR #1942 review (P1c): the DeepSeek headless task rides the same extras
		// zone. For a one-shot the task IS the invocation, so a row that forgets it
		// can only ever be "restarted" into dsh's usage error.
		applyDeepSeekTask(m, inst.DeepSeekTask)
		applyHermesSessionID(m, inst.HermesSessionID)
		applyKimiSessionID(m, inst.KimiSessionID)
		applyAntigravitySessionID(m, antigravityID, antigravityDetectedAt, antigravityCleared)
		applyAntigravityForkParent(m, antigravityForkParent)
		applyCrossHarnessLineage(m, inst.SupersededBy, inst.Supersedes)
		return true
	})

	return &statedb.InstanceRow{
		ID:                  inst.ID,
		Title:               inst.Title,
		ProjectPath:         inst.ProjectPath,
		GroupPath:           inst.GroupPath,
		Order:               inst.Order,
		Command:             inst.Command,
		Wrapper:             inst.Wrapper,
		Tool:                inst.Tool,
		Status:              string(inst.Status),
		TmuxSession:         tmuxName,
		TmuxSocketName:      inst.TmuxSocketName,
		CreatedAt:           inst.CreatedAt,
		LastAccessed:        inst.GetLastAccessedAtThreadSafe(),
		ParentSessionID:     inst.ParentSessionID,
		IsConductor:         inst.IsConductor,
		NoTransitionNotify:  inst.NoTransitionNotify,
		TitleLocked:         inst.TitleLocked,
		AutoName:            inst.GetAutoName(),
		AutoNameDescription: inst.GetAutoNameDescription(),
		WorktreePath:        inst.WorktreePath,
		WorktreeRepo:        inst.WorktreeRepoRoot,
		WorktreeBranch:      inst.WorktreeBranch,
		Account:             inst.Account,
		ArchivedAt:          inst.ArchivedAtThreadSafe(),
		Pin:                 string(inst.Pin),
		ToolData:            toolData,
	}, nil
}

// SaveGroupsOnly persists only the groups table to SQLite.
// This is a lightweight save for visual state like group expanded/collapsed.
// It does NOT call Touch() to avoid triggering StorageWatcher reloads on other instances.
func (s *Storage) SaveGroupsOnly(groupTree *GroupTree) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}

	if groupTree == nil {
		return nil
	}

	batch, err := s.prepareGroupSave(groupTree)
	if err != nil {
		return err
	}
	result, err := s.db.MergeRegistrySnapshots(nil, batch.updates)
	if err != nil {
		return fmt.Errorf("failed to save groups: %w", err)
	}
	s.finishGroupSave(batch, result.Groups)

	return nil
}

// Load reads instances from SQLite
func (s *Storage) Load() ([]*Instance, error) {
	instances, _, err := s.LoadWithGroups()
	return instances, err
}

// LoadLite reads session data from SQLite without tmux reconnection.
// This is a fast path for operations that only need to read session metadata
// (e.g., finding current session by tmux name) without initializing full Instance objects.
// Returns raw InstanceData and GroupData without any subprocess calls.
func (s *Storage) LoadLite() ([]*InstanceData, []*GroupData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return []*InstanceData{}, nil, nil
	}

	// Load from SQLite
	queryStarted := time.Now()
	snapshot, err := s.db.LoadRegistrySnapshot()
	health.RecordDBQuery(time.Since(queryStarted))
	if err != nil {
		return nil, nil, err
	}
	dbRows, dbGroups := snapshot.Instances, snapshot.Groups

	// Convert to InstanceData format (for backward compat with CLI commands)
	instances := make([]*InstanceData, len(dbRows))
	for i, r := range dbRows {
		claudeSID, claudeAt,
			geminiSID, geminiAt,
			geminiYolo, geminiModel,
			opencodeSID, opencodeAt,
			codexSID, codexAt,
			latestPrompt, notes, loadedMCPs,
			toolOpts,
			sandboxJSON, sandboxContainer,
			sshHost2, sshRemotePath2,
			mrEnabled2, addPaths2,
			mrTempDir2, mrWorktrees2,
			channels2,
			extraArgs2,
			plugins2,
			pluginChannelLinkDisabled2,
			autoLinkedChannels2,
			color2 := statedb.UnmarshalToolData(r.ToolData)
		sandboxCfg := decodeSandboxConfig(sandboxJSON)

		instances[i] = &InstanceData{
			ID:                        r.ID,
			Title:                     termtext.Clean(r.Title),
			ProjectPath:               r.ProjectPath,
			GroupPath:                 r.GroupPath,
			Order:                     r.Order,
			ParentSessionID:           r.ParentSessionID,
			IsConductor:               r.IsConductor,
			NoTransitionNotify:        r.NoTransitionNotify,
			TitleLocked:               r.TitleLocked,
			AutoName:                  r.AutoName,
			AutoNameDescription:       r.AutoNameDescription,
			Command:                   normalizeLegacyBakedClaudeCommand(r.Tool, r.Command),
			Wrapper:                   r.Wrapper,
			Tool:                      r.Tool,
			Status:                    Status(r.Status),
			CreatedAt:                 r.CreatedAt,
			LastAccessedAt:            r.LastAccessed,
			ArchivedAt:                r.ArchivedAt,
			TmuxSession:               r.TmuxSession,
			TmuxSocketName:            r.TmuxSocketName,
			WorktreePath:              r.WorktreePath,
			WorktreeRepoRoot:          r.WorktreeRepo,
			WorktreeBranch:            r.WorktreeBranch,
			Account:                   r.Account,
			Pin:                       PinMode(r.Pin),
			ClaudeSessionID:           claudeSID,
			ClaudeDetectedAt:          claudeAt,
			GeminiSessionID:           geminiSID,
			GeminiDetectedAt:          geminiAt,
			GeminiYoloMode:            geminiYolo,
			GeminiModel:               geminiModel,
			OpenCodeSessionID:         opencodeSID,
			OpenCodeDetectedAt:        opencodeAt,
			OpenCodeSessionDir:        ReadOpenCodeSessionDirFromToolData(r.ToolData, opencodeSID),
			CodexSessionID:            codexSID,
			CodexDetectedAt:           codexAt,
			LatestPrompt:              latestPrompt,
			Notes:                     notes,
			ToolOptionsJSON:           toolOpts,
			LoadedMCPNames:            loadedMCPs,
			Sandbox:                   sandboxCfg,
			SandboxContainer:          sandboxContainer,
			SSHHost:                   sshHost2,
			SSHRemotePath:             sshRemotePath2,
			MultiRepoEnabled:          mrEnabled2,
			AdditionalPaths:           addPaths2,
			MultiRepoTempDir:          mrTempDir2,
			MultiRepoWorktrees:        mrWorktrees2,
			Channels:                  channels2,
			ExtraArgs:                 extraArgs2,
			Plugins:                   plugins2,
			PluginChannelLinkDisabled: pluginChannelLinkDisabled2,
			AutoLinkedChannels:        autoLinkedChannels2,
			Color:                     color2,
			IdleTimeoutSecs:           ReadIdleTimeoutSecsFromToolData(r.ToolData),
			Favorite:                  ReadFavoriteFromToolData(r.ToolData),
			SubcommandPassthrough:     ReadSubcommandPassthroughFromToolData(r.ToolData),
			TrackCommandExit:          readTrackCommandExitFromToolData(r.ToolData),
			PiSocketExported:          rowPiSocketExported(r),
			LaunchedTool:              rowLaunchedTool(r),
			IdentityInjectionDisabled: ReadIdentityInjectionDisabledFromToolData(r.ToolData),
			ConductorName:             ReadConductorNameFromToolData(r.ToolData),
			ReportsTo:                 ReadReportsToFromToolData(r.ToolData),
			ContextLevel:              ReadContextLevelFromToolData(r.ToolData),
			InstructionsFiles:         ReadInstructionsFilesFromToolData(r.ToolData),
			QueuedMessage:             ReadQueuedMessageFromToolData(r.ToolData),
			PromptSuggestions:         ReadPromptSuggestionsFromToolData(r.ToolData),
			WaitTimeout:               ReadWaitTimeoutFromToolData(r.ToolData),
			IntendedSwitch:            ReadIntendedSwitchFromToolData(r.ToolData),
			LimitVerdictResetAt:       ReadLimitVerdictResetFromToolData(r.ToolData),
			ClaudeSessionIDUnverified: ReadClaudeSessionUnverifiedFromToolData(r.ToolData),
			LastStartedAt:             ReadLastStartedAtFromToolData(r.ToolData),
			GenericSessionID:          ReadGenericSessionIDFromToolData(r.ToolData),
			GenericDetectedAt:         ReadGenericDetectedAtFromToolData(r.ToolData),
			GenericSessionTool:        genericScopeTool(r.ToolData),
			GenericSessionCommand:     genericScopeCommand(r.ToolData),
			GenericSessionLocation:    genericScopeLocation(r.ToolData),
			LastActivityAt:            ReadLastActivityAtFromToolData(r.ToolData),
			HookLag:                   ReadHookLagFromToolData(r.ToolData),
			DeepSeekTask:              ReadDeepSeekTaskFromToolData(r.ToolData),
			HermesSessionID:           ReadHermesSessionIDFromToolData(r.ToolData),
			HermesDetectedAt:          ReadHermesDetectedAtFromToolData(r.ToolData),
			KimiSessionID:             ReadKimiSessionIDFromToolData(r.ToolData),
			KimiDetectedAt:            ReadKimiDetectedAtFromToolData(r.ToolData),
			AntigravitySessionID:      ReadAntigravitySessionIDFromToolData(r.ToolData),
			AntigravityDetectedAt:     ReadAntigravityDetectedAtFromToolData(r.ToolData),
			AntigravityForkParentID:   ReadAntigravityForkParentFromToolData(r.ToolData),
			SupersededBy:              ReadCrossHarnessSupersededByFromToolData(r.ToolData),
			Supersedes:                ReadCrossHarnessSupersedesFromToolData(r.ToolData),
		}
	}

	// Convert groups
	groups := make([]*GroupData, len(dbGroups))
	for i, g := range dbGroups {
		groups[i] = &GroupData{
			Path:          g.Path,
			Name:          g.Name,
			Expanded:      g.Expanded,
			Order:         g.Order,
			DefaultPath:   g.DefaultPath,
			MaxConcurrent: g.MaxConcurrent,
		}
	}

	return instances, groups, nil
}

// LoadWithGroups reads instances and groups from SQLite, reconnects tmux sessions.
func (s *Storage) LoadWithGroups() ([]*Instance, []*GroupData, error) {
	instances, groups, _, err := s.LoadWithGroupsSnapshot()
	return instances, groups, err
}

// LoadWithGroupsSnapshot carries the exact persisted snapshot for reload acknowledgement.
func (s *Storage) LoadWithGroupsSnapshot() ([]*Instance, []*GroupData, *statedb.RegistrySnapshotResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		storageLog.Debug("load_db_not_initialized", slog.String("profile", s.profile))
		return []*Instance{}, nil, nil, nil
	}

	// Load from SQLite
	queryStarted := time.Now()
	// The acknowledged column is read in the same transaction as the rows so a
	// concurrent ack write cannot pair a row with a later seen mark (#3425 N1).
	snapshot, acks, ackErr, err := s.db.LoadRegistrySnapshotWithStatuses()
	health.RecordDBQuery(time.Since(queryStarted))
	if err != nil {
		return nil, nil, nil, err
	}
	dbRows, dbGroups := snapshot.Instances, snapshot.Groups

	// Convert to InstanceData for the existing convertToInstances pipeline
	data := &StorageData{
		Instances: make([]*InstanceData, len(dbRows)),
	}
	for i, r := range dbRows {
		claudeSID, claudeAt,
			geminiSID, geminiAt,
			geminiYolo, geminiModel,
			opencodeSID, opencodeAt,
			codexSID, codexAt,
			latestPrompt, notes, loadedMCPs,
			toolOpts,
			sandboxJSON, sandboxContainer,
			sshHost, sshRemotePath,
			mrEnabled, addPaths,
			mrTempDir, mrWorktrees,
			channels,
			extraArgs,
			plugins,
			pluginChannelLinkDisabled,
			autoLinkedChannels,
			color := statedb.UnmarshalToolData(r.ToolData)
		sandboxCfg := decodeSandboxConfig(sandboxJSON)

		data.Instances[i] = &InstanceData{
			ID:                        r.ID,
			Title:                     termtext.Clean(r.Title),
			ProjectPath:               r.ProjectPath,
			GroupPath:                 r.GroupPath,
			Order:                     r.Order,
			ParentSessionID:           r.ParentSessionID,
			IsConductor:               r.IsConductor,
			NoTransitionNotify:        r.NoTransitionNotify,
			TitleLocked:               r.TitleLocked,
			AutoName:                  r.AutoName,
			AutoNameDescription:       r.AutoNameDescription,
			Command:                   normalizeLegacyBakedClaudeCommand(r.Tool, r.Command),
			Wrapper:                   r.Wrapper,
			Tool:                      r.Tool,
			Status:                    Status(r.Status),
			CreatedAt:                 r.CreatedAt,
			LastAccessedAt:            r.LastAccessed,
			ArchivedAt:                r.ArchivedAt,
			TmuxSession:               r.TmuxSession,
			TmuxSocketName:            r.TmuxSocketName,
			WorktreePath:              r.WorktreePath,
			WorktreeRepoRoot:          r.WorktreeRepo,
			WorktreeBranch:            r.WorktreeBranch,
			Account:                   r.Account,
			Pin:                       PinMode(r.Pin),
			ClaudeSessionID:           claudeSID,
			ClaudeDetectedAt:          claudeAt,
			GeminiSessionID:           geminiSID,
			GeminiDetectedAt:          geminiAt,
			GeminiYoloMode:            geminiYolo,
			GeminiModel:               geminiModel,
			OpenCodeSessionID:         opencodeSID,
			OpenCodeDetectedAt:        opencodeAt,
			OpenCodeSessionDir:        ReadOpenCodeSessionDirFromToolData(r.ToolData, opencodeSID),
			CodexSessionID:            codexSID,
			CodexDetectedAt:           codexAt,
			LatestPrompt:              latestPrompt,
			Notes:                     notes,
			ToolOptionsJSON:           toolOpts,
			LoadedMCPNames:            loadedMCPs,
			Sandbox:                   sandboxCfg,
			SandboxContainer:          sandboxContainer,
			SSHHost:                   sshHost,
			SSHRemotePath:             sshRemotePath,
			MultiRepoEnabled:          mrEnabled,
			AdditionalPaths:           addPaths,
			MultiRepoTempDir:          mrTempDir,
			MultiRepoWorktrees:        mrWorktrees,
			Channels:                  channels,
			ExtraArgs:                 extraArgs,
			Plugins:                   plugins,
			PluginChannelLinkDisabled: pluginChannelLinkDisabled,
			AutoLinkedChannels:        autoLinkedChannels,
			Color:                     color,
			IdleTimeoutSecs:           ReadIdleTimeoutSecsFromToolData(r.ToolData),
			Favorite:                  ReadFavoriteFromToolData(r.ToolData),
			SubcommandPassthrough:     ReadSubcommandPassthroughFromToolData(r.ToolData),
			TrackCommandExit:          readTrackCommandExitFromToolData(r.ToolData),
			PiSocketExported:          rowPiSocketExported(r),
			LaunchedTool:              rowLaunchedTool(r),
			IdentityInjectionDisabled: ReadIdentityInjectionDisabledFromToolData(r.ToolData),
			ConductorName:             ReadConductorNameFromToolData(r.ToolData),
			ReportsTo:                 ReadReportsToFromToolData(r.ToolData),
			ContextLevel:              ReadContextLevelFromToolData(r.ToolData),
			InstructionsFiles:         ReadInstructionsFilesFromToolData(r.ToolData),
			QueuedMessage:             ReadQueuedMessageFromToolData(r.ToolData),
			PromptSuggestions:         ReadPromptSuggestionsFromToolData(r.ToolData),
			WaitTimeout:               ReadWaitTimeoutFromToolData(r.ToolData),
			IntendedSwitch:            ReadIntendedSwitchFromToolData(r.ToolData),
			LimitVerdictResetAt:       ReadLimitVerdictResetFromToolData(r.ToolData),
			ClaudeSessionIDUnverified: ReadClaudeSessionUnverifiedFromToolData(r.ToolData),
			LastStartedAt:             ReadLastStartedAtFromToolData(r.ToolData),
			GenericSessionID:          ReadGenericSessionIDFromToolData(r.ToolData),
			GenericDetectedAt:         ReadGenericDetectedAtFromToolData(r.ToolData),
			GenericSessionTool:        genericScopeTool(r.ToolData),
			GenericSessionCommand:     genericScopeCommand(r.ToolData),
			GenericSessionLocation:    genericScopeLocation(r.ToolData),
			LastActivityAt:            ReadLastActivityAtFromToolData(r.ToolData),
			HookLag:                   ReadHookLagFromToolData(r.ToolData),
			DeepSeekTask:              ReadDeepSeekTaskFromToolData(r.ToolData),
			HermesSessionID:           ReadHermesSessionIDFromToolData(r.ToolData),
			HermesDetectedAt:          ReadHermesDetectedAtFromToolData(r.ToolData),
			KimiSessionID:             ReadKimiSessionIDFromToolData(r.ToolData),
			KimiDetectedAt:            ReadKimiDetectedAtFromToolData(r.ToolData),
			AntigravitySessionID:      ReadAntigravitySessionIDFromToolData(r.ToolData),
			AntigravityDetectedAt:     ReadAntigravityDetectedAtFromToolData(r.ToolData),
			AntigravityForkParentID:   ReadAntigravityForkParentFromToolData(r.ToolData),
			SupersededBy:              ReadCrossHarnessSupersededByFromToolData(r.ToolData),
			Supersedes:                ReadCrossHarnessSupersedesFromToolData(r.ToolData),
		}
	}

	// Convert groups
	data.Groups = make([]*GroupData, len(dbGroups))
	for i, g := range dbGroups {
		data.Groups[i] = &GroupData{
			Path:          g.Path,
			Name:          g.Name,
			Expanded:      g.Expanded,
			Order:         g.Order,
			DefaultPath:   g.DefaultPath,
			MaxConcurrent: g.MaxConcurrent,
		}
	}

	// The "seen" mark lives outside the registry snapshot on purpose: putting it
	// in the snapshot would make every acknowledgment write trigger a reload.
	// It is read with the rows above, in one transaction. Best effort: without
	// it the session is rebuilt from its stored status alone, as before.
	if ackErr == nil {
		for _, d := range data.Instances {
			// Running/starting stays authoritative, as in
			// SetAcknowledgedFromShared: no seen mark and no visit time.
			if d.Status == StatusRunning || d.Status == StatusStarting {
				continue
			}
			if sr, ok := acks[d.ID]; ok && sr.Acknowledged {
				d.Acknowledged, d.AcknowledgedAt = true, sr.AcknowledgedAt
			}
		}
	} else {
		storageLog.Warn("ack_read_failed", slog.String("error", ackErr.Error()))
	}

	instances, groups, err := s.convertToInstances(data)
	if err == nil {
		byID := make(map[string]*statedb.InstanceRow, len(dbRows))
		for _, row := range dbRows {
			byID[row.ID] = row
		}
		for _, inst := range instances {
			original, convertErr := instanceToRow(inst)
			if convertErr != nil {
				return nil, nil, nil, convertErr
			}
			stored := byID[inst.ID]
			if stored != nil && stored.GroupPath == DefaultGroupName {
				// Known legacy normalization is migration intent, not an incidental
				// display difference. Commit membership with the group's path move.
				original.GroupPath = stored.GroupPath
			}
			if stored != nil && stored.Command != inst.Command && normalizeLegacyBakedClaudeCommand(stored.Tool, stored.Command) == inst.Command {
				original.Command = stored.Command
			}
			s.rememberInstanceSnapshot(inst, original, stored)
		}
		groupsByPath := make(map[string]*statedb.GroupRow, len(dbGroups))
		for _, row := range dbGroups {
			groupsByPath[row.Path] = row
		}
		if legacy := groupsByPath[DefaultGroupName]; legacy != nil {
			if groupsByPath[DefaultGroupPath] != nil {
				return nil, nil, nil, fmt.Errorf("legacy default group migration conflicts with existing %q group", DefaultGroupPath)
			}
			groupsByPath[DefaultGroupPath] = legacy
		}
		for _, group := range groups {
			stored := groupsByPath[group.Path]
			original := groupDataToRow(group)
			if stored != nil && stored.Path == DefaultGroupName {
				original.Path = stored.Path
			}
			group.storageSnapshot = &groupStorageSnapshot{dbPath: s.dbPath,
				original: original, stored: statedb.CloneGroupRow(stored)}
		}
	}
	return instances, groups, snapshot, err
}

// SaveRecentSession captures a deleted session's config for quick re-creation.
func (s *Storage) SaveRecentSession(inst *Instance) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return fmt.Errorf("storage database not initialized")
	}

	row := &statedb.RecentSessionRow{
		Title:          inst.Title,
		ProjectPath:    inst.ProjectPath,
		GroupPath:      inst.GroupPath,
		Command:        inst.Command,
		Wrapper:        inst.Wrapper,
		Tool:           inst.Tool,
		ToolOptions:    inst.ToolOptionsJSON,
		SandboxEnabled: inst.Sandbox != nil,
		GeminiYoloMode: inst.GeminiYoloMode,
	}

	return s.db.SaveRecentSession(row)
}

// LoadRecentSessions returns recently deleted session configs for the picker.
func (s *Storage) LoadRecentSessions() ([]*statedb.RecentSessionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil, fmt.Errorf("storage database not initialized")
	}

	rows, err := s.db.LoadRecentSessions()
	for _, r := range rows {
		r.Title = termtext.Clean(r.Title) // rendered in the TUI's recent list
	}
	return rows, err
}

// GetDBPathForProfile returns the path to the state.db file for a specific profile.
func GetDBPathForProfile(profile string) (string, error) {
	if profile == "" {
		profile = DefaultProfile
	}

	profileDir, err := GetProfileDir(profile)
	if err != nil {
		return "", err
	}

	return filepath.Join(profileDir, "state.db"), nil
}

// GetUpdatedAt returns the last modification timestamp from SQLite metadata.
func (s *Storage) GetUpdatedAt() (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return time.Time{}, fmt.Errorf("database not initialized")
	}

	ts, err := s.db.LastModified()
	if err != nil {
		return time.Time{}, err
	}
	if ts == 0 {
		return time.Time{}, nil
	}
	return time.Unix(0, ts), nil
}

// GetFileMtime returns the database's last-write timestamp, for detecting that
// another process changed the profile DB.
//
// It deliberately does NOT os.Stat(state.db). SQLite runs in WAL mode here, so a
// committed write lands in state.db-wal and leaves state.db's mtime unchanged
// until a checkpoint — statting the main file reports "no change" for every
// out-of-process write, so the TUI's external-change guard never fired and its
// next full-table save clobbered CLI writes. metadata.last_modified is the
// authoritative signal, and the one StorageWatcher already polls.
func (s *Storage) GetFileMtime() (time.Time, error) {
	return s.GetUpdatedAt()
}

// convertToInstances converts StorageData to Instance slice
func (s *Storage) convertToInstances(data *StorageData) ([]*Instance, []*GroupData, error) {
	// Every session below reads config.toml through several helpers; check
	// the file once for the whole conversion.
	defer HoldUserConfig()()

	// ═══════════════════════════════════════════════════════════════════
	// MIGRATION: Convert old "My Sessions" paths to normalized "my-sessions"
	// Old versions used DefaultGroupName ("My Sessions") as both name AND path.
	// This caused the group to be undeletable since path matched the protection check.
	// Now we use DefaultGroupPath ("my-sessions") for paths, keeping name as display.
	// ═══════════════════════════════════════════════════════════════════
	migratedGroups := false
	for i, g := range data.Groups {
		if g.Path == DefaultGroupName {
			data.Groups[i].Path = DefaultGroupPath
			migratedGroups = true
			storageLog.Info("group_path_migrated", slog.String("old_path", DefaultGroupName), slog.String("new_path", DefaultGroupPath))
		}
	}
	for i, inst := range data.Instances {
		if inst.GroupPath == DefaultGroupName {
			data.Instances[i].GroupPath = DefaultGroupPath
			migratedGroups = true
		}
	}
	if migratedGroups {
		storageLog.Info("default_group_paths_migrated", slog.String("old_name", DefaultGroupName), slog.String("new_path", DefaultGroupPath))
	}

	// Convert to instances
	instances := make([]*Instance, len(data.Instances))
	for i, instData := range data.Instances {
		// PERFORMANCE: Use lazy reconnect to defer tmux configuration until first attach
		// This reduces TUI startup from ~6s to ~2s by avoiding subprocess overhead.
		// Configuration (EnableMouseMode, ConfigureStatusBar) runs
		// on-demand via EnsureConfigured() when user interacts with the session.
		command := normalizeLegacyBakedClaudeCommand(instData.Tool, instData.Command)
		var tmuxSess *tmux.Session
		if instData.TmuxSession != "" {
			// Convert Status enum to string for tmux package
			// This restores the exact status across app restarts
			previousStatus := statusToString(instData.Status)
			tmuxSess = tmux.ReconnectSessionLazy(
				instData.TmuxSession,
				instData.Title,
				instData.ProjectPath,
				command,
				previousStatus,
			)
			// Seed the stored socket so every method call on this Session
			// (Exists, SendKeys, Kill, CapturePane, ConfigureStatusBar, etc.)
			// targets the same tmux server the session was originally created
			// on. Without this the reviver / TUI would probe the default
			// server for a session that lives on an isolated socket and
			// report it as dead (issue #687, v1.7.50).
			tmuxSess.SocketName = instData.TmuxSocketName
			// A stored "waiting" rebuilds as unseen; the user's saved visit
			// overrides that so a reload does not turn the dot back to waiting.
			if instData.Acknowledged {
				tmuxSess.ApplySharedAcknowledged(true)
			}
			// Issue #663: for multi-repo sessions ProjectPath is a symlink
			// inside MultiRepoTempDir (see home.go:7255-7364), so the
			// restart pane must cwd into the parent dir — not the symlink
			// target (an individual source repo). Matches the creation-
			// time assignment at home.go:7364. Without this, Claude's
			// JSONL is written under a different encoded-path key and the
			// next Start() silently mints a fresh session instead of
			// resuming the prior conversation.
			if instData.MultiRepoEnabled && instData.MultiRepoTempDir != "" {
				tmuxSess.WorkDir = instData.MultiRepoTempDir
			}
			// Pass instance ID for activity hooks (enables real-time status updates)
			tmuxSess.InstanceID = instData.ID
			tmuxSess.SetInjectStatusLine(GetTmuxSettings().GetInjectStatusLine())
			tmuxSess.SetMouse(GetTmuxSettings().GetMouse())
			tmuxSess.SetIndicZeroWidthMarks(GetTmuxSettings().IndicZeroWidthMarks)
			tmuxSess.SetClearOnRestart(GetTmuxSettings().ClearOnRestart)
			tmuxSess.SetTerminalChromeEnabled(GetTerminalSettings().GetITermBadge())
			// Note: EnableMouseMode and ConfigureStatusBar are deferred to EnsureConfigured()
			// Called automatically when user attaches to session
		}

		// Issue #666: a row with an empty group_path is the symptom of either
		// (a) a legacy row from pre-GroupPath code or (b) a future regression
		// in a write path. The old behavior re-derived via
		// extractGroupPath(ProjectPath), which silently re-parented sessions
		// to path-derived groups like "tmp" or "home" — the exact user-visible
		// symptom of #666 ("session disappeared from its assigned group").
		// The safe contract: route survivors to DefaultGroupPath and log, so
		// the user sees the group in a known, recoverable place.
		groupPath := instData.GroupPath
		if groupPath == "" {
			storageLog.Warn(
				"empty_group_path_fallback",
				slog.String("instance_id", instData.ID),
				slog.String("title", instData.Title),
				slog.String("project_path", instData.ProjectPath),
				slog.String("fallback_group", DefaultGroupPath),
			)
			groupPath = DefaultGroupPath
		}
		if tmuxSess != nil {
			tmuxSess.GroupPath = groupPath
		}

		// Expand tilde in project path (handles paths like ~/project saved from UI)
		// fixMalformedTildePath handles the case where the textinput suggestion
		// appended instead of replacing, producing "/some/path~/actual/path".
		projectPath := ExpandPath(fixMalformedTildePath(instData.ProjectPath))

		inst := &Instance{
			storageProfile:               s.profile,
			ID:                           instData.ID,
			Title:                        termtext.Clean(instData.Title),
			ProjectPath:                  projectPath,
			GroupPath:                    groupPath,
			Order:                        instData.Order,
			ParentSessionID:              instData.ParentSessionID,
			IsConductor:                  instData.IsConductor,
			NoTransitionNotify:           instData.NoTransitionNotify,
			TitleLocked:                  instData.TitleLocked,
			AutoName:                     instData.AutoName,
			autoNameDescription:          instData.AutoNameDescription,
			Command:                      command,
			Wrapper:                      instData.Wrapper,
			Tool:                         instData.Tool,
			Status:                       instData.Status,
			CreatedAt:                    instData.CreatedAt,
			LastAccessedAt:               instData.LastAccessedAt,
			ArchivedAt:                   instData.ArchivedAt,
			SupersededBy:                 instData.SupersededBy,
			Supersedes:                   instData.Supersedes,
			WorktreePath:                 instData.WorktreePath,
			WorktreeRepoRoot:             instData.WorktreeRepoRoot,
			WorktreeBranch:               instData.WorktreeBranch,
			Account:                      instData.Account,
			Pin:                          instData.Pin,
			TmuxSocketName:               instData.TmuxSocketName,
			ClaudeSessionID:              instData.ClaudeSessionID,
			ClaudeDetectedAt:             instData.ClaudeDetectedAt,
			claudeSessionIDsFromDiskScan: restoreClaudeSessionVerification(instData.ClaudeSessionID, instData.ClaudeSessionIDUnverified),
			GeminiSessionID:              instData.GeminiSessionID,
			GeminiDetectedAt:             instData.GeminiDetectedAt,
			GeminiYoloMode:               instData.GeminiYoloMode,
			GeminiModel:                  instData.GeminiModel,
			AntigravitySessionID:         instData.AntigravitySessionID,
			AntigravityDetectedAt:        instData.AntigravityDetectedAt,
			antigravityForkParentID:      antigravityForkParentForLoad(instData.AntigravitySessionID, instData.AntigravityForkParentID),
			OpenCodeSessionID:            instData.OpenCodeSessionID,
			OpenCodeDetectedAt:           instData.OpenCodeDetectedAt,
			OpenCodeSessionDir:           instData.OpenCodeSessionDir,
			openCodeSessionDirID:         instData.OpenCodeSessionID,
			CodexSessionID:               instData.CodexSessionID,
			CodexDetectedAt:              instData.CodexDetectedAt,
			ToolOptionsJSON:              instData.ToolOptionsJSON,
			LatestPrompt:                 instData.LatestPrompt,
			Notes:                        instData.Notes,
			LoadedMCPNames:               instData.LoadedMCPNames,
			Channels:                     instData.Channels,
			ExtraArgs:                    instData.ExtraArgs,
			Plugins:                      instData.Plugins,
			PluginChannelLinkDisabled:    instData.PluginChannelLinkDisabled,
			AutoLinkedChannels:           instData.AutoLinkedChannels,
			Color:                        instData.Color,
			IdleTimeoutSecs:              instData.IdleTimeoutSecs,
			Favorite:                     instData.Favorite,
			DeepSeekTask:                 instData.DeepSeekTask,
			HermesSessionID:              instData.HermesSessionID,
			hermesBoundAt:                instData.HermesDetectedAt,
			KimiSessionID:                instData.KimiSessionID,
			kimiBoundAt:                  instData.KimiDetectedAt,
			SubcommandPassthrough:        instData.SubcommandPassthrough,
			TrackCommandExit:             instData.TrackCommandExit,
			PiSocketExported:             instData.PiSocketExported,
			LaunchedTool:                 instData.LaunchedTool,
			IdentityInjectionDisabled:    instData.IdentityInjectionDisabled,
			ConductorName:                instData.ConductorName,
			ReportsTo:                    instData.ReportsTo,
			ContextLevel:                 instData.ContextLevel,
			InstructionsFiles:            instData.InstructionsFiles,
			QueuedMessage:                instData.QueuedMessage,
			PromptSuggestions:            instData.PromptSuggestions,
			WaitTimeout:                  instData.WaitTimeout,
			IntendedSwitch:               instData.IntendedSwitch,
			LimitVerdictResetAt:          instData.LimitVerdictResetAt,
			LastStartedAt:                instData.LastStartedAt,
			GenericSessionID:             instData.GenericSessionID,
			GenericDetectedAt:            instData.GenericDetectedAt,
			GenericSessionTool:           instData.GenericSessionTool,
			GenericSessionCommand:        instData.GenericSessionCommand,
			GenericSessionLocation:       instData.GenericSessionLocation,
			// #1846: the loaded value came from the DB, so it is by
			// definition already persisted — seed both fields so the write
			// throttle has an accurate baseline.
			lastActivityAt:        instData.LastActivityAt,
			lastActivityPersisted: instData.LastActivityAt,
			hookLag:               instData.HookLag,
			hookLagPersisted:      instData.HookLag,
			hookLagDB:             s.db,
			Sandbox:               instData.Sandbox,
			SandboxContainer:      instData.SandboxContainer,
			SSHHost:               instData.SSHHost,
			SSHRemotePath:         instData.SSHRemotePath,
			MultiRepoEnabled:      instData.MultiRepoEnabled,
			AdditionalPaths:       instData.AdditionalPaths,
			MultiRepoTempDir:      instData.MultiRepoTempDir,
			tmuxSession:           tmuxSess,
		}
		// Restore configured detection without restarting the running harness.
		inst.loadCustomPatternsFromConfig()

		// Convert multi-repo worktree data
		for _, wt := range instData.MultiRepoWorktrees {
			inst.MultiRepoWorktrees = append(inst.MultiRepoWorktrees, MultiRepoWorktree{
				OriginalPath: wt.OriginalPath,
				WorktreePath: wt.WorktreePath,
				RepoRoot:     wt.RepoRoot,
				Branch:       wt.Branch,
			})
		}

		// Set tmux option overrides so EnsureConfigured/ConfigureStatusBar
		// respects user-defined keys (e.g. status = "2" for multi-line bar).
		if tmuxSess != nil {
			tmuxSess.OptionOverrides = inst.buildTmuxOptionOverrides()
		}

		// PERFORMANCE: Skip UpdateStatus at load time - use cached status from SQLite
		// The background worker will update status on first tick.
		// This saves one subprocess call per session at startup.

		// PERFORMANCE: Skip session ID sync at load time
		// Session ID syncing (SetEnvironment calls) will happen on EnsureConfigured()
		// or when the session is restarted. This saves 0-4 subprocess calls per session.

		inst.acknowledgedAt = instData.AcknowledgedAt
		// A stale fork pair persisted by an older build (a session
		// that already has its own conversation id) is removed on load.
		inst.healStaleClaudeSelectorExtraArgs("load")
		instances[i] = inst
	}

	return instances, data.Groups, nil
}

// statusToString converts a Status enum to the string expected by tmux.ReconnectSessionWithStatus
func statusToString(s Status) string {
	switch s {
	case StatusRunning:
		return "active"
	case StatusWaiting:
		return "waiting"
	case StatusIdle:
		return "idle"
	case StatusError:
		return "waiting" // Treat errors as needing attention
	case StatusStopped:
		return "inactive" // Stopped sessions are intentionally inactive
	default:
		return "waiting"
	}
}

func decodeSandboxConfig(data json.RawMessage) *SandboxConfig {
	if len(data) == 0 {
		return nil
	}

	var cfg SandboxConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil
	}
	return &cfg
}

// rowPiSocketExported is the row's launch decision about the pi socket, trusted
// only while the row names the tmux session it was made for.
func rowPiSocketExported(r *statedb.InstanceRow) bool {
	exported, _ := ReadLaunchDecisionFromToolData(r.ToolData, r.TmuxSession)
	return exported
}

// rowLaunchedTool is the tool the row's last recorded launch ran, under the same
// binding as rowPiSocketExported; "" falls back to the stored tool.
func rowLaunchedTool(r *statedb.InstanceRow) string {
	_, tool := ReadLaunchDecisionFromToolData(r.ToolData, r.TmuxSession)
	return tool
}
