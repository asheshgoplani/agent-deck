package fleet

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Options shapes FromReport.
type Options struct {
	// Home is the box user's own home directory, for ProjectClass. Empty
	// (or not absolute): every project is OutsideHome.
	Home string
}

// FromReport copies the allow-listed part of a stats report into a
// snapshot. It never copies a title, description, "working on", group,
// branch or substate; project paths are reduced by ProjectClass; links keep
// kind, repo and number (no URL); security signals keep kind, severity,
// change and times (no key, no metadata). Enum values outside their fixed
// set become Unknown; the tool becomes its harness name (custom for a
// user-defined one); an account slot, profile or link repo that is not
// id-shaped, or is secret-shaped, becomes Unknown. Session ids are copied
// as they are: Validate (run by WriteSnapshot) refuses the snapshot if one
// does not pass.
func FromReport(r *stats.Report, o Options) *Snapshot {
	s := &Snapshot{
		Schema:   SnapshotSchemaV1,
		Box:      r.Box,
		Profile:  profileOf(r.Profile),
		TakenAt:  r.GeneratedAt.UTC(),
		Sessions: make([]SnapshotSession, 0, len(r.Sessions)),
	}
	for i := range r.Sessions {
		s.Sessions = append(s.Sessions, snapshotSession(&r.Sessions[i], o))
	}
	s.Totals = SnapshotTotals{
		Sessions:     r.Totals.Sessions,
		Archived:     r.Totals.Archived,
		WithUsage:    r.Totals.WithUsage,
		WithoutUsage: r.Totals.WithoutUsage,
		Usage:        usage(r.Totals.Usage),
		ByStatus:     make([]StatusCount, 0, len(r.Status.Counts)),
	}
	// Two unknown statuses both become Unknown: merge their counts.
	byStatus := map[string]int{}
	for _, c := range r.Status.Counts {
		st := enumOr(statusSet, c.Status)
		if _, seen := byStatus[st]; !seen {
			s.Totals.ByStatus = append(s.Totals.ByStatus, StatusCount{Status: st})
		}
		byStatus[st] += c.Sessions
	}
	for i := range s.Totals.ByStatus {
		s.Totals.ByStatus[i].Sessions = byStatus[s.Totals.ByStatus[i].Status]
	}
	if sec := r.Security; sec != nil {
		out := &SnapshotSecurity{
			LastRunAt: utc(sec.LastRunAt),
			High:      sec.Counts.High,
			Warn:      sec.Counts.Warn,
			Info:      sec.Counts.Info,
			Unsafe:    make([]Signal, 0, len(sec.Unsafe)),
		}
		for _, u := range sec.Unsafe {
			out.Unsafe = append(out.Unsafe, Signal{Kind: enumOr(sigKindSet, u.Kind), Severity: enumOr(severitySet, u.Severity),
				Change: enumOr(changeSet, u.Change), FirstSeen: u.FirstSeen.UTC(), LastSeen: u.LastSeen.UTC()})
		}
		s.Security = out
	}
	return s
}

// profileOf is the profile name when it passes validID, else Unknown.
func profileOf(p string) string {
	if validID(p) {
		return p
	}
	return Unknown
}

func snapshotSession(in *stats.Session, o Options) SnapshotSession {
	out := SnapshotSession{
		ID:           in.ID,
		Tool:         toolOf(in.Tool),
		Status:       enumOr(statusSet, in.Status),
		StatusSince:  utc(in.StatusSince),
		Account:      idOr(in.Account),
		Project:      ProjectClass(o.Home, projectPath(in)),
		Archived:     in.Archived,
		LastActivity: utc(in.LastActivity),
		Billing:      enumOr(billingSet, in.Billing),
		Usage:        usage(in.Usage),
	}
	if l := in.Limit; l != nil {
		out.Limit = &Limit{FiveHourPct: l.FiveHourPct, SevenDayPct: l.SevenDayPct, Stale: l.Stale}
	}
	for _, l := range in.Links {
		out.Links = append(out.Links, Link{Kind: enumOr(linkKindSet, l.Kind), Repo: idOr(l.Owner + "/" + l.Repo), Number: l.Number})
	}
	for _, e := range in.Errors {
		out.Errors = append(out.Errors, Error{Kind: enumOr(errKindSet, e.Kind), Count: e.Count, LastAt: e.LastAt.UTC()})
	}
	return out
}

// projectPath is the session's stored project path: the raw one when the
// report was built in this process (ProjectClass reduces and scrubs it per
// segment), else the cleaned one.
func projectPath(in *stats.Session) string {
	if raw := in.RawProjectPath(); raw != "" {
		return raw
	}
	return in.ProjectPath
}

func usage(u stats.Usage) Usage {
	return Usage{Known: u.Known, Today: tokens(u.Today), Last7: tokens(u.Last7)}
}

func tokens(w *stats.TokenWindow) *Tokens {
	if w == nil {
		return nil
	}
	return &Tokens{Input: w.Input, Output: w.Output, CacheRead: w.CacheRead, CacheWrite: w.CacheWrite,
		Events: w.Events, CostMicrodollars: w.CostMicrodollars, UnpricedTokens: w.UnpricedTokens}
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ProjectClass reduces a project path to a class that names no user and
// no full tree: under home (the box user's own home directory) "~",
// "~/<a>" or "~/<a>/<b>" (the last two segments); anything else, including
// another account's home, a relative path and a path that ".." walks out
// of home, OutsideHome. Within a kept segment every character outside
// [A-Za-z0-9._@-] becomes "_", and a segment of dots only becomes "_".
// Each kept segment passes the trace scrubber before and after that
// mapping, so a secret-shaped directory name shows as "_redacted_" and the
// class always passes Validate.
// Empty path: "".
func ProjectClass(home, path string) string {
	if path == "" {
		return ""
	}
	if home == "" || !filepath.IsAbs(home) || !filepath.IsAbs(path) {
		return OutsideHome
	}
	home = filepath.ToSlash(filepath.Clean(home))
	path = filepath.ToSlash(filepath.Clean(path))
	if home == "/" {
		return OutsideHome
	}
	if path == home {
		return "~"
	}
	rel, ok := strings.CutPrefix(path, home+"/")
	if !ok || rel == "" {
		return OutsideHome
	}
	segs := strings.Split(rel, "/")
	if len(segs) > 2 {
		segs = segs[len(segs)-2:]
	}
	for i, seg := range segs {
		segs[i] = classSegment(seg)
	}
	return "~/" + strings.Join(segs, "/")
}

// redactedSegment stands for a segment that is, or becomes, secret-shaped.
const redactedSegment = "_redacted_"

// classSegment scrubs a segment, maps it onto the segment alphabet, and
// redacts it if the mapped name is secret-shaped (mapping can join words
// into one long run), so the result always passes Validate.
func classSegment(seg string) string {
	out := safeSegment(trace.Scrub(seg))
	if !notSecret(out) {
		return redactedSegment
	}
	return out
}

// safeSegment maps a path segment onto [A-Za-z0-9._@-]{1,128}.
func safeSegment(seg string) string {
	var b strings.Builder
	for _, r := range seg {
		if b.Len() >= 128 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '@', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" || strings.Trim(out, ".") == "" {
		return "_"
	}
	return out
}
