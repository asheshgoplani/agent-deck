package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A waiting push can carry an approval: what kind of prompt is showing and,
// for a Codex approval the server can read in full, a Deny button. Deny posts
// a single-use ticket to POST /api/push/answer, which answers only the
// displayed "No" option and only after the pane is read again and shows the
// same prompt occurrence. Approve is never offered from a push: it needs the
// app (the input-prompt card). A Claude permission dialog is Review only: no
// Claude menu parser exists yet that is as strict as Codex's.

// Ticket error codes of POST /api/push/answer. None of these sent a key.
const (
	ErrCodeTicketUnknown  = "TICKET_UNKNOWN"
	ErrCodeTicketExpired  = "TICKET_EXPIRED"
	ErrCodeTicketMismatch = "TICKET_MISMATCH"
)

const (
	pushApprovalKindCodex  = "codex_approval"
	pushApprovalKindClaude = "claude_permission"
	// pushTicketTTL is how long a push's Deny button can answer.
	pushTicketTTL = 120 * time.Second
	// pushAnswerElsewhere ends every refusal: the push never answers twice.
	pushAnswerElsewhere = "; nothing was sent, answer in the app"
)

// pushApproval is the approval part of a push payload. It never holds the
// request text, so nothing of the command shows on a lock screen. Options is
// the Deny button only, empty when the push is Review only.
type pushApproval struct {
	Kind      string              `json:"kind"`
	Ticket    string              `json:"ticket,omitempty"`
	Options   []inputPromptOption `json:"options,omitempty"`
	ExpiresAt string              `json:"expiresAt,omitempty"`
}

// pushTicket binds a Deny button to one push subscription, one session and
// one prompt occurrence (its input-prompt id) and one option.
type pushTicket struct {
	profile, sessionID, promptID string
	endpoint, choice             string
	// label names the ticket in logs (pushTicketLabel), set by mint.
	label   string
	expires time.Time
	// seen is the last read of the pane that showed promptID.
	seen time.Time
	used bool
}

// pushTicketStore holds tickets in memory only: a restart kills them all.
type pushTicketStore struct {
	mu      sync.Mutex
	tickets map[string]*pushTicket
}

// pushTicketLabel names a ticket in logs: 8 hex characters of its SHA-256,
// so a log line never holds any part of the ticket itself (a bearer secret)
// and never text the client sent (CodeQL go/log-injection).
func pushTicketLabel(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

func (st *pushTicketStore) mint(t pushTicket) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(t.seen)
	if st.tickets == nil {
		st.tickets = make(map[string]*pushTicket)
	}
	id := rand.Text() // 26 base32 characters, 130 random bits
	t.label = pushTicketLabel(id)
	st.tickets[id] = &t
	return id
}

// take spends a ticket. It returns a copy and "" on the first use; an error
// code when the ticket is unknown, expired or already used.
func (st *pushTicketStore) take(id string, now time.Time) (pushTicket, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	t := st.tickets[id]
	switch {
	case t == nil:
		return pushTicket{}, ErrCodeTicketUnknown
	case t.used:
		return pushTicket{}, ErrCodeAlreadyAnswered
	case !now.Before(t.expires):
		return pushTicket{}, ErrCodeTicketExpired
	}
	t.used = true
	return *t, ""
}

// liveSessions returns the profile and session of every unused ticket.
func (st *pushTicketStore) liveSessions(now time.Time) map[[2]string]bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(now)
	out := make(map[[2]string]bool)
	for _, t := range st.tickets {
		if !t.used {
			out[[2]string{t.profile, t.sessionID}] = true
		}
	}
	return out
}

// sawPrompt records a read of the session's pane that showed promptID.
func (st *pushTicketStore) sawPrompt(profile, sessionID, promptID string, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, t := range st.tickets {
		if t.profile == profile && t.sessionID == sessionID && t.promptID == promptID {
			t.seen = now
		}
	}
}

// pruneLocked drops tickets past their expiry, used or not.
func (st *pushTicketStore) pruneLocked(now time.Time) {
	for id, t := range st.tickets {
		if !now.Before(t.expires) {
			delete(st.tickets, id)
		}
	}
}

// pushDenyOption returns the one displayed option whose own text (before any
// quoted command) starts with the word "No". None, or more than one, means
// no Deny button.
func pushDenyOption(view *inputPrompt) (inputPromptOption, bool) {
	var found []inputPromptOption
	for _, option := range view.Options {
		label := strings.ToLower(strings.TrimSpace(option.Label))
		if first := strings.Index(label, "`"); first >= 0 {
			label = label[:first]
		}
		rest, ok := strings.CutPrefix(label, "no")
		if ok && (rest == "" || !isASCIILetter(rest[0])) {
			found = append(found, option)
		}
	}
	if len(found) != 1 {
		return inputPromptOption{}, false
	}
	return found[0], true
}

func isASCIILetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

// pushApprovals reads the pane of a session that just turned waiting and
// returns the approval each endpoint's push carries, or nil for a plain push.
// A Codex prompt that the server would answer gets a Deny ticket per
// endpoint; any doubt leaves the push Review only.
func (s *Server) pushApprovals(ms *MenuSession, endpoints []string) map[string]*pushApproval {
	if ms == nil {
		return nil
	}
	if !session.IsCodexCompatible(ms.Tool) {
		if session.IsClaudeCompatible(ms.Tool) && ms.Substate == string(tmux.SubstateInteractiveMenu) {
			return sameApprovalFor(endpoints, &pushApproval{Kind: pushApprovalKindClaude})
		}
		return nil
	}
	inst, profile, err := s.loadInputPromptSession(ms.ID)
	if err != nil || inst.IsSSH() {
		return nil
	}
	gateKey := inputPromptKey(profile, inst.ID)
	unlock := inputPromptGate.lock(gateKey)
	defer unlock()
	target := inputPromptTarget(inst)
	if target == nil {
		return nil
	}
	_, view, err := readInputPromptLocked(target, gateKey, profile, inst.ID)
	if err != nil || view == nil {
		return nil
	}
	review := &pushApproval{Kind: pushApprovalKindCodex}
	deny, ok := pushDenyOption(view)
	if !view.Answerable || view.Answered || !ok || !s.cfg.WebMutations || s.cfg.ReadOnly {
		return sameApprovalFor(endpoints, review)
	}
	now := inputPromptNow()
	out := make(map[string]*pushApproval, len(endpoints))
	for _, endpoint := range endpoints {
		ticket := s.pushTickets.mint(pushTicket{
			profile: profile, sessionID: inst.ID, promptID: view.ID,
			endpoint: endpoint, choice: deny.Choice,
			expires: now.Add(pushTicketTTL), seen: now,
		})
		out[endpoint] = &pushApproval{
			Kind:      pushApprovalKindCodex,
			Ticket:    ticket,
			Options:   []inputPromptOption{{Choice: deny.Choice, Label: "Deny"}},
			ExpiresAt: now.Add(pushTicketTTL).UTC().Format(time.RFC3339),
		}
	}
	return out
}

func sameApprovalFor(endpoints []string, approval *pushApproval) map[string]*pushApproval {
	out := make(map[string]*pushApproval, len(endpoints))
	for _, endpoint := range endpoints {
		out[endpoint] = approval
	}
	return out
}

// refreshPushApprovals reads, on every push tick, the pane of each session
// with a live ticket. A prompt cleared and asked again between the push and
// the tap then gets a new occurrence (a new id), and a ticket whose prompt
// was not seen in the last inputPromptFreshness cannot answer.
func (s *Server) refreshPushApprovals() {
	for key := range s.pushTickets.liveSessions(inputPromptNow()) {
		inst, profile, err := s.loadInputPromptSession(key[1])
		if err != nil || profile != key[0] {
			continue
		}
		gateKey := inputPromptKey(profile, inst.ID)
		unlock := inputPromptGate.lock(gateKey)
		if target := inputPromptTarget(inst); target != nil {
			if _, view, err := readInputPromptLocked(target, gateKey, profile, inst.ID); err == nil && view != nil {
				s.pushTickets.sawPrompt(profile, inst.ID, view.ID, inputPromptNow())
			}
		}
		unlock()
	}
}

// handlePushAnswer serves POST /api/push/answer {ticket, choice, endpoint}:
// the Deny button of a push. It needs both the owner's auth and an unused,
// unexpired ticket, and answers through the input-prompt answer path.
func (s *Server) handlePushAnswer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorizeRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized"+pushAnswerElsewhere)
		return
	}
	if s.cfg.ReadOnly {
		writeAPIError(w, http.StatusForbidden, ErrCodeReadOnly, "the server is read-only"+pushAnswerElsewhere)
		return
	}
	if !s.cfg.WebMutations {
		writeAPIError(w, http.StatusForbidden, ErrCodeForbidden, "web mutations are disabled"+pushAnswerElsewhere)
		return
	}
	if !s.checkMutationRateLimit(w) {
		return
	}
	var req struct {
		Ticket   string `json:"ticket"`
		Choice   string `json:"choice"`
		Endpoint string `json:"endpoint"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ticket == "" || req.Choice == "" {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "ticket and choice are required"+pushAnswerElsewhere)
		return
	}
	ticket, code := s.pushTickets.take(req.Ticket, inputPromptNow())
	if code != "" {
		writeAPIError(w, http.StatusConflict, code, "this button can no longer answer"+pushAnswerElsewhere)
		return
	}

	outcome := "ticket_mismatch"
	defer func() {
		inputPromptLog.Info("push_answer",
			slog.String("session_id", ticket.sessionID),
			slog.String("option", ticket.choice),
			slog.String("outcome", outcome),
			slog.String("ticket", ticket.label))
	}()
	if req.Choice != ticket.choice || strings.TrimSpace(req.Endpoint) != ticket.endpoint {
		writeAPIError(w, http.StatusConflict, ErrCodeTicketMismatch, "this button is not for this answer"+pushAnswerElsewhere)
		return
	}
	inst, profile, err := s.loadInputPromptSession(ticket.sessionID)
	if errors.Is(err, ErrSessionNotFound) || (err == nil && profile != ticket.profile) {
		outcome = "not_found"
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "session not found"+pushAnswerElsewhere)
		return
	}
	if err != nil {
		outcome = "load_failed"
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to load session data"+pushAnswerElsewhere)
		return
	}
	if !session.IsCodexCompatible(inst.Tool) || inst.IsSSH() {
		outcome = "unsupported"
		writeAPIError(w, http.StatusConflict, ErrCodeUnsupportedSession, "this session cannot be answered from a push"+pushAnswerElsewhere)
		return
	}
	gateKey := inputPromptKey(profile, inst.ID)
	defer inputPromptGate.lock(gateKey)()
	target := inputPromptTarget(inst)
	if target == nil {
		outcome = "not_running"
		writeAPIError(w, http.StatusConflict, ErrCodeNotRunning, "session is not running"+pushAnswerElsewhere)
		return
	}
	prompt, view, err := readInputPromptLocked(target, gateKey, profile, inst.ID)
	deny, denyOK := inputPromptOption{}, false
	if view != nil {
		deny, denyOK = pushDenyOption(view)
	}
	switch {
	case err != nil:
		outcome = "read_failed"
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read the session pane"+pushAnswerElsewhere)
	case view == nil:
		outcome = "no_prompt"
		writeAPIError(w, http.StatusConflict, ErrCodeNoPrompt, "no approval prompt is showing"+pushAnswerElsewhere)
	case !view.Answerable:
		outcome = "not_answerable"
		writeAPIError(w, http.StatusConflict, ErrCodeNotAnswerable, "this prompt cannot be read in full"+pushAnswerElsewhere)
	case view.ID != ticket.promptID || !denyOK || deny.Choice != ticket.choice:
		outcome = "prompt_changed"
		writeAPIError(w, http.StatusConflict, ErrCodePromptChanged, "the prompt changed"+pushAnswerElsewhere)
	case inputPromptNow().Sub(ticket.seen) > inputPromptFreshness:
		outcome = "stale_prompt"
		writeAPIError(w, http.StatusConflict, ErrCodeStalePrompt, "this prompt was not read in the last 10 seconds"+pushAnswerElsewhere)
	case view.Answered:
		outcome = "already_answered"
		writeAPIError(w, http.StatusConflict, ErrCodeAlreadyAnswered, "an answer was already sent to this prompt"+pushAnswerElsewhere)
	default:
		outcome = sendInputPromptAnswerLocked(w, target, gateKey, prompt, ticket.choice)
	}
}
