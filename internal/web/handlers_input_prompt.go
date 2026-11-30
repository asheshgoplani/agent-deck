package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Error codes of the input-prompt routes. None of them sent a key, except
// ErrCodeAnswerUnconfirmed.
const (
	ErrCodeUnsupported       = "UNSUPPORTED"
	ErrCodeNotRunning        = "NOT_RUNNING"
	ErrCodeNoPrompt          = "NO_PROMPT"
	ErrCodePromptChanged     = "PROMPT_CHANGED"
	ErrCodeAlreadyAnswered   = "ALREADY_ANSWERED"
	ErrCodeAnswerUnconfirmed = "ANSWER_UNCONFIRMED"
)

// Test seams: tests never need a live tmux pane or wait the real verify time.
var (
	inputPromptTarget = func(inst *session.Instance) send.CodexApprovalTarget {
		if !inst.Exists() {
			return nil
		}
		if ts := inst.GetTmuxSession(); ts != nil {
			return ts
		}
		return nil
	}
	inputPromptVerify = send.CodexApprovalOptions{VerifyTimeout: 5 * time.Second}
)

// inputPromptGate serializes reading and answering prompts per profile and
// session, so two taps cannot answer two queued prompts of one session while
// other sessions stay free. unconfirmed holds, per session, the prompt id of
// an answer whose key may have reached the pane without the prompt being seen
// to clear. That prompt is never answered again. seen numbers the occurrences
// of a prompt per session (see observe).
var inputPromptGate inputPromptSessions

// inputPromptNonce keeps prompt ids from one server process out of the next,
// whose occurrence counters start again.
var inputPromptNonce = rand.Text()

type inputPromptSessions struct {
	mu          sync.Mutex
	locks       map[string]*sync.Mutex
	unconfirmed map[string]string
	seen        map[string]inputPromptOccurrence
}

type inputPromptOccurrence struct {
	fingerprint string
	number      uint64
}

// observe records what one read of the pane showed ("" for no prompt) and
// returns the occurrence number of that prompt. A read that shows no prompt,
// or another prompt, ends the occurrence, so the same text read again later
// is a new occurrence with a new number. A prompt cleared and asked again
// between two reads keeps its number.
func (g *inputPromptSessions) observe(key, fingerprint string) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen == nil {
		g.seen = make(map[string]inputPromptOccurrence)
	}
	last := g.seen[key]
	if fingerprint != "" && fingerprint != last.fingerprint {
		last.number++
	}
	last.fingerprint = fingerprint
	g.seen[key] = last
	return last.number
}

func inputPromptKey(profile, id string) string {
	return profile + "\x00" + id
}

// lock takes the session's lock and returns its unlock.
func (g *inputPromptSessions) lock(key string) func() {
	g.mu.Lock()
	if g.locks == nil {
		g.locks = make(map[string]*sync.Mutex)
	}
	l := g.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		g.locks[key] = l
	}
	g.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (g *inputPromptSessions) unconfirmedID(key string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.unconfirmed[key]
}

func (g *inputPromptSessions) setUnconfirmed(key, promptID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if promptID == "" {
		delete(g.unconfirmed, key)
		return
	}
	if g.unconfirmed == nil {
		g.unconfirmed = make(map[string]string)
	}
	g.unconfirmed[key] = promptID
}

type inputPromptOption struct {
	Choice string `json:"choice"`
	Label  string `json:"label"`
}

type inputPrompt struct {
	ID       string              `json:"id"`
	Kind     string              `json:"kind"`
	Question string              `json:"question"`
	Options  []inputPromptOption `json:"options"`
	Answered bool                `json:"answered,omitempty"`
}

// CanAnswer is false when the server would refuse an answer: web mutations
// off or --read-only.
type inputPromptResponse struct {
	Prompt    *inputPrompt `json:"prompt"`
	CanAnswer bool         `json:"can_answer"`
}

type inputPromptChoiceResponse struct {
	Outcome      string `json:"outcome"`
	OptionNumber int    `json:"option_number"`
	OptionLabel  string `json:"option_label"`
}

// inputPromptID ties a prompt id to the profile, the session, the text on
// screen and its occurrence, so an id from one prompt never answers another,
// nor a later prompt with the same text.
func inputPromptID(profile, id, fingerprint string, occurrence uint64) string {
	data, _ := json.Marshal([]string{inputPromptNonce, profile, id, fingerprint, strconv.FormatUint(occurrence, 10)})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// loadInputPromptSession loads a session of the server's profile and returns
// the profile storage actually opened (AGENTS.md rule 2).
func (s *Server) loadInputPromptSession(id string) (*session.Instance, string, error) {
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
		profile = session.GetEffectiveProfile(s.cfg.Profile)
	}
	for _, inst := range instances {
		if inst != nil && inst.ID == id {
			return inst, profile, nil
		}
	}
	return nil, "", ErrSessionNotFound
}

// handleSessionInputPrompt serves GET /api/sessions/{id}/input-prompt (read
// only, never sends a key) and POST /api/sessions/{id}/input-prompt/choice
// (answers through send.ApproveCodexPrompt, the path of `session approve`).
func (s *Server) handleSessionInputPrompt(w http.ResponseWriter, r *http.Request, id string, choosing bool) {
	method := http.MethodGet
	if choosing {
		method = http.MethodPost
	}
	if r.Method != method {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		PromptID string `json:"prompt_id"`
		Choice   string `json:"choice"`
	}
	if choosing {
		if s.cfg.ReadOnly {
			writeAPIError(w, http.StatusForbidden, ErrCodeReadOnly, "the server is read-only")
			return
		}
		if !s.checkMutationsAllowed(w) || !s.checkMutationRateLimit(w) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PromptID == "" || req.Choice == "" {
			writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "prompt_id and choice are required")
			return
		}
	}

	inst, profile, err := s.loadInputPromptSession(id)
	if errors.Is(err, ErrSessionNotFound) {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "session not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to load session data")
		return
	}
	if !session.IsCodexCompatible(inst.Tool) || inst.IsSSH() {
		writeAPIError(w, http.StatusConflict, ErrCodeUnsupported, "input prompts are supported for local Codex sessions only")
		return
	}
	gateKey := inputPromptKey(profile, inst.ID)
	defer inputPromptGate.lock(gateKey)()
	canAnswer := s.cfg.WebMutations && !s.cfg.ReadOnly
	target := inputPromptTarget(inst)
	if target == nil {
		if choosing {
			writeAPIError(w, http.StatusConflict, ErrCodeNotRunning, "session is not running")
			return
		}
		writeJSON(w, http.StatusOK, inputPromptResponse{CanAnswer: canAnswer})
		return
	}

	prompt, err := send.InspectCodexApprovalPrompt(target)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read the session pane")
		return
	}
	if prompt == nil {
		inputPromptGate.observe(gateKey, "")
		inputPromptGate.setUnconfirmed(gateKey, "")
		if choosing {
			writeAPIError(w, http.StatusConflict, ErrCodeNoPrompt, "no approval prompt is showing, nothing was sent")
			return
		}
		writeJSON(w, http.StatusOK, inputPromptResponse{CanAnswer: canAnswer})
		return
	}

	view := &inputPrompt{
		ID:       inputPromptID(profile, inst.ID, prompt.Fingerprint, inputPromptGate.observe(gateKey, prompt.Fingerprint)),
		Kind:     "codex_approval",
		Question: prompt.Question,
		Options:  make([]inputPromptOption, 0, len(prompt.Options)),
	}
	view.Answered = inputPromptGate.unconfirmedID(gateKey) == view.ID
	for _, option := range prompt.Options {
		view.Options = append(view.Options, inputPromptOption{Choice: strconv.Itoa(option.Number), Label: option.Label})
	}
	if !choosing {
		writeJSON(w, http.StatusOK, inputPromptResponse{Prompt: view, CanAnswer: canAnswer})
		return
	}

	if req.PromptID != view.ID {
		writeAPIError(w, http.StatusConflict, ErrCodePromptChanged, "the prompt changed, nothing was sent")
		return
	}
	if view.Answered {
		writeAPIError(w, http.StatusConflict, ErrCodeAlreadyAnswered, "an answer was already sent to this prompt, nothing was sent again")
		return
	}
	valid := false
	for _, option := range view.Options {
		valid = valid || option.Choice == req.Choice
	}
	if !valid {
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "choice is not a displayed option")
		return
	}

	opts := inputPromptVerify
	opts.ExpectedFingerprint = prompt.Fingerprint
	result, err := send.ApproveCodexPrompt(target, req.Choice, opts)
	switch {
	case errors.Is(err, send.ErrCodexApprovalPromptChanged):
		writeAPIError(w, http.StatusConflict, ErrCodePromptChanged, "the prompt changed, nothing was sent")
		return
	case errors.Is(err, send.ErrNoCodexApprovalPrompt):
		writeAPIError(w, http.StatusConflict, ErrCodeNoPrompt, "no approval prompt is showing, nothing was sent")
		return
	case err != nil && !result.KeyAttempted:
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to answer the prompt, nothing was sent")
		return
	case err != nil:
		// The key may have reached the pane: never answer this prompt again.
		inputPromptGate.setUnconfirmed(gateKey, view.ID)
		if result.KeySent {
			writeAPIError(w, http.StatusConflict, ErrCodeAnswerUnconfirmed, "the answer was sent, but the prompt was not seen to clear; it will not be sent again")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to answer the prompt; it will not be sent again")
		return
	}
	// The prompt was seen to clear: the same text asked again is a new occurrence.
	inputPromptGate.observe(gateKey, "")
	inputPromptGate.setUnconfirmed(gateKey, "")
	outcome := "answered"
	if result.NextPromptSeen {
		outcome = "next_prompt"
	}
	writeJSON(w, http.StatusOK, inputPromptChoiceResponse{Outcome: outcome, OptionNumber: result.OptionNumber, OptionLabel: result.OptionLabel})
}
