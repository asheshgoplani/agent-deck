package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

var sendLog = logging.ForComponent(logging.CompWeb)

// maxChatSendBytes caps one chat message. The worker types it into the pane
// through the normal `session send` path and rewrites its record on every
// state change, so a message stays well under what a paste should be, yet
// far above any prompt a person types or pastes from a phone.
const maxChatSendBytes = 32 << 10

// maxChatSendStatus caps the finished sends send-status returns. Unfinished
// sends are always returned.
const maxChatSendStatus = 20

// chatSendKeyPrefix starts the sendqueue key of a web chat send.
const chatSendKeyPrefix = "web-send:"

// validChatClientID is the client's per-message idempotency id.
var validChatClientID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// Test seams: tests never start a worker process or need a live tmux pane.
var (
	chatSendWorker     = sendqueue.SpawnWorker
	chatSessionRunning = func(inst *session.Instance) bool { return inst.Exists() }
)

var errChatSessionNotFound = errors.New("session not found")

// loadChatSession loads a session of the server's profile and returns the
// profile storage actually opened, resolved as rule 2 asks.
func (s *Server) loadChatSession(id string) (*session.Instance, string, error) {
	service, ok := s.menuData.(*SessionDataService)
	if !ok {
		service = NewSessionDataService(s.cfg.Profile)
	}
	storage, profile, err := service.resolveAndOpenStorage()
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = storage.Close() }()
	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return nil, "", err
	}
	if profile == "" {
		profile = session.GetEffectiveProfile("")
	}
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			return inst, profile, nil
		}
	}
	return nil, "", errChatSessionNotFound
}

// chatSendDir loads the session and its profile's send queue directory, or
// writes the error response and returns false.
func (s *Server) chatSendDir(w http.ResponseWriter, id string) (*session.Instance, string, string, bool) {
	inst, profile, err := s.loadChatSession(id)
	if errors.Is(err, errChatSessionNotFound) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "session not found")
		return nil, "", "", false
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to load session data")
		return nil, "", "", false
	}
	profileDir, err := session.GetProfileDir(profile)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to resolve the profile directory")
		return nil, "", "", false
	}
	return inst, profile, sendqueue.Dir(profileDir), true
}

// handleSessionSend is POST /api/sessions/{id}/send: queue a chat message for
// a local session through the send queue, as `session send --queue` does.
// The send is keyed by session and client_id, so a retried POST returns the
// record the first one queued and is never sent twice.
func (s *Server) handleSessionSend(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if s.cfg.ReadOnly {
		writeAPIError(w, http.StatusForbidden, ErrCodeReadOnly, "the server is read-only")
		return
	}
	if !s.checkMutationsAllowed(w) || !s.checkMutationRateLimit(w) {
		return
	}
	var req struct {
		Text     string `json:"text"`
		ClientID string `json:"client_id"`
	}
	// JSON escapes can take several bytes per text byte; the text itself is
	// checked against maxChatSendBytes below.
	r.Body = http.MaxBytesReader(w, r.Body, 8*maxChatSendBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "text is required")
		return
	}
	if len(req.Text) > maxChatSendBytes {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "text is longer than 32 KiB")
		return
	}
	if !validChatClientID.MatchString(req.ClientID) {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "client_id must be 8 to 64 letters, digits, '-' or '_'")
		return
	}
	inst, profile, dir, ok := s.chatSendDir(w, id)
	if !ok {
		return
	}
	if !chatSessionRunning(inst) {
		writeAPIError(w, http.StatusConflict, ErrCodeBadRequest, "session is not running")
		return
	}
	now := time.Now()
	queued := sendqueue.Send{
		SessionID: inst.ID, SessionTitle: inst.Title, Tool: inst.Tool, Running: true,
		Message: req.Text, Sender: "web", Deadline: now.Add(sendqueue.DefaultRetryBudget),
		Key:                chatSendKeyPrefix + inst.ID + ":" + req.ClientID,
		RequireInputPrompt: true, IgnoreBudget: true,
	}
	if session.IsClaudeCompatible(inst.Tool) {
		queued.ClaudeSessionID = inst.ClaudeSessionID
	}
	record, created, err := sendqueue.EnqueueOnce(profile, dir, queued, now)
	if err != nil {
		sendLog.Error("web_send_enqueue_failed", slog.String("session_id", inst.ID), slog.String("error", err.Error()))
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to queue message")
		return
	}
	result := map[string]any{
		"send_id": record.SendID, "client_id": req.ClientID, "state": record.State,
		"final": record.Final(), "reason": record.Reason, "created": created,
	}
	if !record.Final() {
		// A retry kicks the worker too: the first one may never have started.
		// A second worker for the same target exits at once on its lock.
		if err := chatSendWorker(profile, inst.ID); err != nil {
			sendLog.Warn("web_send_worker_start_failed", slog.String("session_id", inst.ID), slog.String("error", err.Error()))
			result["warning"] = "queued, but the delivery worker could not start yet"
		}
	}
	writeJSON(w, http.StatusAccepted, result)
}

// chatSendStatus is one send in GET /api/sessions/{id}/send-status.
type chatSendStatus struct {
	SendID      string `json:"send_id"`
	ClientID    string `json:"client_id,omitempty"`
	Sender      string `json:"sender,omitempty"`
	State       string `json:"state"`
	Final       bool   `json:"final"`
	Settled     bool   `json:"settled,omitempty"`
	Message     string `json:"message"`
	Reason      string `json:"reason,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	LandedRowID string `json:"landed_row_id,omitempty"`
	LandedAt    string `json:"landed_at,omitempty"`
}

// handleSessionSendStatus is GET /api/sessions/{id}/send-status: the
// session's unfinished sends and its last few finished ones, oldest first.
func (s *Server) handleSessionSendStatus(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	inst, _, dir, ok := s.chatSendDir(w, id)
	if !ok {
		return
	}
	records, err := sendqueue.List(dir, inst.ID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read send status")
		return
	}
	finished := 0
	for _, rec := range records {
		if rec.Final() {
			finished++
		}
	}
	keyPrefix := chatSendKeyPrefix + inst.ID + ":"
	sends := make([]chatSendStatus, 0)
	for _, rec := range records {
		if rec.Final() {
			finished--
			if finished >= maxChatSendStatus {
				continue
			}
		}
		clientID := ""
		if strings.HasPrefix(rec.Key, keyPrefix) {
			clientID = strings.TrimPrefix(rec.Key, keyPrefix)
		}
		sends = append(sends, chatSendStatus{
			SendID: rec.SendID, ClientID: clientID, Sender: rec.Sender, State: rec.State,
			Final: rec.Final(), Settled: rec.Settled, Message: rec.Message, Reason: rec.Reason,
			CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt, LandedRowID: rec.LandedRowID, LandedAt: rec.LandedAt,
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"sends": sends})
}
