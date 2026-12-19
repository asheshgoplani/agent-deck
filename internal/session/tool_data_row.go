package session

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// rowToolData is one row's tool_data decoded once for the load paths, which
// used to call statedb.UnmarshalToolData and then some thirty
// Read*FromToolData helpers, each decoding the same blob again.
//
// The embedded statedb.ToolDataBlob holds the typed schema. Every other
// field mirrors exactly the struct field (json name and Go type) one of those
// helpers decodes into, so a blob that decodes here without error gives every
// field the value the helper's own decode gives it. A field declared here
// shadows the schema's field of the same json name (the shallower field wins
// in encoding/json); the schema's copy is not read. A blob that fails to
// decode here takes the helpers instead (applyRowToolDataSlow), so a
// malformed blob reads exactly as before.
//
// The helpers that look a key up in a decoded map, not a struct, match the key
// exactly where encoding/json matches a struct field case-insensitively. Their
// keys are held raw here only to see whether the blob may carry them: when it
// may, the helper reads the blob itself. Those keys are rare (other tools'
// session ids, cross-harness lineage), and when this decode leaves one nil the
// blob holds no exact key for the helper to find either.
type rowToolData struct {
	statedb.ToolDataBlob

	AntigravityBindingRevision string `json:"antigravity_binding_revision"`

	OpenCodeSessionLocation   openCodeSessionLocation `json:"opencode_session_location"`
	IdleTimeoutSecs           int64                   `json:"idle_timeout_secs"`
	Favorite                  bool                    `json:"favorite"`
	SubcommandPassthrough     bool                    `json:"subcommand_passthrough"`
	TrackCommandExit          bool                    `json:"track_command_exit"`
	PiSocketExported          bool                    `json:"pi_socket_exported"`
	LaunchedTool              string                  `json:"launched_tool"`
	LaunchTmuxSession         string                  `json:"launch_tmux_session"`
	IdentityInjectionDisabled bool                    `json:"identity_injection_disabled"`
	ConductorName             string                  `json:"conductor_name"`
	ReportsTo                 string                  `json:"reports_to"`
	ForkedFrom                string                  `json:"forked_from"`
	ContextLevel              string                  `json:"context_level"`
	InstructionsFiles         []string                `json:"instructions_files"`
	QueuedMessage             string                  `json:"queued_message"`
	PromptSuggestions         string                  `json:"prompt_suggestions"`
	WaitTimeout               string                  `json:"wait_timeout"`
	IntendedSwitch            *IntendedSwitch         `json:"intended_switch"`
	LimitVerdictResetAt       *time.Time              `json:"limit_verdict_reset_at"`
	ClaudeSessionIDUnverified bool                    `json:"claude_session_id_unverified"`
	LastStartedAt             int64                   `json:"last_started_at"`
	GenericSessionID          string                  `json:"generic_session_id"`
	GenericDetectedAt         int64                   `json:"generic_detected_at"`
	GenericSessionTool        string                  `json:"generic_session_tool"`
	GenericSessionCommand     string                  `json:"generic_session_command"`
	GenericSessionLocation    string                  `json:"generic_session_location"`
	LastActivityAt            int64                   `json:"last_activity_at"`
	HookLag                   hookLagRecord           `json:"hook_lag"`
	HermesDetectedAt          int64                   `json:"hermes_detected_at"`
	KimiDetectedAt            int64                   `json:"kimi_detected_at"`
	AntigravityAccount        bool                    `json:"antigravity_account"`
	AntigravityDetectedAt     int64                   `json:"antigravity_detected_at"`
	DevinDetectedAt           int64                   `json:"devin_detected_at"`

	// Keys the helpers look up in a map; see the type comment.
	DeepSeekTask            json.RawMessage `json:"deepseek_task"`
	HermesSessionID         json.RawMessage `json:"hermes_session_id"`
	KimiSessionID           json.RawMessage `json:"kimi_session_id"`
	AntigravitySessionID    json.RawMessage `json:"antigravity_session_id"`
	AntigravityForkParentID json.RawMessage `json:"antigravity_fork_parent_id"`
	AntigravitySpawnKnown   json.RawMessage `json:"antigravity_spawn_known_ids"`
	DevinSessionID          json.RawMessage `json:"devin_session_id"`
	SupersededBy            json.RawMessage `json:"cross_harness_superseded_by"`
	Supersedes              json.RawMessage `json:"cross_harness_supersedes"`
}

// rowToolDataDecodes counts the decodes applyRowToolData makes and
// rowToolDataFallbacks the rows it handed to the per-key helpers. Tests read
// them to prove a load decodes each row's tool_data once.
var rowToolDataDecodes, rowToolDataFallbacks atomic.Int64

// instanceDataFromRow converts a stored row to InstanceData for the load
// paths (LoadLite and LoadWithGroupsSnapshot).
func instanceDataFromRow(r *statedb.InstanceRow) *InstanceData {
	d := &InstanceData{
		ID:                  r.ID,
		Title:               termtext.Clean(r.Title),
		ProjectPath:         r.ProjectPath,
		GroupPath:           r.GroupPath,
		Order:               r.Order,
		ParentSessionID:     r.ParentSessionID,
		IsConductor:         r.IsConductor,
		NoTransitionNotify:  r.NoTransitionNotify,
		TitleLocked:         r.TitleLocked,
		AutoName:            r.AutoName,
		AutoNameDescription: r.AutoNameDescription,
		Command:             r.Command,
		Wrapper:             r.Wrapper,
		Tool:                r.Tool,
		Status:              Status(r.Status),
		CreatedAt:           r.CreatedAt,
		LastAccessedAt:      r.LastAccessed,
		ArchivedAt:          r.ArchivedAt,
		TmuxSession:         r.TmuxSession,
		TmuxSocketName:      r.TmuxSocketName,
		WorktreePath:        r.WorktreePath,
		WorktreeRepoRoot:    r.WorktreeRepo,
		WorktreeBranch:      r.WorktreeBranch,
		Account:             r.Account,
		Pin:                 PinMode(r.Pin),
	}
	applyRowToolData(d, r)
	d.Command = normalizeLegacyBakedClaudeCommand(d.Tool, d.Command, d.ClaudeSessionID)
	return d
}

// applyRowToolData sets d's tool_data fields from r, decoding the blob once.
func applyRowToolData(d *InstanceData, r *statedb.InstanceRow) {
	td := r.ToolData
	var v rowToolData
	if len(td) > 0 {
		rowToolDataDecodes.Add(1)
		if json.Unmarshal(td, &v) != nil {
			rowToolDataFallbacks.Add(1)
			applyRowToolDataSlow(d, r)
			return
		}
	}

	// A zero blob (empty tool_data) yields the zero values, as
	// statedb.UnmarshalToolData returns for it.
	var sandboxJSON json.RawMessage
	d.ClaudeSessionID, d.ClaudeDetectedAt,
		d.GeminiSessionID, d.GeminiDetectedAt,
		d.GeminiYoloMode, d.GeminiModel,
		d.OpenCodeSessionID, d.OpenCodeDetectedAt,
		d.CodexSessionID, d.CodexDetectedAt,
		d.LatestPrompt, d.Notes, d.LoadedMCPNames,
		d.ToolOptionsJSON,
		sandboxJSON, d.SandboxContainer,
		d.SSHHost, d.SSHRemotePath,
		d.MultiRepoEnabled, d.AdditionalPaths,
		d.MultiRepoTempDir, d.MultiRepoWorktrees,
		d.Channels,
		d.ExtraArgs,
		d.Plugins,
		d.PluginChannelLinkDisabled,
		d.AutoLinkedChannels,
		d.Color = v.Fields()
	d.Sandbox = decodeSandboxConfig(sandboxJSON)

	// ReadOpenCodeSessionDirFromToolData
	if d.OpenCodeSessionID != "" && v.OpenCodeSessionLocation.SessionID == d.OpenCodeSessionID {
		d.OpenCodeSessionDir = v.OpenCodeSessionLocation.Directory
	}
	d.IdleTimeoutSecs = v.IdleTimeoutSecs
	d.Favorite = v.Favorite
	d.SubcommandPassthrough = v.SubcommandPassthrough
	d.TrackCommandExit = v.TrackCommandExit
	// ReadLaunchDecisionFromToolData
	if r.TmuxSession != "" && v.LaunchTmuxSession == r.TmuxSession {
		d.PiSocketExported, d.LaunchedTool = v.PiSocketExported, v.LaunchedTool
	}
	d.IdentityInjectionDisabled = v.IdentityInjectionDisabled
	d.ConductorName = v.ConductorName
	d.ReportsTo = strings.TrimSpace(v.ReportsTo)
	d.ForkedFrom = v.ForkedFrom // exact: the origin lookup keys on it
	d.ContextLevel = v.ContextLevel
	if len(v.InstructionsFiles) > 0 {
		d.InstructionsFiles = v.InstructionsFiles
	}
	d.QueuedMessage = v.QueuedMessage
	d.PromptSuggestions = v.PromptSuggestions
	d.WaitTimeout = v.WaitTimeout
	d.IntendedSwitch = v.IntendedSwitch
	if v.LimitVerdictResetAt != nil {
		d.LimitVerdictResetAt = *v.LimitVerdictResetAt
	}
	d.ClaudeSessionIDUnverified = v.ClaudeSessionIDUnverified
	d.LastStartedAt = unixSecondsUTC(v.LastStartedAt)
	d.GenericSessionID = v.GenericSessionID
	d.GenericDetectedAt = unixSecondsUTC(v.GenericDetectedAt)
	d.GenericSessionTool = v.GenericSessionTool
	d.GenericSessionCommand = v.GenericSessionCommand
	d.GenericSessionLocation = v.GenericSessionLocation
	d.LastActivityAt = unixSecondsUTC(v.LastActivityAt)
	d.HookLag = v.HookLag
	d.HermesDetectedAt = unixSecondsUTC(v.HermesDetectedAt)
	d.KimiDetectedAt = unixSecondsUTC(v.KimiDetectedAt)
	// Legacy rows predate Antigravity account selection. A parent slot
	// persisted by those builds need not belong to Antigravity.
	if d.Tool == "antigravity" && !v.AntigravityAccount {
		d.Account = inheritedAntigravityAccount(d.Account)
	}
	d.AntigravityDetectedAt = unixSecondsUTC(v.AntigravityDetectedAt)
	d.AntigravityBindingRevision = v.AntigravityBindingRevision
	d.DevinDetectedAt = unixSecondsUTC(v.DevinDetectedAt)

	if v.DeepSeekTask != nil {
		d.DeepSeekTask = ReadDeepSeekTaskFromToolData(td)
	}
	if v.HermesSessionID != nil {
		d.HermesSessionID = ReadHermesSessionIDFromToolData(td)
	}
	if v.KimiSessionID != nil {
		d.KimiSessionID = ReadKimiSessionIDFromToolData(td)
	}
	if v.AntigravitySessionID != nil {
		d.AntigravitySessionID = ReadAntigravitySessionIDFromToolData(td)
	}
	if v.AntigravityForkParentID != nil {
		d.AntigravityForkParentID = ReadAntigravityForkParentFromToolData(td)
	}
	if v.AntigravitySpawnKnown != nil {
		d.AntigravitySpawnKnownIDs = ReadAntigravitySpawnKnownFromToolData(td)
	}
	if v.DevinSessionID != nil {
		d.DevinSessionID = ReadDevinSessionIDFromToolData(td)
	}
	if v.SupersededBy != nil {
		d.SupersededBy = ReadCrossHarnessSupersededByFromToolData(td)
	}
	if v.Supersedes != nil {
		d.Supersedes = ReadCrossHarnessSupersedesFromToolData(td)
	}
}

// unixSecondsUTC reads a stored Unix-seconds stamp the way the
// Read*AtFromToolData helpers do: zero is unset, anything else is UTC.
func unixSecondsUTC(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// applyRowToolDataSlow sets d's tool_data fields through the per-key helpers,
// each decoding the blob itself. applyRowToolData uses it for a blob it could
// not decode in one go, where only the helpers' own error handling gives the
// values the load paths have always read.
func applyRowToolDataSlow(d *InstanceData, r *statedb.InstanceRow) {
	var sandboxJSON json.RawMessage
	d.ClaudeSessionID, d.ClaudeDetectedAt,
		d.GeminiSessionID, d.GeminiDetectedAt,
		d.GeminiYoloMode, d.GeminiModel,
		d.OpenCodeSessionID, d.OpenCodeDetectedAt,
		d.CodexSessionID, d.CodexDetectedAt,
		d.LatestPrompt, d.Notes, d.LoadedMCPNames,
		d.ToolOptionsJSON,
		sandboxJSON, d.SandboxContainer,
		d.SSHHost, d.SSHRemotePath,
		d.MultiRepoEnabled, d.AdditionalPaths,
		d.MultiRepoTempDir, d.MultiRepoWorktrees,
		d.Channels,
		d.ExtraArgs,
		d.Plugins,
		d.PluginChannelLinkDisabled,
		d.AutoLinkedChannels,
		d.Color = statedb.UnmarshalToolData(r.ToolData)
	d.Sandbox = decodeSandboxConfig(sandboxJSON)

	d.OpenCodeSessionDir = ReadOpenCodeSessionDirFromToolData(r.ToolData, d.OpenCodeSessionID)
	d.IdleTimeoutSecs = ReadIdleTimeoutSecsFromToolData(r.ToolData)
	d.Favorite = ReadFavoriteFromToolData(r.ToolData)
	d.SubcommandPassthrough = ReadSubcommandPassthroughFromToolData(r.ToolData)
	d.TrackCommandExit = readTrackCommandExitFromToolData(r.ToolData)
	d.PiSocketExported = rowPiSocketExported(r)
	d.LaunchedTool = rowLaunchedTool(r)
	d.IdentityInjectionDisabled = ReadIdentityInjectionDisabledFromToolData(r.ToolData)
	d.ConductorName = ReadConductorNameFromToolData(r.ToolData)
	d.ReportsTo = ReadReportsToFromToolData(r.ToolData)
	d.ForkedFrom = ReadForkedFromFromToolData(r.ToolData)
	d.ContextLevel = ReadContextLevelFromToolData(r.ToolData)
	d.InstructionsFiles = ReadInstructionsFilesFromToolData(r.ToolData)
	d.QueuedMessage = ReadQueuedMessageFromToolData(r.ToolData)
	d.PromptSuggestions = ReadPromptSuggestionsFromToolData(r.ToolData)
	d.WaitTimeout = ReadWaitTimeoutFromToolData(r.ToolData)
	d.IntendedSwitch = ReadIntendedSwitchFromToolData(r.ToolData)
	d.LimitVerdictResetAt = ReadLimitVerdictResetFromToolData(r.ToolData)
	d.ClaudeSessionIDUnverified = ReadClaudeSessionUnverifiedFromToolData(r.ToolData)
	d.LastStartedAt = ReadLastStartedAtFromToolData(r.ToolData)
	d.GenericSessionID = ReadGenericSessionIDFromToolData(r.ToolData)
	d.GenericDetectedAt = ReadGenericDetectedAtFromToolData(r.ToolData)
	d.GenericSessionTool = genericScopeTool(r.ToolData)
	d.GenericSessionCommand = genericScopeCommand(r.ToolData)
	d.GenericSessionLocation = genericScopeLocation(r.ToolData)
	d.LastActivityAt = ReadLastActivityAtFromToolData(r.ToolData)
	d.HookLag = ReadHookLagFromToolData(r.ToolData)
	d.DeepSeekTask = ReadDeepSeekTaskFromToolData(r.ToolData)
	d.HermesSessionID = ReadHermesSessionIDFromToolData(r.ToolData)
	d.HermesDetectedAt = ReadHermesDetectedAtFromToolData(r.ToolData)
	d.KimiSessionID = ReadKimiSessionIDFromToolData(r.ToolData)
	d.KimiDetectedAt = ReadKimiDetectedAtFromToolData(r.ToolData)
	d.AntigravitySessionID = ReadAntigravitySessionIDFromToolData(r.ToolData)
	d.AntigravityDetectedAt = ReadAntigravityDetectedAtFromToolData(r.ToolData)
	d.AntigravityForkParentID = ReadAntigravityForkParentFromToolData(r.ToolData)
	d.AntigravitySpawnKnownIDs = ReadAntigravitySpawnKnownFromToolData(r.ToolData)
	d.AntigravityBindingRevision = readAntigravityBindingRevision(r.ToolData)
	d.DevinSessionID = ReadDevinSessionIDFromToolData(r.ToolData)
	d.DevinDetectedAt = ReadDevinDetectedAtFromToolData(r.ToolData)
	d.SupersededBy = ReadCrossHarnessSupersededByFromToolData(r.ToolData)
	d.Supersedes = ReadCrossHarnessSupersedesFromToolData(r.ToolData)
}
