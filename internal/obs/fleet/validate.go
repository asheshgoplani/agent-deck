package fleet

import (
	"errors"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/coverage"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Reasons a snapshot (or a fleet file, or the local box) is rejected. They
// are a fixed set: a rejection never echoes what the file held.
const (
	ReasonNotJSON          = "not_json"
	ReasonBadSchema        = "bad_schema"
	ReasonBadBox           = "bad_box"
	ReasonMissingTakenAt   = "missing_taken_at"
	ReasonInvalidField     = "invalid_field"
	ReasonTooLarge         = "too_large"
	ReasonNotRegular       = "not_regular_file"
	ReasonSymlink          = "symlink"
	ReasonBadPermissions   = "bad_permissions"
	ReasonWrongOwner       = "wrong_owner"
	ReasonUnreadable       = "unreadable"
	ReasonLocalBuildFailed = "local_build_failed"
	ReasonWriteFailed      = "write_failed"
	// ReasonBoxMismatch: a fleet file whose name is not <box>.json of the
	// box it names; it cannot stand in for another box.
	ReasonBoxMismatch = "box_mismatch"
)

// RejectReasons lists every reason a RejectError may carry.
func RejectReasons() []string {
	return []string{ReasonNotJSON, ReasonBadSchema, ReasonBadBox, ReasonMissingTakenAt, ReasonInvalidField,
		ReasonTooLarge, ReasonNotRegular, ReasonSymlink, ReasonBadPermissions, ReasonWrongOwner,
		ReasonUnreadable, ReasonLocalBuildFailed, ReasonWriteFailed, ReasonBoxMismatch}
}

// RejectError is a refused snapshot, file or directory. Its text is the
// fixed reason only.
type RejectError struct {
	Reason string
}

func (e *RejectError) Error() string { return "snapshot rejected: " + e.Reason }

func reject(reason string) error { return &RejectError{Reason: reason} }

// reasonOf returns err's fixed reason, or ReasonUnreadable for any other
// error (whose text is never shown).
func reasonOf(err error) string {
	var rej *RejectError
	if errors.As(err, &rej) {
		return rej.Reason
	}
	return ReasonUnreadable
}

// idRe is what an id, account slot, profile or "owner/repo" may look
// like: ASCII letters, digits and ._@~/- only, 1 to 128 of them. No space,
// control or bidi character can pass, so prose never does.
var idRe = regexp.MustCompile(`^[A-Za-z0-9._@~/-]{1,128}$`)

// pathSegRe is one segment of a path class under home.
var pathSegRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,128}$`)

// OutsideHome is the path class of any project not under the box's home.
const OutsideHome = "(outside-home)"

// Unknown is what FromReport stores for an enum value outside its set.
const Unknown = "unknown"

// The fixed enum sets.
var (
	statusSet   = set("running", "waiting", "idle", "error", "starting", "stopped", "queued", Unknown)
	billingSet  = set("subscription", "estimate", Unknown)
	linkKindSet = set("pr", "issue", "review", Unknown)
	errKindSet  = set("api_error", "rate_limit", "auth", "tool_error", Unknown)
	severitySet = set("high", "warn", "info", Unknown)
	sigKindSet  = set("login", "login_failures", "authorized_key", "listen_port", "secret_file_mode",
		"authorized_keys_link", "authorized_keys_oversize", "secret_file_link", "secret_dir_oversize", Unknown)
	changeSet  = set("", "new", "raised", "widened", "narrowed", "reappeared", "unverified", "unchecked", Unknown)
	problemSet = set("security", "links", "retention")
)

func set(vals ...string) map[string]bool {
	m := make(map[string]bool, len(vals))
	for _, v := range vals {
		m[v] = true
	}
	return m
}

// enumOr returns v when it is in s, else Unknown.
func enumOr(s map[string]bool, v string) string {
	if s[v] {
		return v
	}
	return Unknown
}

// validID: id-shaped and not secret-shaped (the trace scrubber leaves it
// as it is), so an API key or token that happens to use only id
// characters is refused too.
func validID(s string) bool { return idRe.MatchString(s) && notSecret(s) }

// validOptionalID accepts "" or an id.
func validOptionalID(s string) bool { return s == "" || validID(s) }

func notSecret(s string) bool { return trace.Scrub(s) == s }

// validBox accepts a box name: host-name shaped and, like every other
// text field, not secret-shaped.
func validBox(s string) bool { return boxNameRe.MatchString(s) && notSecret(s) }

// toolSet is the fixed tool set: every harness in the coverage registry
// (built-in tools, then "custom" for user-defined ones and anything else).
var toolSet = func() map[string]bool {
	m := map[string]bool{}
	for _, r := range coverage.Rows() {
		m[r.Harness] = true
	}
	m[coverage.CustomHarness] = true
	return m
}()

// toolOf maps a stored tool name onto toolSet.
func toolOf(tool string) string { return coverage.Coverage(tool).Harness }

// idOr returns v when it is "" or passes validID, else Unknown.
func idOr(v string) string {
	if validOptionalID(v) {
		return v
	}
	return Unknown
}

// validPathClass accepts "", "~", "~/<seg>", "~/<seg>/<seg>" and
// OutsideHome. A segment of dots only ("." or "..") is refused.
func validPathClass(s string) bool {
	switch s {
	case "", "~", OutsideHome:
		return true
	}
	rest, ok := strings.CutPrefix(s, "~/")
	if !ok {
		return false
	}
	segs := strings.Split(rest, "/")
	if len(segs) > 2 {
		return false
	}
	for _, seg := range segs {
		if !pathSegRe.MatchString(seg) || strings.Trim(seg, ".") == "" || !notSecret(seg) {
			return false
		}
	}
	return true
}

func validTime(t time.Time) bool { return t.IsZero() || (t.Year() >= 1970 && t.Year() <= 9999) }

func validTimePtr(t *time.Time) bool { return t == nil || validTime(*t) }

func validPct(p *float64) bool {
	return p == nil || (!math.IsNaN(*p) && !math.IsInf(*p, 0) && *p >= 0)
}

func validTokens(w *Tokens) bool {
	return w == nil || (w.Input >= 0 && w.Output >= 0 && w.CacheRead >= 0 && w.CacheWrite >= 0 &&
		w.Events >= 0 && w.CostMicrodollars >= 0 && w.UnpricedTokens >= 0)
}

func validUsage(u Usage) bool { return validTokens(u.Today) && validTokens(u.Last7) }

// Validate holds every field of s to its allow-list: schema v1, a box name
// that is a host name, a taken_at time, ids and slots matching
// ^[A-Za-z0-9._@~/-]{1,128}$, enums from their fixed sets, path classes
// of the ProjectClass forms, numbers finite and not negative, times within
// years 1970-9999. Any bad field rejects the whole snapshot with a
// RejectError naming a fixed reason. WriteSnapshot runs it before writing
// and ParseSnapshot after decoding.
func Validate(s *Snapshot) error {
	if s == nil {
		return reject(ReasonNotJSON)
	}
	if s.Schema != SnapshotSchemaV1 {
		return reject(ReasonBadSchema)
	}
	if !validBox(s.Box) {
		return reject(ReasonBadBox)
	}
	if s.TakenAt.IsZero() {
		return reject(ReasonMissingTakenAt)
	}
	if !validTime(s.TakenAt) || !validID(s.Profile) {
		return reject(ReasonInvalidField)
	}
	if c := s.Collect; c != nil {
		if c.DurationMS < 0 || c.TranscriptsScanned < 0 || c.ScanErrors < 0 || c.Pruned < 0 {
			return reject(ReasonInvalidField)
		}
		for _, p := range c.Problems {
			if !problemSet[p] {
				return reject(ReasonInvalidField)
			}
		}
	}
	for i := range s.Sessions {
		if !validSession(&s.Sessions[i]) {
			return reject(ReasonInvalidField)
		}
	}
	t := s.Totals
	if t.Sessions < 0 || t.Archived < 0 || t.WithUsage < 0 || t.WithoutUsage < 0 || !validUsage(t.Usage) {
		return reject(ReasonInvalidField)
	}
	for _, c := range t.ByStatus {
		if !statusSet[c.Status] || c.Sessions < 0 {
			return reject(ReasonInvalidField)
		}
	}
	if sec := s.Security; sec != nil {
		if sec.High < 0 || sec.Warn < 0 || sec.Info < 0 || !validTimePtr(sec.LastRunAt) {
			return reject(ReasonInvalidField)
		}
		for _, u := range sec.Unsafe {
			if !sigKindSet[u.Kind] || !severitySet[u.Severity] || !changeSet[u.Change] ||
				!validTime(u.FirstSeen) || !validTime(u.LastSeen) {
				return reject(ReasonInvalidField)
			}
		}
	}
	return nil
}

func validSession(x *SnapshotSession) bool {
	if !validID(x.ID) || !toolSet[x.Tool] || !statusSet[x.Status] || !billingSet[x.Billing] ||
		!validOptionalID(x.Account) || !validPathClass(x.Project) ||
		!validTimePtr(x.StatusSince) || !validTimePtr(x.LastActivity) || !validUsage(x.Usage) {
		return false
	}
	if l := x.Limit; l != nil && (!validPct(l.FiveHourPct) || !validPct(l.SevenDayPct)) {
		return false
	}
	for _, l := range x.Links {
		if !linkKindSet[l.Kind] || !validID(l.Repo) || l.Number < 0 {
			return false
		}
	}
	for _, e := range x.Errors {
		if !errKindSet[e.Kind] || e.Count < 0 || !validTime(e.LastAt) {
			return false
		}
	}
	return true
}
