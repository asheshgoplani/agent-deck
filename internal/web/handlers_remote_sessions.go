package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// remoteSessionRunner is the narrow SSH runner surface used by remote catalog,
// remote session creation, lookup, and remote web terminal attach routes.
type remoteSessionRunner interface {
	FetchCreationCatalog(ctx context.Context) (*session.RemoteCreationCatalog, error)
	CreateSessionWithOptions(ctx context.Context, opts session.RemoteAddOptions) (string, error)
	LookupSessions(ctx context.Context, ids []string) ([]session.RemoteSessionInfo, error)
	StartSession(ctx context.Context, sessionID string) error
	StopSession(ctx context.Context, sessionID string) error
	RestartSession(ctx context.Context, sessionID string) error
	DeleteSession(ctx context.Context, sessionID string) error
	WebAttachCommand(sessionID string) (*exec.Cmd, error)
}

func configuredRemoteSessionRunner(name string) (remoteSessionRunner, error) {
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	remote, ok := cfg.Remotes[name]
	if !ok {
		return nil, errRemoteNotConfigured
	}
	return session.NewSSHRunner(name, remote), nil
}

// Tunable timeouts and per-remote concurrency limits (vars so tests can override).
var (
	remoteCreateTimeout   = 45 * time.Second
	remoteLookupTimeout   = 10 * time.Second
	remoteCreateInFlight  = 2
	remoteTerminalPerHost = 6
)

type remoteCatalogResponse struct {
	RemoteName         string                       `json:"remoteName"`
	Legacy             bool                         `json:"legacy,omitempty"`
	DefaultTool        string                       `json:"defaultTool,omitempty"`
	Tools              []session.RemoteCreationTool `json:"tools"`
	Accounts           []string                     `json:"accounts"`
	KimiPermissionMode string                       `json:"kimiPermissionMode,omitempty"`
}

func (s *Server) openRemoteSessionRunner(name string) (remoteSessionRunner, error) {
	if s.remoteSessionRunner != nil {
		return s.remoteSessionRunner(name)
	}
	return configuredRemoteSessionRunner(name)
}

// lookupOnlineRemote checks the in-memory fleet snapshot for name and writes
// the matching error response (503 or 404) when the remote is unavailable.
func (s *Server) lookupOnlineRemote(w http.ResponseWriter, name string) (session.RemoteFleetRemote, bool) {
	if s.remoteFleet == nil {
		writeAPIError(w, http.StatusServiceUnavailable, ErrCodeNotImplemented, "remote fleet is unavailable")
		return session.RemoteFleetRemote{}, false
	}
	fleet := s.remoteFleet.Snapshot()
	if fleet.ObservedAt.IsZero() {
		writeAPIError(w, http.StatusServiceUnavailable, ErrCodeRemoteOffline, "remotes not scanned yet")
		return session.RemoteFleetRemote{}, false
	}
	for _, remote := range fleet.Remotes {
		if remote.Name != name {
			continue
		}
		if !remote.Online {
			writeAPIError(w, http.StatusServiceUnavailable, ErrCodeRemoteOffline, "remote is offline")
			return session.RemoteFleetRemote{}, false
		}
		return remote, true
	}
	writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote not found")
	return session.RemoteFleetRemote{}, false
}

// handleRemoteCatalog serves GET /api/remotes/{name}/catalog.
func (s *Server) handleRemoteCatalog(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := s.lookupOnlineRemote(w, name); !ok {
		return
	}
	runner, err := s.openRemoteSessionRunner(name)
	if errors.Is(err, errRemoteNotConfigured) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to open the remote")
		return
	}

	slots := s.remoteTimelineSlot(name)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many reads in flight for this remote")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), remoteTimelineTimeout)
	defer cancel()
	catalog, err := runner.FetchCreationCatalog(ctx)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
			writeAPIError(w, http.StatusGatewayTimeout, ErrCodeInternalError, "remote catalog request timed out")
			return
		}
		writeAPIError(w, http.StatusBadGateway, ErrCodeInternalError, termtext.CleanField(err.Error()))
		return
	}

	tools := catalog.Tools
	if tools == nil {
		tools = []session.RemoteCreationTool{}
	}
	accounts := catalog.Accounts
	if accounts == nil {
		accounts = []string{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, remoteCatalogResponse{
		RemoteName:         name,
		Legacy:             catalog.Legacy,
		DefaultTool:        catalog.DefaultTool,
		Tools:              tools,
		Accounts:           accounts,
		KimiPermissionMode: catalog.KimiPermissionMode,
	})
}

// handleRemoteCreateSession serves POST /api/remotes/{name}/sessions.
func (s *Server) handleRemoteCreateSession(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.checkMutationsAllowed(w) {
		return
	}
	if !s.checkMutationRateLimit(w) {
		return
	}

	var req CreateRemoteSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid request body")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.ProjectPath = strings.TrimSpace(req.ProjectPath)
	req.GroupPath = strings.TrimSpace(req.GroupPath)
	req.Tool = strings.TrimSpace(req.Tool)
	req.Account = strings.TrimSpace(req.Account)
	req.ModelID = strings.TrimSpace(req.ModelID)
	req.ReasoningEffort = strings.TrimSpace(req.ReasoningEffort)
	req.KimiPermissionMode = strings.TrimSpace(req.KimiPermissionMode)

	if req.Title == "" {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "title is required")
		return
	}
	if req.ProjectPath == "" {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "projectPath is required")
		return
	}
	if !termtext.Safe(req.Title) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid title")
		return
	}
	if !termtext.Safe(req.ProjectPath) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid projectPath")
		return
	}
	if !termtext.Safe(req.GroupPath) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid groupPath")
		return
	}
	if !validToolName(req.Tool) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid tool name")
		return
	}
	if !termtext.Safe(req.Account) || !termtext.Safe(req.ModelID) || !termtext.Safe(req.ReasoningEffort) || !termtext.Safe(req.KimiPermissionMode) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid session option")
		return
	}
	if req.Account != "" && (strings.ContainsAny(req.Account, `/\`) || strings.HasPrefix(req.Account, "~") || strings.HasPrefix(req.Account, ".")) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "account must be a named slot on the remote, not a directory path")
		return
	}
	if req.Tool == "kimi" && req.KimiPermissionMode != "" {
		if err := session.ValidateKimiPermissionMode(req.KimiPermissionMode); err != nil {
			writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, err.Error())
			return
		}
	}

	if _, ok := s.lookupOnlineRemote(w, name); !ok {
		return
	}
	runner, err := s.openRemoteSessionRunner(name)
	if errors.Is(err, errRemoteNotConfigured) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to open the remote")
		return
	}

	slots := s.remoteCreateSlot(name)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many session launches in flight for this remote")
		return
	}

	tool := req.Tool
	if strings.EqualFold(tool, "shell") {
		tool = ""
	}
	opts := session.RemoteAddOptions{
		Title:              req.Title,
		Tool:               tool,
		Path:               req.ProjectPath,
		Group:              req.GroupPath,
		Account:            req.Account,
		Model:              req.ModelID,
		ReasoningEffort:    req.ReasoningEffort,
		KimiPermissionMode: req.KimiPermissionMode,
		CreateDir:          req.CreateDir,
	}

	ctx, cancel := context.WithTimeout(r.Context(), remoteCreateTimeout)
	defer cancel()
	sessionID, err := runner.CreateSessionWithOptions(ctx, opts)
	if err != nil {
		var queuedErr *session.RemoteSessionQueuedError
		if errors.As(err, &queuedErr) && queuedErr.ID != "" {
			writeJSON(w, http.StatusCreated, RemoteSessionActionResponse{
				SessionID:  queuedErr.ID,
				RemoteName: name,
			})
			return
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
			writeAPIError(w, http.StatusGatewayTimeout, ErrCodeInternalError, "remote session creation timed out")
			return
		}
		if session.IsRemotePathMissing(err) {
			writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "remote path does not exist (enable Create folder to create it)")
			return
		}
		msg := termtext.CleanField(err.Error())
		if strings.Contains(msg, "unsupported remote creation") || strings.Contains(msg, "looks like a config directory") {
			writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, msg)
			return
		}
		writeAPIError(w, http.StatusBadGateway, ErrCodeInternalError, msg)
		return
	}

	writeJSON(w, http.StatusCreated, RemoteSessionActionResponse{
		SessionID:  sessionID,
		RemoteName: name,
	})
}

// handleRemoteDeleteSession serves DELETE /api/remotes/{name}/sessions/{id}.
func (s *Server) handleRemoteDeleteSession(w http.ResponseWriter, r *http.Request, name, id string) {
	if r.Method != http.MethodDelete {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.checkMutationsAllowed(w) {
		return
	}
	if !s.checkMutationRateLimit(w) {
		return
	}
	if !remoteTimelineID.MatchString(id) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote session not found")
		return
	}
	if _, ok := s.lookupOnlineRemote(w, name); !ok {
		return
	}
	runner, err := s.openRemoteSessionRunner(name)
	if errors.Is(err, errRemoteNotConfigured) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to open the remote")
		return
	}

	slots := s.remoteCreateSlot(name)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many remote mutations in flight for this remote")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), remoteTimelineTimeout)
	defer cancel()
	if err := runner.DeleteSession(ctx, id); err != nil {
		writeRemoteMutationFailure(w, ctx, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id, "remoteName": name})
}

// handleRemoteSessionAction serves POST /api/remotes/{name}/sessions/{id}/{start|stop|restart}.
func (s *Server) handleRemoteSessionAction(w http.ResponseWriter, r *http.Request, name, id, action string) {
	if action != "start" && action != "stop" && action != "restart" {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "unknown remote session action")
		return
	}
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.checkMutationsAllowed(w) {
		return
	}
	if !s.checkMutationRateLimit(w) {
		return
	}
	if !remoteTimelineID.MatchString(id) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote session not found")
		return
	}
	if _, ok := s.lookupOnlineRemote(w, name); !ok {
		return
	}
	runner, err := s.openRemoteSessionRunner(name)
	if errors.Is(err, errRemoteNotConfigured) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to open the remote")
		return
	}

	slots := s.remoteCreateSlot(name)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many remote mutations in flight for this remote")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), remoteTimelineTimeout)
	defer cancel()
	switch action {
	case "start":
		err = runner.StartSession(ctx, id)
	case "stop":
		err = runner.StopSession(ctx, id)
	case "restart":
		err = runner.RestartSession(ctx, id)
	}
	if err != nil {
		writeRemoteMutationFailure(w, ctx, r, err)
		return
	}
	writeJSON(w, http.StatusOK, RemoteSessionActionResponse{SessionID: id, RemoteName: name})
}

func writeRemoteMutationFailure(w http.ResponseWriter, ctx context.Context, r *http.Request, err error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
		writeAPIError(w, http.StatusGatewayTimeout, ErrCodeInternalError, "remote session action timed out")
		return
	}
	msg := termtext.CleanField(err.Error())
	if strings.Contains(strings.ToLower(msg), "not found") {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote session not found")
		return
	}
	writeAPIError(w, http.StatusBadGateway, ErrCodeInternalError, msg)
}

// handleRemoteSessionWS serves GET /ws/remotes/{name}/sessions/{id}, bridging
// an interactive xterm.js terminal to a remote host's tmux session over a
// dedicated SSH PTY.
func (s *Server) handleRemoteSessionWS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.authorizeWSRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized")
		return
	}

	const prefix = "/ws/remotes/"
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "sessions" || parts[2] == "" {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "remote name and session id are required")
		return
	}
	remoteName, sessionID := parts[0], parts[2]
	if !remoteTimelineID.MatchString(sessionID) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote session not found")
		return
	}

	remote, ok := s.lookupOnlineRemote(w, remoteName)
	if !ok {
		return
	}
	runner, err := s.openRemoteSessionRunner(remoteName)
	if errors.Is(err, errRemoteNotConfigured) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to open the remote")
		return
	}

	inSnapshot := false
	for _, inst := range remote.Sessions {
		if inst.ID == sessionID && !inst.Archived {
			inSnapshot = true
			break
		}
	}
	if !inSnapshot {
		// Freshly created sessions may be opened before the background fleet
		// scanner ticks. Confirm existence directly on the remote once.
		lookupCtx, cancel := context.WithTimeout(r.Context(), remoteLookupTimeout)
		found, lookupErr := runner.LookupSessions(lookupCtx, []string{sessionID})
		cancel()
		if lookupErr != nil {
			if errors.Is(lookupCtx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
				writeAPIError(w, http.StatusGatewayTimeout, ErrCodeInternalError, "remote session lookup timed out")
				return
			}
			writeAPIError(w, http.StatusBadGateway, ErrCodeInternalError, "failed to look up remote session")
			return
		}
		matched := false
		for _, inst := range found {
			if inst.ID == sessionID && !inst.Archived {
				matched = true
				break
			}
		}
		if !matched {
			writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "remote session not found")
			return
		}
	}

	cmd, err := runner.WebAttachCommand(sessionID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid remote attach target")
		return
	}

	slots := s.remoteTerminalSlot(remoteName)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many open terminals for this remote")
		return
	}

	logTarget := logging.SanitizeValue(remoteName) + "/" + logging.SanitizeValue(sessionID)
	attach := func(writer *wsConnWriter) (*tmuxPTYBridge, *wsServerMessage) {
		bridge, attachErr := attachRemotePTYBridge(cmd, sessionID, writer)
		if attachErr != nil {
			logging.ForComponent(logging.CompWeb).Error("remote_terminal_attach_failed",
				slog.String("remote_session", logTarget),
				slog.String("error", logging.SanitizeValue(attachErr.Error())))
			return nil, &wsServerMessage{
				Type:      "error",
				Code:      "TERMINAL_ATTACH_FAILED",
				Message:   "failed to attach remote terminal bridge",
				Hint:      "Verify SSH connectivity and that the remote session is running.",
				SessionID: sessionID,
				Time:      time.Now().UTC(),
			}
		}
		return bridge, nil
	}

	s.serveTerminalWS(w, r, sessionID, remoteName, logTarget, attach)
}

func (s *Server) remoteCreateSlot(name string) chan struct{} {
	s.remoteOpMu.Lock()
	defer s.remoteOpMu.Unlock()
	if s.remoteCreateSlots == nil {
		s.remoteCreateSlots = make(map[string]chan struct{})
	}
	slots, ok := s.remoteCreateSlots[name]
	if !ok {
		slots = make(chan struct{}, remoteCreateInFlight)
		s.remoteCreateSlots[name] = slots
	}
	return slots
}

func (s *Server) remoteTerminalSlot(name string) chan struct{} {
	s.remoteOpMu.Lock()
	defer s.remoteOpMu.Unlock()
	if s.remoteTerminalSlots == nil {
		s.remoteTerminalSlots = make(map[string]chan struct{})
	}
	slots, ok := s.remoteTerminalSlots[name]
	if !ok {
		slots = make(chan struct{}, remoteTerminalPerHost)
		s.remoteTerminalSlots[name] = slots
	}
	return slots
}
