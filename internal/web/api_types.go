package web

import "github.com/asheshgoplani/agent-deck/internal/session"

// Error code constants for API error responses.
const (
	ErrCodeUnauthorized     = "UNAUTHORIZED"
	ErrCodeForbidden        = "MUTATIONS_DISABLED"
	ErrCodeCSRF             = "CROSS_ORIGIN_BLOCKED"
	ErrCodeNotFound         = "NOT_FOUND"
	ErrCodeAlreadyExists    = "ALREADY_EXISTS"
	ErrCodeBadRequest       = "INVALID_REQUEST"
	ErrCodeMethodNotAllowed = "METHOD_NOT_ALLOWED"
	ErrCodeRateLimited      = "RATE_LIMITED"
	ErrCodeInternalError    = "INTERNAL_ERROR"
	ErrCodeNotImplemented   = "NOT_IMPLEMENTED"
	ErrCodeReadOnly         = "READ_ONLY"
	ErrCodeFileLinkRefused  = "FILE_LINK_REFUSED"
	// ErrCodeRecallDisabled: the timeline route while [recall] enabled is
	// false, the gate `agent-deck recall timeline` applies.
	ErrCodeRecallDisabled = "RECALL_DISABLED"
	// ErrCodeResyncRequired: a since/before cursor that no longer describes
	// the session's transcript; the client reloads without it.
	ErrCodeResyncRequired = "RESYNC_REQUIRED"
	// ErrCodeRemoteOffline: a remote route while the fleet scan sees that
	// remote offline.
	ErrCodeRemoteOffline = "REMOTE_OFFLINE"
	// ErrCodeSessionNotRunning: a send to a session whose pane is not running.
	ErrCodeSessionNotRunning = "SESSION_NOT_RUNNING"
	// ErrCodePromptUndeliverable: a send to a session that has no prompt to
	// type into (Instance.PromptDeliveryError), refused as `session send` does.
	ErrCodePromptUndeliverable = "PROMPT_UNDELIVERABLE"
	// ErrCodeBudgetExceeded: a send to a session over an enforced
	// [costs.budgets] limit.
	ErrCodeBudgetExceeded = "BUDGET_EXCEEDED"
)

// CreateSessionRequest is the body for POST /api/sessions.
type CreateSessionRequest struct {
	Title              string   `json:"title"`
	Tool               string   `json:"tool"`
	ProjectPath        string   `json:"projectPath"`
	CreateDir          bool     `json:"createDir,omitempty"`
	CreateDirPaths     []string `json:"createDirPaths,omitempty"`
	GroupPath          string   `json:"groupPath,omitempty"`
	ModelID            string   `json:"modelId,omitempty"`
	ReasoningEffort    string   `json:"reasoningEffort,omitempty"`
	KimiPermissionMode string   `json:"kimiPermissionMode,omitempty"`
}

// CreateRemoteSessionRequest is the body for POST /api/remotes/{name}/sessions.
type CreateRemoteSessionRequest struct {
	Title              string `json:"title"`
	Tool               string `json:"tool"`
	ProjectPath        string `json:"projectPath"`
	CreateDir          bool   `json:"createDir,omitempty"`
	GroupPath          string `json:"groupPath,omitempty"`
	Account            string `json:"account,omitempty"`
	ModelID            string `json:"modelId,omitempty"`
	ReasoningEffort    string `json:"reasoningEffort,omitempty"`
	KimiPermissionMode string `json:"kimiPermissionMode,omitempty"`
}

// RemoteSessionActionResponse is returned by POST /api/remotes/{name}/sessions.
type RemoteSessionActionResponse struct {
	SessionID  string `json:"sessionId"`
	RemoteName string `json:"remoteName"`
}

// CreateGroupRequest is the body for POST /api/groups.
type CreateGroupRequest struct {
	Name       string `json:"name"`
	ParentPath string `json:"parentPath,omitempty"`
}

// UpdateGroupRequest is the body for PATCH /api/groups/:path. Both fields are
// optional, but at least one must be present.
//
// Expanded is a pointer for the same reason UpdateSessionRequest's bools are:
// a missing field must not read as "collapse this group". When both are sent,
// the handler applies Expanded first — a rename changes the path out from
// under the collapse write.
type UpdateGroupRequest struct {
	Name string `json:"name"`
	// Expanded persists the group's collapse state so the web sidebar and the
	// TUI agree. nil leaves it untouched.
	Expanded *bool `json:"expanded,omitempty"`
}

// UpdateSessionRequest is the body for PATCH /api/sessions/{id}. Every field
// is optional; only the fields present in the request body are updated.
// Pointer types let the handler distinguish "not supplied" from "set to zero
// value" — important for booleans, where a missing field must not silently
// clear the flag.
//
// Field names mirror session.Field* constants so the handler can dispatch
// directly through session.SetField without a translation table.
type UpdateSessionRequest struct {
	Title           *string `json:"title,omitempty"`
	Notes           *string `json:"notes,omitempty"`
	Color           *string `json:"color,omitempty"`
	Tool            *string `json:"tool,omitempty"`
	ExtraArgs       *string `json:"extraArgs,omitempty"`
	Plugins         *string `json:"plugins,omitempty"`
	Channels        *string `json:"channels,omitempty"`
	SkipPermissions *bool   `json:"skipPermissions,omitempty"`
	AutoMode        *bool   `json:"autoMode,omitempty"`
}

// MoveSessionRequest is the body for POST /api/sessions/{id}/move (#2368).
// GroupPath "" or "root" moves the session to the default group.
type MoveSessionRequest struct {
	GroupPath string `json:"groupPath"`
}

// MoveSessionResponse confirms a move. GroupPath is where the session landed
// (after case-insensitive matching or group creation). RestartRequired is true
// when the destination group resolves a different Claude config dir, which
// the running session only picks up on its next restart.
type MoveSessionResponse struct {
	SessionID       string `json:"sessionId"`
	GroupPath       string `json:"groupPath"`
	RestartRequired bool   `json:"restartRequired"`
}

// UpdateSessionResponse confirms a PATCH succeeded. RestartRequired is true
// when any updated field only takes effect on next launch (tool, extra-args,
// plugins, skip-permissions, auto-mode). Clients use it to prompt before/after
// issuing a separate POST .../restart.
type UpdateSessionResponse struct {
	SessionID       string   `json:"sessionId"`
	UpdatedFields   []string `json:"updatedFields"`
	RestartRequired bool     `json:"restartRequired"`
}

// SessionActionResponse is returned by session action endpoints.
type SessionActionResponse struct {
	SessionID string         `json:"sessionId"`
	Status    session.Status `json:"status"`
}

// WorktreeFinishRequest is the body for POST /api/sessions/{id}/worktree/finish.
// All fields are optional. Mirrors `agent-deck worktree finish` CLI flags.
// See issue #1126.
type WorktreeFinishRequest struct {
	Into       string `json:"into,omitempty"`
	NoMerge    bool   `json:"noMerge,omitempty"`
	KeepBranch bool   `json:"keepBranch,omitempty"`
	Force      bool   `json:"force,omitempty"`
}

// WorktreeFinishResponse is returned by POST /api/sessions/{id}/worktree/finish.
type WorktreeFinishResponse struct {
	SessionID     string `json:"sessionId"`
	Branch        string `json:"branch"`
	MergedInto    string `json:"mergedInto,omitempty"`
	Merged        bool   `json:"merged"`
	BranchDeleted bool   `json:"branchDeleted"`
}

// SettingsResponse is returned by GET /api/settings.
type SettingsResponse struct {
	Profile      string `json:"profile"`
	ReadOnly     bool   `json:"readOnly"`
	WebMutations bool   `json:"webMutations"`
	Version      string `json:"version"`
	// BuildDate is the build day ("YYYY-MM-DD"), "" when unknown.
	// LatestVersion is the newest release in the local update-check cache
	// ("" unknown; the handler never calls the network) and
	// UpdateAvailable reports that it is newer than Version.
	BuildDate       string `json:"buildDate"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`

	// show_only_installed_tools filter (issue #1259). ToolFilter reports the
	// flag is on; VisibleTools lists the tool names that resolved on PATH (the
	// web dialog intersects its static list against this); ToolFilterFallback
	// reports the empty-fallback so the dialog shows a "showing all" hint. With
	// the flag off ToolFilter is false and the dialog ignores the other fields.
	ToolFilter         bool     `json:"toolFilter"`
	VisibleTools       []string `json:"visibleTools"`
	ToolFilterFallback bool     `json:"toolFilterFallback"`

	// hidden_tools denylist from [ui]. HiddenTools is the configured list;
	// PickerTools is the ordered new-session picker after hidden_tools and
	// show_only_installed_tools ("" mapped to "shell" for web).
	HiddenTools []string `json:"hiddenTools"`
	PickerTools []string `json:"pickerTools"`

	// Link-open policy for the web terminal (issue #1682). TrustedDomains
	// are normalized hosts whose links open without a confirm;
	// ConfirmLinkOpen reports whether every other host still confirms.
	TrustedDomains  []string `json:"trustedDomains"`
	ConfirmLinkOpen bool     `json:"confirmLinkOpen"`
	// OSC52Clipboard is the web terminal's OSC 52 clipboard-write policy:
	// "off", "gesture" or "on" ([web] osc52_clipboard, WUI-1).
	OSC52Clipboard string `json:"osc52Clipboard"`
	// FileLinkRoots are the `[web] file_link_roots` directories whose
	// file:// links open through GET /api/files (issue #2676). Empty means
	// file links only copy their path.
	FileLinkRoots []string `json:"fileLinkRoots"`
	// FileLinkHost is this machine's hostname: a file://<host>/path link
	// (what `ls --hyperlink` emits) is this machine's file only when the
	// host matches.
	FileLinkHost string `json:"fileLinkHost"`
	// PhoneView is the effective [web] phone_view (or --phone-view). The
	// page itself carries it too, in index.html's agentdeck-phone-view meta.
	PhoneView bool `json:"phoneView"`
	// ChatSend is whether the Chat tab may send: [web] chat_send on a
	// server that accepts writes.
	ChatSend bool `json:"chatSend"`
	// RemoteControl is whether [web] remote_control is enabled for remote
	// session catalogs, lifecycle controls, and interactive SSH terminals.
	RemoteControl bool `json:"remoteControl"`

	// ModelCatalog carries the same model and effort lists the TUI dialog
	// uses, keyed by picker tool name, so the web dialog shows models the
	// installed CLI reports (#2388). Tools without a catalog are omitted and
	// the dialog keeps its built-in list for them.
	ModelCatalog map[string]ToolModelCatalog `json:"modelCatalog"`
}

// ToolModelCatalog is one tool's entry in SettingsResponse.ModelCatalog.
type ToolModelCatalog struct {
	Models           []string            `json:"models"`
	ReasoningEfforts []string            `json:"reasoningEfforts"`
	ModelEfforts     map[string][]string `json:"modelEfforts,omitempty"`
}

// ProfilesResponse is returned by GET /api/profiles.
type ProfilesResponse struct {
	Current  string   `json:"current"`
	Profiles []string `json:"profiles"`
}

// SSESessionEvent is emitted on session:created and session:updated events.
type SSESessionEvent struct {
	EventType string       `json:"eventType"`
	Session   *MenuSession `json:"session"`
}

// SSEDeleteEvent is emitted on session:deleted events.
type SSEDeleteEvent struct {
	EventType string `json:"eventType"`
	ID        string `json:"id"`
}

// SSEGroupEvent is emitted on group:created and group:updated events.
type SSEGroupEvent struct {
	EventType string     `json:"eventType"`
	Group     *MenuGroup `json:"group"`
}

// SSECostEvent is emitted on cost:updated events.
type SSECostEvent struct {
	EventType string  `json:"eventType"`
	SessionID string  `json:"sessionId"`
	Cost      float64 `json:"cost"`
}
