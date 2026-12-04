package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Error codes of the input-prompt routes. None of them sent a key, except
// ErrCodeAnswerUnconfirmed. ErrCodeUnsupported is about the session's tool,
// ErrCodeUnsupportedSession about this one session (SSH).
const (
	ErrCodeUnsupported        = "UNSUPPORTED"
	ErrCodeUnsupportedSession = "UNSUPPORTED_SESSION"
	ErrCodeNotAnswerable      = "NOT_ANSWERABLE"
	ErrCodeNotSent            = "NOT_SENT"
	ErrCodeNotRunning         = "NOT_RUNNING"
	ErrCodeNoPrompt           = "NO_PROMPT"
	ErrCodePromptChanged      = "PROMPT_CHANGED"
	ErrCodeAlreadyAnswered    = "ALREADY_ANSWERED"
	ErrCodeAnswerUnconfirmed  = "ANSWER_UNCONFIRMED"
	// ErrCodeStalePrompt: the prompt id was not returned by a GET in the
	// last inputPromptFreshness. Nothing was sent; read the prompt again.
	ErrCodeStalePrompt = "STALE_PROMPT"
)

// inputPromptFreshness is how recently a GET must have returned a prompt id
// for a POST to answer it. The card polls every 2.5 s while visible, so a
// normal tap is always well inside it. A card left open while nothing reads
// the pane goes stale, so it cannot answer a byte-identical request that
// Codex asked again after the one it shows had cleared.
const inputPromptFreshness = 10 * time.Second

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
	inputPromptLog    = logging.ForComponent(logging.CompWeb)
	inputPromptNow    = time.Now
)

// inputPromptGate serializes reading and answering prompts per profile and
// session, so two taps cannot answer two queued prompts of one session while
// other sessions stay free. seen numbers the occurrences of a prompt per
// session (see observe). unconfirmed holds, per session and per request
// fingerprint, every answer whose key may have reached the pane without the
// prompt being seen to clear. Such a request is never answered again until
// two reads in a row show no prompt, or an answer to that same request is
// confirmed. At most inputPromptMaxUnconfirmed markers are kept per session,
// the oldest dropped first. locks, seen and served keep an entry for every session
// read or answered since the process started, deleted sessions included, so
// they are bounded by the sessions one server process has served.
var inputPromptGate inputPromptSessions

// inputPromptNonce keeps prompt ids from one server process out of the next,
// whose occurrence counters start again.
var inputPromptNonce = rand.Text()

// inputPromptMaxUnconfirmed caps the unconfirmed markers of one session. Each
// marker is a request whose answer may have landed and that is still waiting
// for two clear reads, so a session rarely holds more than one or two. 64
// leaves room far beyond that while keeping the map small.
const inputPromptMaxUnconfirmed = 64

type inputPromptSessions struct {
	mu          sync.Mutex
	locks       map[string]*sync.Mutex
	seen        map[string]inputPromptOccurrence
	unconfirmed map[string]map[string]*inputPromptUnconfirmed
	marked      uint64
	// served holds, per session, the last prompt id a GET returned and when.
	served map[string]inputPromptServed
}

type inputPromptServed struct {
	id string
	at time.Time
}

// serve records that a GET returned prompt id for the session at now.
func (g *inputPromptSessions) serve(key, id string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.served == nil {
		g.served = make(map[string]inputPromptServed)
	}
	g.served[key] = inputPromptServed{id: id, at: now}
}

// fresh reports whether the last GET of the session returned id no more than
// inputPromptFreshness before now.
func (g *inputPromptSessions) fresh(key, id string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	served, ok := g.served[key]
	return ok && served.id == id && now.Sub(served.at) <= inputPromptFreshness
}

type inputPromptOccurrence struct {
	fingerprint string
	number      uint64
}

type inputPromptUnconfirmed struct {
	misses int
	order  uint64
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

// observe records a read of the pane that showed the prompt fingerprint. It
// returns the occurrence number of that prompt and whether an unconfirmed
// answer was already sent to its request (requestKey, send's
// CodexApprovalPrompt.RequestKey: the same request shifted or rewrapped on
// screen keeps it, as the verify loop sees it). A read that shows no prompt (observeNone),
// or another prompt, ends the occurrence, so the same text read again later
// is a new occurrence with a new number. A prompt cleared and asked again
// between two reads keeps its number.
func (g *inputPromptSessions) observe(key, fingerprint, requestKey string) (uint64, bool) {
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

	markers := g.unconfirmed[key]
	for _, marker := range markers {
		marker.misses = 0
	}
	return last.number, requestKey != "" && markers[requestKey] != nil
}

// observeNone records a read that showed no prompt and ends the current
// occurrence. Unconfirmed markers are dropped only after two clear reads in a
// row (no part of an overlay on screen, Codex's composer back, as
// send.ReadCodexApprovalPrompt reports). A read that shows any part of an
// overlay, or no composer, is not a miss and restarts the count.
func (g *inputPromptSessions) observeNone(key string, clearRead bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.retireLocked(key)
	markers := g.unconfirmed[key]
	for fp, marker := range markers {
		if !clearRead {
			marker.misses = 0
		} else if marker.misses++; marker.misses >= 2 {
			delete(markers, fp)
		}
	}
	if len(markers) == 0 {
		delete(g.unconfirmed, key)
	}
}

// markUnconfirmed records an answer to the request requestKey whose key may
// have reached the pane.
func (g *inputPromptSessions) markUnconfirmed(key, requestKey string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unconfirmed == nil {
		g.unconfirmed = make(map[string]map[string]*inputPromptUnconfirmed)
	}
	markers := g.unconfirmed[key]
	if markers == nil {
		markers = make(map[string]*inputPromptUnconfirmed)
		g.unconfirmed[key] = markers
	}
	g.marked++
	markers[requestKey] = &inputPromptUnconfirmed{order: g.marked}
	for len(markers) > inputPromptMaxUnconfirmed {
		oldest := ""
		for fp, marker := range markers {
			if oldest == "" || marker.order < markers[oldest].order {
				oldest = fp
			}
		}
		delete(markers, oldest)
	}
}

// answered records an answer to the request requestKey whose prompt was seen
// to clear: that request's unconfirmed marker goes (another one's stays) and
// the same text asked again is a new occurrence.
func (g *inputPromptSessions) answered(key, requestKey string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if markers := g.unconfirmed[key]; markers != nil {
		delete(markers, requestKey)
		if len(markers) == 0 {
			delete(g.unconfirmed, key)
		}
	}
	g.retireLocked(key)
}

// retire ends the current occurrence, so its id never answers the same text
// read again. The unconfirmed marker is left alone.
func (g *inputPromptSessions) retire(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.retireLocked(key)
}

func (g *inputPromptSessions) retireLocked(key string) {
	if last, ok := g.seen[key]; ok {
		last.fingerprint = ""
		g.seen[key] = last
	}
}

type inputPromptOption struct {
	Choice string `json:"choice"`
	Label  string `json:"label"`
}

type inputPrompt struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Answerable is false when the whole request could not be read: no
	// question, no options, answer it in the terminal.
	Answerable bool                `json:"answerable"`
	Question   string              `json:"question"`
	Options    []inputPromptOption `json:"options"`
	Answered   bool                `json:"answered,omitempty"`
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
	if !session.IsCodexCompatible(inst.Tool) {
		writeAPIError(w, http.StatusConflict, ErrCodeUnsupported, "input prompts are supported for Codex sessions only")
		return
	}
	if inst.IsSSH() {
		writeAPIError(w, http.StatusConflict, ErrCodeUnsupportedSession, "input prompts are supported for local sessions only")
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

	prompt, view, err := readInputPromptLocked(target, gateKey, profile, inst.ID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read the session pane")
		return
	}
	if prompt == nil {
		if choosing {
			writeAPIError(w, http.StatusConflict, ErrCodeNoPrompt, "no approval prompt is showing, nothing was sent")
			return
		}
		writeJSON(w, http.StatusOK, inputPromptResponse{CanAnswer: canAnswer})
		return
	}
	if !choosing {
		inputPromptGate.serve(gateKey, view.ID, inputPromptNow())
		writeJSON(w, http.StatusOK, inputPromptResponse{Prompt: view, CanAnswer: canAnswer})
		return
	}

	// One log line per answer that reached a prompt. No request text.
	outcome := ""
	defer func() {
		option, _ := strconv.Atoi(req.Choice)
		inputPromptLog.Info("input_prompt_answer",
			slog.String("session_id", inst.ID),
			slog.Int("option", option),
			slog.String("outcome", outcome),
			slog.String("prompt_id", view.ID[:8]))
	}()
	if !view.Answerable {
		outcome = "not_answerable"
		writeAPIError(w, http.StatusConflict, ErrCodeNotAnswerable, "this prompt cannot be read in full, answer it in the terminal; nothing was sent")
		return
	}
	if req.PromptID != view.ID {
		outcome = "prompt_changed"
		writeAPIError(w, http.StatusConflict, ErrCodePromptChanged, "the prompt changed, nothing was sent")
		return
	}
	if !inputPromptGate.fresh(gateKey, view.ID, inputPromptNow()) {
		outcome = "stale_prompt"
		writeAPIError(w, http.StatusConflict, ErrCodeStalePrompt, "this prompt was not read in the last 10 seconds, nothing was sent; read it again")
		return
	}
	if view.Answered {
		outcome = "already_answered"
		writeAPIError(w, http.StatusConflict, ErrCodeAlreadyAnswered, "an answer was already sent to this prompt, nothing was sent again")
		return
	}
	valid := false
	for _, option := range view.Options {
		valid = valid || option.Choice == req.Choice
	}
	if !valid {
		outcome = "invalid_choice"
		writeAPIError(w, http.StatusBadRequest, ErrCodeBadRequest, "choice is not a displayed option")
		return
	}

	outcome = sendInputPromptAnswerLocked(w, target, gateKey, prompt, req.Choice)
}

// readInputPromptLocked reads the pane once, under the session's gate lock,
// and records the read (observe, or observeNone when no prompt shows). It
// returns nil, nil when no prompt shows.
func readInputPromptLocked(target send.CodexApprovalTarget, gateKey, profile, id string) (*send.CodexApprovalPrompt, *inputPrompt, error) {
	prompt, clearRead, err := send.ReadCodexApprovalPrompt(target)
	if err != nil {
		return nil, nil, err
	}
	if prompt == nil {
		inputPromptGate.observeNone(gateKey, clearRead)
		return nil, nil, nil
	}
	occurrence, answered := inputPromptGate.observe(gateKey, prompt.Fingerprint, prompt.RequestKey)
	view := &inputPrompt{
		ID:         inputPromptID(profile, id, prompt.Fingerprint, occurrence),
		Kind:       "codex_approval",
		Answerable: prompt.Answerable,
		Question:   prompt.Question,
		Options:    make([]inputPromptOption, 0, len(prompt.Options)),
		Answered:   answered,
	}
	for _, option := range prompt.Options {
		view.Options = append(view.Options, inputPromptOption{Choice: strconv.Itoa(option.Number), Label: option.Label})
	}
	return prompt, view, nil
}

// sendInputPromptAnswerLocked answers prompt, read under the gate lock and
// checked by the caller, with choice through send.ApproveCodexPrompt and
// writes the response. It returns the outcome for the audit log line.
func sendInputPromptAnswerLocked(w http.ResponseWriter, target send.CodexApprovalTarget, gateKey string, prompt *send.CodexApprovalPrompt, choice string) (outcome string) {
	opts := inputPromptVerify
	opts.ExpectedFingerprint = prompt.Fingerprint
	result, err := send.ApproveCodexPrompt(target, choice, opts)
	switch {
	case errors.Is(err, send.ErrCodexApprovalPromptChanged):
		// The reads before the key saw no prompt or another one: this id is done.
		inputPromptGate.retire(gateKey)
		outcome = "prompt_changed"
		writeAPIError(w, http.StatusConflict, ErrCodePromptChanged, "the prompt changed, nothing was sent")
		return
	case errors.Is(err, send.ErrNoCodexApprovalPrompt):
		inputPromptGate.retire(gateKey)
		outcome = "no_prompt"
		writeAPIError(w, http.StatusConflict, ErrCodeNoPrompt, "no approval prompt is showing, nothing was sent")
		return
	case err != nil && !result.KeyAttempted:
		outcome = "failed_nothing_sent"
		writeAPIError(w, http.StatusInternalServerError, ErrCodeNotSent, "failed to answer the prompt, nothing was sent")
		return
	case err != nil:
		// The key may have reached the pane: never answer this prompt again.
		inputPromptGate.markUnconfirmed(gateKey, prompt.RequestKey)
		if result.KeySent {
			outcome = "unconfirmed"
			writeAPIError(w, http.StatusConflict, ErrCodeAnswerUnconfirmed, "the answer was sent, but the prompt was not seen to clear; it will not be sent again")
			return
		}
		outcome = "failed_maybe_sent"
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to answer the prompt; it will not be sent again")
		return
	}
	inputPromptGate.answered(gateKey, prompt.RequestKey)
	outcome = "answered"
	if result.NextPromptSeen {
		outcome = "next_prompt"
	}
	writeJSON(w, http.StatusOK, inputPromptChoiceResponse{Outcome: outcome, OptionNumber: result.OptionNumber, OptionLabel: result.OptionLabel})
	return outcome
}
