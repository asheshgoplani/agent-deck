package menudata

import (
	"encoding/json"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

const (
	MenuItemTypeGroup   = "group"
	MenuItemTypeSession = "session"
)

// MenuSnapshot is a flattened, ordered representation of session navigation data.
type MenuSnapshot struct {
	Profile       string     `json:"profile"`
	GeneratedAt   time.Time  `json:"generatedAt"`
	TotalGroups   int        `json:"totalGroups"`
	TotalSessions int        `json:"totalSessions"`
	Items         []MenuItem `json:"items"`
}

// MenuItem represents one row in the flattened navigation list.
type MenuItem struct {
	Index               int          `json:"index"`
	Type                string       `json:"type"`
	Level               int          `json:"level"`
	Path                string       `json:"path,omitempty"`
	Group               *MenuGroup   `json:"group,omitempty"`
	Session             *MenuSession `json:"session,omitempty"`
	IsLastInGroup       bool         `json:"isLastInGroup,omitempty"`
	IsSubSession        bool         `json:"isSubSession,omitempty"`
	IsLastSubSession    bool         `json:"isLastSubSession,omitempty"`
	ParentIsLastInGroup bool         `json:"parentIsLastInGroup,omitempty"`
}

// MenuGroup contains metadata for a group item.
type MenuGroup struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Expanded     bool   `json:"expanded"`
	Order        int    `json:"order"`
	SessionCount int    `json:"sessionCount"`
	// DefaultPath is the group's EXPLICITLY configured default_path — the
	// folder new sessions in this group start in. Empty (and omitted) when
	// the user has not configured one; the client then derives its own
	// fallback from the group's newest session.
	//
	// Read straight off the field. BuildMenuSnapshot's tree comes from
	// NewGroupTreeWithGroups, which already normalizes this through the
	// CACHED resolver (internal/session/groups.go:386-388 ->
	// updateGroupDefaultPath). Do NOT call ExplicitDefaultPathForGroup or
	// DefaultPathForGroup here: they run the uncached resolveGroupDefaultPath
	// (os.Stat + up to 3 git subprocesses, ~21ms per group) and this builder
	// runs on every /api/menu request AND every SSE menu event. See the
	// header comment at internal/session/groups.go:1711-1731.
	DefaultPath string `json:"defaultPath,omitempty"`
}

// MenuSession contains metadata for a session item.
type MenuSession struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Tool         string `json:"tool"`
	ModelID      string `json:"modelId,omitempty"`
	Model        string `json:"model,omitempty"`
	ModelVersion string `json:"modelVersion,omitempty"`
	CanFork      bool   `json:"canFork"`
	// MCPSupported mirrors session.ToolSupportsMCPManager for this session's
	// tool. It is computed server-side on purpose: the predicate is
	// config-driven (a user tool can declare compatible_with = "claude"), so a
	// duplicated client-side list would be wrong for custom tools and would
	// drift. The web MCP pane reads this instead of guessing from the name.
	MCPSupported bool           `json:"mcpSupported"`
	Status       session.Status `json:"status"`
	// Acknowledged is the user's "seen" mark, so the web's hook overlay can
	// keep a turn the user already looked at idle. Not part of the API.
	Acknowledged bool `json:"-"`
	// AcknowledgedAt is when the user last looked, for the same overlay.
	AcknowledgedAt time.Time `json:"-"`
	// VisitExact: AcknowledgedAt is a visit made in the serving process
	// (nanoseconds), not one read from state.db (milliseconds).
	VisitExact bool `json:"-"`
	// GatewayDown is the live verdict of a Hermes session's gateway probe
	// (Instance.HermesGatewayDown): the overlay keeps its error. Not part of
	// the API.
	GatewayDown bool `json:"-"`
	// ErrorFromExitCode says the published error was judged from the dead
	// pane's known exit code (Instance.ErrorFromExitCode). The overlay keeps
	// such an error final (issue #3603). Not part of the API.
	ErrorFromExitCode bool `json:"-"`
	// Substate is the additive Honest-Status-v2 refinement of Status
	// (e.g. "model-unavailable", "auth-401", "idle-at-empty-prompt"). It
	// explains WHY a session is in its coarse status so consumers like the
	// Command Center can surface model-unavailable/401 distinctly instead of
	// hiding them as plain "running". Empty when there is no refinement.
	Substate string `json:"substate,omitempty"`
	// SubstateDetail is free text for the substate — the codex usage-limit
	// retry time ("try again at Oct 10th, 2026 8:03 AM"), or for a transcript
	// usage-limit / model-limit / account-blocked verdict its reason. Same
	// omitempty contract as Substate.
	SubstateDetail  string `json:"substateDetail,omitempty"`
	GroupPath       string `json:"groupPath"`
	ProjectPath     string `json:"projectPath"`
	ParentSessionID string `json:"parentSessionId,omitempty"`
	// ForkedFrom is the id of the session this one was forked from (#3639,
	// Instance.ForkedFrom): a label, not a tree parent. Absent when not a
	// fork.
	ForkedFrom  string `json:"forkedFrom,omitempty"`
	Order       int    `json:"order"`
	TmuxSession string `json:"tmuxSession,omitempty"`
	// TmuxSocketName is the tmux -L selector captured at session creation
	// (Instance.TmuxSocketName). Surfaced so the web PTY bridge can reach
	// sessions running on an isolated socket (issue #687, v1.7.50).
	TmuxSocketName string    `json:"tmuxSocketName,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	LastAccessedAt time.Time `json:"lastAccessedAt,omitempty"`
	ArchivedAt     time.Time `json:"archivedAt,omitempty"`

	// Fields below mirror *session.Instance state visible in the TUI
	// EditSessionDialog. Promoted from MISSING in tests/web/PARITY_MATRIX.md
	// so a web client can render the same edit form as the TUI without a
	// secondary lookup. All omit on zero-value so the wire stays compact.

	IsConductor bool `json:"isConductor,omitempty"`
	// ConductorName is the session's resolved conductor name
	// (Instance.ResolveConductorName): stable across a decorated or renamed
	// title. Empty for non-conductor sessions.
	ConductorName string `json:"conductorName,omitempty"`

	ClaudeSessionID   string `json:"claudeSessionId,omitempty"`
	GeminiSessionID   string `json:"geminiSessionId,omitempty"`
	GeminiModel       string `json:"geminiModel,omitempty"`
	GeminiYoloMode    *bool  `json:"geminiYoloMode,omitempty"`
	CodexSessionID    string `json:"codexSessionId,omitempty"`
	OpenCodeSessionID string `json:"opencodeSessionId,omitempty"`

	LatestPrompt string `json:"latestPrompt,omitempty"`
	Notes        string `json:"notes,omitempty"`

	// Hints and Tags are the session's recall annotations from state.db
	// (`agent-deck session annotate`): open-keyed, e.g. headline, status,
	// ticket, purpose. Filled by the GET handlers, not BuildMenuSnapshot —
	// see snapshot_annotations.go.
	Hints map[string]string `json:"hints,omitempty"`
	Tags  []string          `json:"tags,omitempty"`

	Color string `json:"color,omitempty"`

	Command         string          `json:"command,omitempty"`
	Wrapper         string          `json:"wrapper,omitempty"`
	Channels        []string        `json:"channels,omitempty"`
	ExtraArgs       []string        `json:"extraArgs,omitempty"`
	ToolOptionsJSON json.RawMessage `json:"toolOptions,omitempty"`

	Sandbox          *session.SandboxConfig `json:"sandbox,omitempty"`
	SandboxContainer string                 `json:"sandboxContainer,omitempty"`
	SSHHost          string                 `json:"sshHost,omitempty"`
	SSHRemotePath    string                 `json:"sshRemotePath,omitempty"`

	MultiRepoEnabled   bool                        `json:"multiRepoEnabled,omitempty"`
	AdditionalPaths    []string                    `json:"additionalPaths,omitempty"`
	MultiRepoTempDir   string                      `json:"multiRepoTempDir,omitempty"`
	MultiRepoWorktrees []session.MultiRepoWorktree `json:"multiRepoWorktrees,omitempty"`

	WorktreePath     string `json:"worktreePath,omitempty"`
	WorktreeRepoRoot string `json:"worktreeRepoRoot,omitempty"`
	WorktreeBranch   string `json:"worktreeBranch,omitempty"`

	TitleLocked        bool `json:"titleLocked,omitempty"`
	NoTransitionNotify bool `json:"noTransitionNotify,omitempty"`

	LoadedMCPNames []string `json:"loadedMcpNames,omitempty"`

	// claude_analytics has no underlying struct on *Instance so the matrix
	// keeps it MISSING; only gemini is exposed today.
	GeminiAnalytics *session.GeminiSessionAnalytics `json:"geminiAnalytics,omitempty"`
}

// MenuDataLoader provides menu snapshots for web APIs and push notifications.
type MenuDataLoader interface {
	LoadMenuSnapshot() (*MenuSnapshot, error)
}

// MenuSessionResolver optionally resolves a session outside the menu refresh path.
type MenuSessionResolver interface {
	ResolveMenuSession(id string) (*MenuSession, string, error)
}

// ResolveMenuSession looks up an active session and returns its effective profile.
// Loaders without a session resolver are read through their menu snapshot.
func ResolveMenuSession(loader MenuDataLoader, id string) (*MenuSession, string, error) {
	if resolver, ok := loader.(MenuSessionResolver); ok {
		return resolver.ResolveMenuSession(id)
	}
	return resolveMenuSessionFromSnapshot(loader, id)
}

func resolveMenuSessionFromSnapshot(loader MenuDataLoader, id string) (*MenuSession, string, error) {
	snapshot, err := loader.LoadMenuSnapshot()
	if err != nil || snapshot == nil {
		return nil, "", err
	}
	return snapshot.SessionByID(id), snapshot.Profile, nil
}

// SessionByID returns the session item with id, or nil if the snapshot lacks it.
func (s *MenuSnapshot) SessionByID(id string) *MenuSession {
	if s == nil {
		return nil
	}
	for _, item := range s.Items {
		if item.Type == MenuItemTypeSession && item.Session != nil && item.Session.ID == id {
			return item.Session
		}
	}
	return nil
}

// ToMenuSession converts one instance into its web DTO.
func ToMenuSession(inst *session.Instance) *MenuSession {
	tmuxName := ""
	if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
		tmuxName = tmuxSess.TmuxName()
	}
	// The fields SetField (web PATCH, CLI, TUI edits) writes under the
	// session's lock, as one copy under that lock: this runs on the TUI's
	// list rebuild while a web edit runs on its own goroutine (#3639).
	f := inst.DisplayFieldsThreadSafe()
	modelInfo := inst.LaunchModelInfoWith(f)
	visitAt, visitExact := inst.AcknowledgedVisit()
	acknowledged := false
	if tmuxSess := inst.GetTmuxSession(); tmuxSess != nil {
		acknowledged = tmuxSess.IsAcknowledged()
	}

	return &MenuSession{
		ID:                 inst.ID,
		Title:              f.Title,
		Tool:               f.Tool,
		ModelID:            modelInfo.ModelID,
		Model:              modelInfo.Model,
		ModelVersion:       modelInfo.Version,
		CanFork:            inst.CanForkWith(f),
		MCPSupported:       session.ToolSupportsMCPManager(f.Tool),
		Status:             f.Status,
		Acknowledged:       acknowledged,
		AcknowledgedAt:     visitAt,
		VisitExact:         visitExact,
		GatewayDown:        inst.HermesGatewayDown(),
		ErrorFromExitCode:  inst.ErrorFromExitCode(),
		Substate:           string(inst.CachedSubstate()),
		SubstateDetail:     inst.SubstateDetail(),
		GroupPath:          inst.GroupPath,
		ProjectPath:        f.ProjectPath,
		ParentSessionID:    inst.ParentSessionID,
		ForkedFrom:         inst.ForkedFrom,
		Order:              inst.Order,
		TmuxSession:        tmuxName,
		TmuxSocketName:     inst.TmuxSocketName,
		CreatedAt:          inst.CreatedAt,
		LastAccessedAt:     inst.GetLastAccessedAtThreadSafe(),
		ArchivedAt:         inst.ArchivedAtThreadSafe(),
		IsConductor:        inst.IsConductor,
		ConductorName:      inst.ResolveConductorNameThreadSafe(),
		ClaudeSessionID:    f.ClaudeSessionID,
		GeminiSessionID:    f.GeminiSessionID,
		GeminiModel:        f.GeminiModel,
		GeminiYoloMode:     geminiYoloMode(f),
		CodexSessionID:     f.CodexSessionID,
		OpenCodeSessionID:  f.OpenCodeSessionID,
		LatestPrompt:       inst.LatestPrompt,
		Notes:              f.Notes,
		Color:              f.Color,
		Command:            f.Command,
		Wrapper:            f.Wrapper,
		Channels:           f.Channels,
		ExtraArgs:          f.ExtraArgs,
		ToolOptionsJSON:    f.ToolOptionsJSON,
		Sandbox:            inst.Sandbox,
		SandboxContainer:   inst.SandboxContainer,
		SSHHost:            inst.SSHHost,
		SSHRemotePath:      inst.SSHRemotePath,
		MultiRepoEnabled:   inst.MultiRepoEnabled,
		AdditionalPaths:    inst.AdditionalPaths,
		MultiRepoTempDir:   inst.MultiRepoTempDir,
		MultiRepoWorktrees: inst.MultiRepoWorktrees,
		WorktreePath:       inst.WorktreePath,
		WorktreeRepoRoot:   inst.WorktreeRepoRoot,
		WorktreeBranch:     inst.WorktreeBranch,
		TitleLocked:        f.TitleLocked,
		NoTransitionNotify: inst.NoTransitionNotify,
		LoadedMCPNames:     inst.LoadedMCPNames,
		GeminiAnalytics:    inst.GeminiAnalytics,
	}
}

// geminiYoloMode is the per-session Gemini YOLO override from the locked
// copy, nil when there is none (#3639).
func geminiYoloMode(f session.DisplayFields) *bool {
	if !f.GeminiYoloModeSet {
		return nil
	}
	v := f.GeminiYoloMode
	return &v
}
