package session

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/asheshgoplani/agent-deck/internal/remoteid"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A remote host may be compromised, so nothing it sends may drive the local
// terminal or the TUI (OSC 52 clipboard writes, screen clears, cursor moves,
// OSC 8 links, bidi reordering). The rule is parse first, then clean:
//
//   - a JSON answer is decoded unchanged, then every printable string field
//     is cleaned with termtext.CleanField by the Clean method of its type,
//     called right after the decode on every path that produces the type
//     (poll, channel push, sync, resolve, saved state, caches);
//   - an ID is checked as received (ValidRemoteSessionID) and a malformed
//     one is refused, never cleaned into a different, valid ID;
//   - plain text wrapped into an error goes through termtext.CleanLines;
//   - a pane preview goes through termtext.CleanKeepSGR (colours only).

// ValidRemoteSessionID reports whether id, exactly as the remote sent it,
// has the shape of an agent-deck or tool session ID: 1 to 128 of
// [A-Za-z0-9._:-]. Anything else (a control character, an invisible one,
// a space) is refused, not cleaned: a cleaned ID could name a different
// session on the remote. The check lives in internal/remoteid so that
// internal/triggers shares it without importing this package.
func ValidRemoteSessionID(id string) bool { return remoteid.ValidSessionID(id) }

// checkRemoteID is ValidRemoteSessionID as an error naming what was refused.
// The ID itself is quoted with %q, which escapes every control character.
func checkRemoteID(what, id string) error {
	if !ValidRemoteSessionID(id) {
		return fmt.Errorf("remote returned a malformed %s %q", what, id)
	}
	return nil
}

// checkIDs refuses a row whose ID is missing or malformed, or whose other
// IDs are malformed. The row's own ID is required: rows are keyed by it (the
// sync cache, the TUI, `remote sessions`), so rows without one would collide
// under "". The other IDs are optional: empty is fine (a field that does not
// apply, or a remote too old to send it), a non-empty one must be well formed.
func (r *RemoteSessionInfo) checkIDs() error {
	if err := checkRemoteID("session id", r.ID); err != nil {
		return err
	}
	for _, opt := range []struct{ what, id string }{
		{"parent session id", r.ParentSessionID},
		{"claude session id", r.ClaudeSessionID},
		{"codex session id", r.CodexSessionID},
	} {
		if opt.id != "" {
			if err := checkRemoteID(opt.what, opt.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// Clean makes every printable string field of a decoded remote row safe to
// print (termtext.CleanField). IDs are not touched here: see checkIDs.
func (r *RemoteSessionInfo) Clean() {
	for _, f := range []*string{
		&r.TranscriptPath, &r.Title, &r.Path, &r.Group, &r.Tool, &r.Command,
		&r.Status, &r.CreatedAt, &r.Account, &r.Substate, &r.SubstateDetail,
		&r.LastActivityAt, &r.WaitingSince, &r.ConductorName,
	} {
		*f = termtext.CleanField(*f)
	}
	// ForkedFrom is matched against row IDs (the "fork of" lookup), so it is
	// never cleaned: cleaning could turn a malformed ID into another row's
	// valid one. It is optional, so a malformed value reads as absent
	// rather than dropping the row (#3639).
	if r.ForkedFrom != "" && !ValidRemoteSessionID(string(r.ForkedFrom)) {
		r.ForkedFrom = ""
	}
	if r.Supersedes != "" && !ValidRemoteSessionID(string(r.Supersedes)) {
		r.Supersedes = ""
	}
	if r.SupersededBy != "" && !ValidRemoteSessionID(string(r.SupersededBy)) {
		r.SupersededBy = ""
	}
	if r.Viewers != nil {
		viewers := make([]tmux.Viewer, len(*r.Viewers))
		copy(viewers, *r.Viewers)
		for i := range viewers {
			viewers[i].Name = termtext.CleanField(viewers[i].Name)
			viewers[i].TTY = termtext.CleanField(viewers[i].TTY)
			viewers[i].User = termtext.CleanField(viewers[i].User)
		}
		r.Viewers = &viewers
	}
}

// SanitizeRemoteSession is the one gate a decoded remote row passes: ok is
// false (the row is dropped and remote_session_row_refused logged) when the
// row has no ID or an ID it carries is malformed; otherwise the row's text
// is cleaned in place.
func SanitizeRemoteSession(remote string, r *RemoteSessionInfo) bool {
	if err := r.checkIDs(); err != nil {
		sessionLog.Warn("remote_session_row_refused", slog.String("remote", remote), slog.String("error", err.Error()))
		return false
	}
	r.Clean()
	return true
}

// sanitizeRemoteSessions is SanitizeRemoteSession over a listing: refused
// rows are dropped, the others cleaned.
func sanitizeRemoteSessions(remote string, rows []RemoteSessionInfo) []RemoteSessionInfo {
	out := rows[:0]
	for i := range rows {
		if SanitizeRemoteSession(remote, &rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out
}

// sanitizeRemote is the gate for a record received from a remote (`inbox
// export`), which `remote drain` prints and the local inbox stores: false
// (drop the record) when an ID it carries is malformed; otherwise every
// display field is cleaned (termtext.CleanField, the record text with
// termtext.CleanText so its lines stay). Hashes and fingerprints are keys,
// not display text, and are left as sent, as is FromID (a parsed sender
// matched against local sends, never printed).
func (e *TransitionNotificationEvent) sanitizeRemote() bool {
	if !ValidRemoteSessionID(e.ChildSessionID) {
		return false
	}
	if e.TargetSessionID != "" && !ValidRemoteSessionID(e.TargetSessionID) {
		return false
	}
	cleanFields(&e.ChildTitle, &e.Profile, &e.FromStatus, &e.ToStatus, &e.Substate,
		&e.TargetKind, &e.DeliveryResult, &e.Kind, &e.DoneStatus, &e.SourceRemote,
		&e.DeadLetterReason, &e.Tier, &e.Trigger)
	e.DoneSummary = termtext.CleanText(e.DoneSummary)
	e.Text = termtext.CleanText(e.Text)
	return true
}

// sanitizeRemoteRecords drops the records sanitizeRemote refuses and cleans
// the rest.
func sanitizeRemoteRecords(remote string, records []TransitionNotificationEvent) []TransitionNotificationEvent {
	out := records[:0]
	for i := range records {
		if records[i].sanitizeRemote() {
			out = append(out, records[i])
			continue
		}
		sessionLog.Warn("remote_record_refused", slog.String("remote", remote), slog.String("reason", "malformed id"))
	}
	return out
}

// CleanRemoteText cleans a spawn-failure record a remote sent: the one-line
// fields with CleanField, the pane snapshot with CleanText (lines kept).
func (s *SpawnFailureRecord) CleanRemoteText() {
	s.Tool = termtext.CleanField(s.Tool)
	s.Command = termtext.CleanField(s.Command)
	s.Reason = termtext.CleanField(s.Reason)
	s.DyingOutput = termtext.CleanText(s.DyingOutput)
}

// cleanFields runs termtext.CleanField over every field given.
func cleanFields(fields ...*string) {
	for _, f := range fields {
		*f = termtext.CleanField(*f)
	}
}

// cleanList runs termtext.CleanField over every entry of list.
func cleanList(list []string) {
	for i := range list {
		list[i] = termtext.CleanField(list[i])
	}
}

// safeNames keeps the names that need no cleaning (termtext.Safe): a name the
// controller passes back to the remote (an account slot, an MCP, a model) is
// refused, never rewritten into another name.
func safeNames(names []string) []string {
	out := names[:0]
	for _, n := range names {
		if termtext.Safe(n) {
			out = append(out, n)
		}
	}
	return out
}

// sanitize checks the IDs of a decoded switch preview and cleans its text.
func (p *RemoteSwitchPreview) sanitize() error {
	if p.SourceSessionID != "" {
		if err := checkRemoteID("source session id", p.SourceSessionID); err != nil {
			return err
		}
	}
	cleanFields(&p.SourceTitle, &p.SourceTool, &p.SourceAccount, &p.SourceAccountStatus,
		&p.TargetHarness, &p.TargetAccount, &p.TargetAccountStatus, &p.Capability, &p.Execution)
	cleanList(p.Inclusions)
	cleanList(p.Exclusions)
	cleanList(p.Warnings)
	if p.Refusal != nil {
		cleanFields(&p.Refusal.Code, &p.Refusal.Message)
	}
	return nil
}

// sanitize checks the IDs of a decoded switch result and cleans its text.
func (r *RemoteSwitchResult) sanitize() error {
	for _, opt := range []struct{ what, id string }{
		{"target id", r.TargetID}, {"session id", r.ID}, {"superseding session id", r.SourceSupersededBy},
	} {
		if opt.id != "" {
			if err := checkRemoteID(opt.what, opt.id); err != nil {
				return err
			}
		}
	}
	cleanFields(&r.Status, &r.Error, &r.Code, &r.OperationID, &r.MissingContract, &r.Title,
		&r.OldTool, &r.NewTool, &r.OldAccount, &r.NewAccount, &r.Continuity)
	cleanList(r.LossDisclosure)
	return nil
}

// sanitize drops catalog entries that cannot be offered safely (names with
// controls, conductors with malformed IDs) and cleans conductor titles.
func (c *RemoteCreationCatalog) sanitize() {
	c.Accounts = safeNames(c.Accounts)
	c.MCPs = safeNames(c.MCPs)
	if !termtext.Safe(c.DefaultTool) {
		c.DefaultTool = ""
	}
	if !termtext.Safe(c.KimiPermissionMode) {
		c.KimiPermissionMode = ""
	}
	tools := c.Tools[:0]
	for _, t := range c.Tools {
		if !termtext.Safe(t.Name) || !termtext.Safe(t.Kind) {
			continue
		}
		t.Models = safeNames(t.Models)
		t.ReasoningEfforts = safeNames(t.ReasoningEfforts)
		if !termtext.Safe(t.DefaultModel) {
			t.DefaultModel = ""
		}
		for model, efforts := range t.ModelEfforts {
			if !termtext.Safe(model) {
				delete(t.ModelEfforts, model)
				continue
			}
			t.ModelEfforts[model] = safeNames(efforts)
		}
		tools = append(tools, t)
	}
	c.Tools = tools
	conductors := c.Conductors[:0]
	for _, cd := range c.Conductors {
		if !ValidRemoteSessionID(cd.ID) {
			continue
		}
		cd.Title = termtext.CleanField(cd.Title)
		conductors = append(conductors, cd)
	}
	c.Conductors = conductors
}

// LenientString is a string field a remote may send malformed without
// failing the whole reply: any JSON value other than a string (a number,
// object, array, bool or null) decodes to "". It encodes as a plain string.
type LenientString string

// UnmarshalJSON reads a JSON string; anything else is "".
func (s *LenientString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) != nil {
		v = ""
	}
	*s = LenientString(v)
	return nil
}
