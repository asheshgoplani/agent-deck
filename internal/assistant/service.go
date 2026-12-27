package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var assistantLog = logging.ForComponent(logging.CompWeb)

// Error codes a call can fail with.
const (
	CodeUnauthorized = "unauthorized"
	CodeScopeMissing = "scope_missing"
	CodeRateLimited  = "rate_limited"
	CodeInvalid      = "invalid_arguments"
	CodeUnknownTool  = "unknown_tool"
	CodeReadOnly     = "read_only"
	CodeFailed       = "command_failed"
)

// Transports, as written to the audit log.
const (
	TransportStdio = "mcp-stdio"
	TransportHTTP  = "mcp-http"
	TransportAPI   = "http-api"
)

// CallError is a refused or failed call.
type CallError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Hint tells the assistant what to tell its user (for scope_missing:
	// the exact command that grants the scope).
	Hint string `json:"hint,omitempty"`
}

func (e *CallError) Error() string {
	if e.Hint != "" {
		return e.Message + ". " + e.Hint
	}
	return e.Message
}

// Result is a finished call: Data (JSON-encodable) or Text, or Err.
type Result struct {
	Data any
	Text string
	Err  *CallError
}

// Service checks, limits, audits and runs assistant tool calls. It is
// shared by the stdio MCP server, the HTTP MCP endpoint and the JSON API.
type Service struct {
	grok   *GrokPolicy // only the dedicated OAuth listener
	Store  *Store
	Exec   Executor
	Limits Limits
	// ReadOnly refuses every write tool (send, approve, launch), whatever
	// the token's scopes. The web server sets it for --read-only and for
	// [web].mutations_enabled = false.
	ReadOnly bool
	// Version is reported in MCP initialize.
	Version string
	// RefuseNoOwnerAuth refuses tokens whose record has NoOwnerAuth set
	// (Record.RefusedUnderOwnerToken). The web server sets it when it runs
	// with an owner token, so a token minted during an earlier no-token run
	// stops working there until it is re-issued. A legacy token without
	// provenance (Record.NeedsReissue) is still accepted, with one warning
	// per token through OnLegacyToken.
	RefuseNoOwnerAuth bool
	// OnLegacyToken is called once per token name and Service when a
	// legacy token is accepted under RefuseNoOwnerAuth. nil logs a warning.
	OnLegacyToken func(Record)

	limiter *rateLimiter
	audit   *auditLog
	now     func() time.Time

	// limitedMu guards limited: per token name, the open window of
	// rate-limited refusals (see auditRateLimited).
	limitedMu sync.Mutex
	limited   map[string]*limitedWindow

	// legacyWarned holds the names of legacy tokens already warned about.
	legacyWarned sync.Map
}

// limitedWindow is one minute of rate-limited refusals for a token: the
// first is logged, the rest are only counted.
type limitedWindow struct {
	start      time.Time
	suppressed int
}

// rateLimitedAuditWindow is how long rate-limited refusals of one token
// share a single audit line.
const rateLimitedAuditWindow = time.Minute

// NewService builds a Service over store with DefaultLimits.
func NewService(store *Store, exec Executor, version string) *Service {
	return NewServiceWithLimits(store, exec, version, DefaultLimits)
}

// NewServiceWithLimits is NewService with explicit rate limits.
func NewServiceWithLimits(store *Store, exec Executor, version string, limits Limits) *Service {
	return &Service{
		Store:   store,
		Exec:    exec,
		Limits:  limits,
		Version: version,
		limiter: newRateLimiter(limits),
		limited: map[string]*limitedWindow{},
		audit:   &auditLog{path: store.AuditPath()},
		now:     time.Now,
	}
}

// Authenticate maps a raw token to its record.
func (s *Service) Authenticate(token string) (Record, error) {
	rec, err := s.Store.Authenticate(token)
	if err == nil && s.RefuseNoOwnerAuth {
		if rec.RefusedUnderOwnerToken() {
			return Record{}, ErrUnknownToken
		}
		if rec.NeedsReissue() {
			s.warnLegacyOnce(rec)
		}
	}
	return rec, err
}

// warnLegacyOnce reports an accepted legacy token the first time it is used.
func (s *Service) warnLegacyOnce(rec Record) {
	if _, seen := s.legacyWarned.LoadOrStore(rec.Name, struct{}{}); seen {
		return
	}
	if s.OnLegacyToken != nil {
		s.OnLegacyToken(rec)
		return
	}
	assistantLog.Warn("assistant_legacy_token_accepted",
		slog.String("name", rec.Name),
		slog.String("reissue", ReissueCommand(rec)),
		slog.String("note", "token from an older release without provenance; accepted for now, re-issue this token before a later release refuses it"))
}

// RaiseScopeCommand is the command that re-issues name's token with scopes
// plus want. Running it rotates the token.
func RaiseScopeCommand(rec Record, want Scope) string {
	return reissueCommand(rec, withScope(rec.Scopes, want))
}

// ReissueCommand is the command that re-issues (rotates) name's token with
// its current scopes, recording where it was minted.
func ReissueCommand(rec Record) string {
	return reissueCommand(rec, rec.Scopes)
}

func reissueCommand(rec Record, scopes []Scope) string {
	cmd := deckCommand(rec.Profile)
	kind := rec.Assistant
	if kind == "" {
		kind = rec.Name
	}
	cmd += " connect " + shellescape.Quote(kind)
	if rec.Name != kind {
		cmd += " --name " + shellescape.Quote(rec.Name)
	}
	return cmd + " --scopes " + ScopeList(scopes)
}

// Call runs one tool for rec over transport. Every call, allowed or not,
// writes one audit line (never a message body).
func (s *Service) Call(ctx context.Context, rec Record, name string, rawArgs json.RawMessage, transport string) Result {
	entry := AuditEntry{TS: s.now().UTC(), Name: rec.Name, Tool: name, Transport: transport}
	deny := func(code, msg, hint string) Result {
		entry.Allowed, entry.Reason = false, code
		s.writeAudit(entry)
		return Result{Err: &CallError{Code: code, Message: msg, Hint: hint}}
	}

	tool, ok := s.lookupTool(name)
	// Every call, refused or not, spends from the token's budget first, so
	// a token cannot flood the audit log with unknown-tool, bad-argument or
	// scope-missing calls.
	if !s.limiter.allow(rec.Name, ok && tool.Write) {
		limit := s.Limits.ReadPerMinute
		if ok && tool.Write {
			limit = s.Limits.WritePerMinute
		}
		entry.Allowed, entry.Reason = false, CodeRateLimited
		s.auditRateLimited(entry)
		return Result{Err: &CallError{Code: CodeRateLimited, Message: fmt.Sprintf("rate limit reached (%d calls per minute); wait and retry", limit)}}
	}
	if !ok {
		return deny(CodeUnknownTool, fmt.Sprintf("unknown tool %q", name), "")
	}
	args, err := decodeArgs(rawArgs)
	if err != nil {
		return deny(CodeInvalid, err.Error(), "")
	}
	if ref, _ := args.str("session"); ref != "" {
		entry.Session = clip(ref, 256)
	} else if title, _ := args.str("title"); title != "" && tool.Name == ToolLaunchSession {
		entry.Session = clip(title, 256)
	}
	if s.grok != nil && !grokAllows(tool, rec) {
		return deny(CodeScopeMissing, "not granted to Grok Bot", "Ask the owner to handle this locally.")
	}
	if tool.Scope != "" && !HasScope(rec.Scopes, tool.Scope) {
		return deny(CodeScopeMissing,
			fmt.Sprintf("scope %q missing: this connection (%s) has %s", tool.Scope, rec.Name, ScopeList(rec.Scopes)),
			"Do not work around this. Tell the user they can grant it by running: "+RaiseScopeCommand(rec, tool.Scope))
	}
	if tool.Write && s.ReadOnly {
		return deny(CodeReadOnly, "this agent-deck server is read-only; "+tool.Name+" is disabled", "")
	}

	// After the scope and read-only checks, so a refused call reports why
	// it is refused rather than a stray argument.
	if s.grok != nil && tool.Write {
		if args["instance"] != s.grok.instance() {
			return deny(CodeInvalid, "wrong or missing instance; check whoami", "")
		}
		delete(args, "instance")
	}
	if err := args.onlyKnown(tool); err != nil {
		return deny(CodeInvalid, err.Error(), "")
	}

	if s.grok != nil {
		var err error
		ctx, err = s.grok.guard(ctx, tool, args)
		if err != nil {
			return deny(CodeInvalid, err.Error(), "Escalate to the owner; do not try to bypass this refusal.")
		}
	}
	data, ref, err := s.runTool(ctx, rec, tool, args)
	if err != nil {
		var inv invalidArgs
		if errors.As(err, &inv) {
			return deny(CodeInvalid, err.Error(), "")
		}
		entry.Allowed, entry.Reason = true, CodeFailed
		s.writeAudit(entry)
		return Result{Err: &CallError{Code: CodeFailed, Message: err.Error()}}
	}
	entry.Allowed = true
	s.writeAudit(entry)
	if s.grok != nil {
		m, ok := data.(map[string]any)
		if !ok {
			m = map[string]any{"result": data}
		}
		m["instance"] = s.grok.instance()
		m["profile"] = rec.Profile
		if s.grok.Routine && tool.Write {
			if tool.Name == ToolLaunchSession {
				// runTool returns the requested title for launches. Only the
				// CLI receipt identifies the session it actually created.
				ref, _ = m["session_id"].(string)
			}
			state := NewGrokState(s.Store, s.grok.Profile)
			if err := state.markManaged(rec.CreatedAt, ref, entry.TS); err != nil {
				// The command already succeeded. Never invite a duplicate send.
				assistantLog.Warn("grok_routine_enrollment_failed", "error", err)
				m["notification_warning"] = "Could not enable Grok Routine notifications. Do not repeat the action."
			}
		}
		if tool.Name == ToolWhoami {
			var names []string
			for _, t := range s.grok.tools(rec) {
				names = append(names, t.Name)
			}
			m["tools"] = names
			if HasScope(rec.Scopes, ScopeSend) || HasScope(rec.Scopes, ScopeLaunch) {
				m["agents"], m["projects"] = s.grok.Agents, s.grok.Projects
				m["all_projects"] = s.grok.AllProjects
			}
		}
		return Result{Data: m}
	}
	if text, ok := data.(string); ok {
		return Result{Text: text}
	}
	return Result{Data: data}
}

// auditRateLimited logs a rate-limited refusal without letting a token
// that keeps calling grow the audit log by one line per call: the first
// refusal of each window is written (carrying how many the previous window
// did not log), later ones in the window are only counted. The map holds
// one entry per token name, so it is bounded by the store.
func (s *Service) auditRateLimited(e AuditEntry) {
	s.limitedMu.Lock()
	if s.limited == nil {
		s.limited = map[string]*limitedWindow{}
	}
	w := s.limited[e.Name]
	if w != nil && e.TS.Sub(w.start) < rateLimitedAuditWindow {
		w.suppressed++
		s.limitedMu.Unlock()
		return
	}
	if w != nil {
		e.Suppressed = w.suppressed
	}
	s.limited[e.Name] = &limitedWindow{start: e.TS}
	s.limitedMu.Unlock()
	s.writeAudit(e)
}

// flushRateLimited writes the count of refusals not yet logged for name,
// before another audit line for that token, and closes its window.
func (s *Service) flushRateLimited(name string, ts time.Time) {
	s.limitedMu.Lock()
	w := s.limited[name]
	delete(s.limited, name)
	s.limitedMu.Unlock()
	if w == nil || w.suppressed == 0 {
		return
	}
	s.writeAuditLine(AuditEntry{TS: ts, Name: name, Allowed: false, Reason: CodeRateLimited, Suppressed: w.suppressed})
}

func (s *Service) writeAudit(e AuditEntry) {
	if e.Reason != CodeRateLimited {
		s.flushRateLimited(e.Name, e.TS)
	}
	s.writeAuditLine(e)
}

func (s *Service) writeAuditLine(e AuditEntry) {
	if err := s.audit.write(e); err != nil {
		assistantLog.Warn("assistant_audit_write_failed", slog.String("error", err.Error()))
	}
}

// ResultText renders a result as the text an assistant reads.
func ResultText(r Result) string {
	if r.Err != nil {
		return r.Err.Error()
	}
	if r.Data == nil {
		return r.Text
	}
	b, err := json.MarshalIndent(r.Data, "", "  ")
	if err != nil {
		return fmt.Sprint(r.Data)
	}
	return string(b)
}
