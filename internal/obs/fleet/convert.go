package fleet

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Options shapes FromReport.
type Options struct {
	// Home is the box user's home directory, for ProjectClass. Empty: no
	// path is shown under "~".
	Home string
	// Titles fills the owner_redacted fields ([observability]
	// snapshot_titles); they are scrubbed even then.
	Titles bool
}

// FromReport copies the allow-listed part of a stats report into a
// snapshot. It never copies the description or "working on" (either may
// hold prompt text); it copies title, group and branch only if o.Titles,
// and then only through the trace scrubber; project paths are reduced by
// ProjectClass; links keep repo and number (no URL); security signals keep
// kind, severity, change and times (no key, no metadata). Last, every
// string is held to its privacy class (see sanitize).
func FromReport(r *stats.Report, o Options) *Snapshot {
	s := &Snapshot{
		Schema:         SnapshotSchemaV1,
		Box:            r.Box,
		Profile:        r.Profile,
		TakenAt:        r.GeneratedAt.UTC(),
		TitlesIncluded: o.Titles,
		Sessions:       make([]SnapshotSession, 0, len(r.Sessions)),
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
	for _, c := range r.Status.Counts {
		s.Totals.ByStatus = append(s.Totals.ByStatus, StatusCount{Status: c.Status, Sessions: c.Sessions})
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
			out.Unsafe = append(out.Unsafe, Signal{Kind: u.Kind, Severity: u.Severity, Change: u.Change,
				FirstSeen: u.FirstSeen.UTC(), LastSeen: u.LastSeen.UTC()})
		}
		s.Security = out
	}
	sanitize(s)
	return s
}

func snapshotSession(in *stats.Session, o Options) SnapshotSession {
	out := SnapshotSession{
		ID:           in.ID,
		Tool:         in.Tool,
		Status:       in.Status,
		StatusSince:  utc(in.StatusSince),
		Substate:     in.Substate,
		Account:      in.Account,
		Project:      ProjectClass(o.Home, in.ProjectPath),
		Archived:     in.Archived,
		LastActivity: utc(in.LastActivity),
		Billing:      in.Billing,
		Usage:        usage(in.Usage),
	}
	if l := in.Limit; l != nil {
		out.Limit = &Limit{FiveHourPct: l.FiveHourPct, SevenDayPct: l.SevenDayPct, Stale: l.Stale}
	}
	for _, l := range in.Links {
		out.Links = append(out.Links, Link{Kind: l.Kind, Repo: l.Owner + "/" + l.Repo, Number: l.Number})
	}
	for _, e := range in.Errors {
		out.Errors = append(out.Errors, Error{Kind: e.Kind, Count: e.Count, LastAt: e.LastAt.UTC()})
	}
	if o.Titles {
		out.Title = ownerText(in.Title)
		out.Group = ownerText(in.Group)
		out.Branch = ownerText(in.Branch)
	}
	return out
}

// ownerText is an owner_redacted value: scrubbed of secret-shaped strings
// and terminal control sequences.
func ownerText(s string) string {
	return termtext.Clean(trace.Scrub(s))
}

func usage(u stats.Usage) Usage {
	return Usage{Known: u.Known, Today: tokens(u.Today), Last7: tokens(u.Last7)}
}

func tokens(w *stats.TokenWindow) *Tokens {
	if w == nil {
		return nil
	}
	return &Tokens{Input: w.Input, Output: w.Output, CacheRead: w.CacheRead, CacheWrite: w.CacheWrite,
		Events: w.Events, CostMicrodollars: w.CostMicrodollars}
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ProjectClass reduces a project path to a class token that names no user
// and no full tree: under home "~", "~/<a>", "~/<a>/<b>" or "~/…/<a>/<b>"
// (the last two segments); under another account's home (/home/<user> or
// /Users/<user>) "/home/…" followed by the same form, so the user name is
// never shown; elsewhere "/<a>/<b>" or "/…/<a>/<b>"; a relative path
// "…/<a>/<b>". The path is cleaned first, so ".." cannot walk a path back
// under home. The result is scrubbed.
func ProjectClass(home, path string) string {
	if path == "" {
		return ""
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if home != "" {
		home = filepath.ToSlash(filepath.Clean(home))
		if home != "/" && filepath.IsAbs(home) {
			if path == home {
				return "~"
			}
			if rel, ok := strings.CutPrefix(path, home+"/"); ok {
				return trace.Scrub(lastTwo("~/", rel))
			}
		}
	}
	if strings.HasPrefix(path, "/") {
		if path == "/" {
			return "/"
		}
		rel := strings.TrimPrefix(path, "/")
		for _, root := range []string{"home", "Users"} {
			if rest, ok := strings.CutPrefix(rel, root+"/"); ok {
				// rest is "<user>" or "<user>/<tree>": drop the user.
				_, tree, _ := strings.Cut(rest, "/")
				if tree == "" {
					return "/" + root + "/…"
				}
				return trace.Scrub(lastTwo("/"+root+"/…/", tree))
			}
		}
		return trace.Scrub(lastTwo("/", rel))
	}
	if path == "." {
		return "."
	}
	return trace.Scrub(lastTwo("", path))
}

// lastTwo joins prefix and the last two "/"-segments of rel, marking any
// dropped segments with "…/".
func lastTwo(prefix, rel string) string {
	segs := strings.Split(rel, "/")
	if len(segs) <= 2 {
		return prefix + rel
	}
	return prefix + "…/" + strings.Join(segs[len(segs)-2:], "/")
}
