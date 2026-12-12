package stats

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/coverage"
	"github.com/asheshgoplani/agent-deck/internal/obs/links"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
)

// defaultSecurityAlertWindow is how long a new high security signal counts
// as unsafe when Options.SecurityAlertWindow is not set.
const defaultSecurityAlertWindow = 24 * time.Hour

// --- security ---------------------------------------------------------

// securitySection reads the signals the last probe run stored in trace.db.
// It never probes: `agent-deck stats security` runs the probes and stores
// their result before Build, and passes it in Options.LiveSecurity.
type securitySection struct{}

func (securitySection) Name() string { return "security" }
func (securitySection) Summary() string {
	return "probe the host now (SSH logins and keys, listening ports, secret file modes) and show what is new"
}
func (securitySection) Render(w io.Writer, r *Report, f Format) error { return renderSecurity(w, r, f) }

func (securitySection) Collect(ctx context.Context, in *Input, r *Report) error {
	if in.TraceDB == nil {
		return nil
	}
	cols, err := tableColumns(in.TraceDB, "obs_security_signal")
	if err != nil || cols == nil {
		return err
	}
	if !cols["last_run"] {
		// A table from before last_run existed, opened read-only so not
		// migrated: the next writer adds the column; until then no data.
		return nil
	}
	snap, err := security.ReadSnapshot(ctx, in.TraceDB, in.Now.Add(-in.Options.SecurityAlertWindow))
	if err != nil {
		return err
	}
	if !snap.Available {
		return nil
	}
	r.Sources.SecuritySignals = true
	sec := &Security{Unsafe: []SecuritySignal{}, Signals: []SecuritySignal{}}
	sec.LastRunAt, sec.BaselineAt, sec.Runs = utcPtr(&snap.LastRunAt), utcPtr(&snap.BaselineAt), snap.RunSeq
	for _, s := range snap.Latest {
		switch s.Severity {
		case security.SeverityHigh:
			sec.Counts.High++
		case security.SeverityWarn:
			sec.Counts.Warn++
		default:
			sec.Counts.Info++
		}
		sec.Signals = append(sec.Signals, securitySignal(s))
	}
	for _, s := range snap.Unsafe {
		sec.Unsafe = append(sec.Unsafe, securitySignal(s))
	}
	if live := in.Options.LiveSecurity; live != nil {
		sec.Live = true
		sec.New = []SecuritySignal{}
		for _, s := range live.Fresh {
			sec.New = append(sec.New, securitySignal(s))
		}
		for _, p := range live.Probes {
			sec.Probes = append(sec.Probes, SecurityProbe{Name: p.Name, Status: p.Status, Reason: cleanText(p.Reason)})
		}
		if live.FailedLogins.Known {
			n := live.FailedLogins.N
			sec.FailedLogins = &n
		}
	}
	r.Security = sec
	return nil
}

// securitySignal keeps a signal's kind, key, severity, change and times;
// its metadata blob (option digests, process names) stays in trace.db.
func securitySignal(s security.Signal) SecuritySignal {
	out := SecuritySignal{
		Kind:     cleanText(string(s.Kind)),
		Key:      signalKey(s),
		Severity: cleanText(string(s.Severity)),
		Change:   cleanText(s.Change),
	}
	if !s.FirstSeen.IsZero() {
		out.FirstSeen = s.FirstSeen.UTC()
	}
	if !s.LastSeen.IsZero() {
		out.LastSeen = s.LastSeen.UTC()
	}
	return out
}

// sha256FingerprintRe is exactly the SHA256 fingerprint ssh-keygen -l
// prints and the authorized_keys probe computes: "SHA256:" and the unpadded
// standard base64 of 32 bytes (43 characters).
var sha256FingerprintRe = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// signalKey is a signal's key as the views print it. Every key goes through
// cleanText, except the key of an authorized_key signal that is exactly a
// SHA256 fingerprint: the scrubber's long-base64 rule would redact it, but
// it is the hash of a public key, not a secret, and the only way to tell
// which key is new. Any other kind, and any other shape (longer, with text
// around it), is still scrubbed.
func signalKey(s security.Signal) string {
	if s.Kind == security.KindAuthorizedKey && sha256FingerprintRe.MatchString(s.Key) {
		return s.Key
	}
	return cleanText(s.Key)
}

// --- harnesses --------------------------------------------------------

type harnessesSection struct{}

func (harnessesSection) Name() string { return "harnesses" }
func (harnessesSection) Summary() string {
	return "what each harness can report (capture coverage), with session counts"
}
func (harnessesSection) Render(w io.Writer, r *Report, f Format) error {
	return renderHarnesses(w, r, f)
}

func (harnessesSection) Collect(_ context.Context, _ *Input, r *Report) error {
	counts := map[string]int{}
	for _, s := range r.Sessions {
		counts[coverage.Coverage(s.Tool).Harness]++
	}
	r.Harnesses = []HarnessCoverage{}
	for _, row := range coverage.Rows() {
		r.Harnesses = append(r.Harnesses, HarnessCoverage{Row: row, Sessions: counts[row.Harness]})
	}
	return nil
}

// sessionCannot reports whether a session's harness cannot report signal.
// Only registered harnesses are asked: a user-defined tool (the custom
// row) may wrap a built-in one (compatible_with), so its data is trusted.
func sessionCannot(s Session, signal coverage.Signal) bool {
	row, ok := coverage.Lookup(strings.ToLower(strings.TrimSpace(s.Tool)))
	return ok && row.Harness != coverage.CustomHarness && row.Unknown(signal)
}

// --- errors and links -------------------------------------------------

type errorsSection struct{}

func (errorsSection) Name() string { return "errors" }
func (errorsSection) Summary() string {
	return "per-session error kinds and PR/issue/review links"
}
func (errorsSection) Render(w io.Writer, r *Report, f Format) error { return renderErrors(w, r, f) }

func (errorsSection) Collect(_ context.Context, in *Input, r *Report) error {
	if in.TraceDB == nil {
		return nil
	}
	for _, table := range []string{"obs_session_link", "obs_session_error"} {
		cols, err := tableColumns(in.TraceDB, table)
		if err != nil || cols == nil {
			return err
		}
	}
	r.Sources.SessionLinks = true
	if len(r.Sessions) == 0 {
		return nil
	}
	allLinks, err := links.AllLinks(in.TraceDB)
	if err != nil {
		return err
	}
	allErrors, err := links.AllErrors(in.TraceDB)
	if err != nil {
		return err
	}
	for i := range r.Sessions {
		s := &r.Sessions[i]
		for _, l := range allLinks[s.ID] {
			s.Links = append(s.Links, Link{
				Kind: cleanText(string(l.Kind)), Owner: cleanText(l.Owner), Repo: cleanText(l.Repo),
				Number: l.Number, URL: cleanText(l.URL), FirstSeen: l.FirstSeen.UTC(),
			})
		}
		for _, e := range allErrors[s.ID] {
			s.Errors = append(s.Errors, ErrorCount{
				Kind: cleanText(string(e.Kind)), Count: e.Count, FirstAt: e.FirstAt.UTC(), LastAt: e.LastAt.UTC(),
			})
		}
	}
	return nil
}

// --- rendering --------------------------------------------------------

// renderUnsafe writes the UNSAFE block: the first thing of the default
// view when a new high signal is active. Nothing when there is none.
func renderUnsafe(w io.Writer, r *Report, f Format) error {
	if r.Security == nil || len(r.Security.Unsafe) == 0 {
		return nil
	}
	n := len(r.Security.Unsafe)
	noun := "signal"
	if n > 1 {
		noun = "signals"
	}
	title := fmt.Sprintf("UNSAFE: %d new high security %s (details: agent-deck stats security)", n, noun)
	heading(w, f, title)
	if err := signalTable(r.Security.Unsafe, r.GeneratedAt, false).write(w, f); err != nil {
		return err
	}
	if f == FormatText {
		fmt.Fprintln(w)
	}
	return nil
}

func signalTable(sigs []SecuritySignal, now time.Time, withChange bool) table {
	header := []string{"severity", "kind", "key", "first seen", "last seen"}
	if withChange {
		header = append(header, "change")
	}
	t := table{header: header}
	for _, s := range sigs {
		first, last := s.FirstSeen, s.LastSeen
		row := []string{s.Severity, s.Kind, cell(s.Key, 60), age(timePtr(first), now), age(timePtr(last), now)}
		if withChange {
			row = append(row, cell(s.Change, 12))
		}
		t.rows = append(t.rows, row)
	}
	return t
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func renderSecurity(w io.Writer, r *Report, f Format) error {
	if f == FormatMarkdown {
		heading(w, f, origin(r))
	}
	sec := r.Security
	if sec == nil {
		para(w, f, "No security signals stored yet: run `agent-deck stats security` to probe this host.")
		return nil
	}
	line := fmt.Sprintf("Security of %s: last probe run %s ago, latest run saw %d high, %d warn, %d info",
		origin(r), age(sec.LastRunAt, r.GeneratedAt), sec.Counts.High, sec.Counts.Warn, sec.Counts.Info)
	if sec.LastRunAt == nil {
		line = fmt.Sprintf("Security of %s: no probe run recorded, %d high, %d warn, %d info",
			origin(r), sec.Counts.High, sec.Counts.Warn, sec.Counts.Info)
	}
	if sec.FailedLogins != nil {
		line += fmt.Sprintf(", %d failed logins", *sec.FailedLogins)
	}
	para(w, f, line)
	if f == FormatText {
		fmt.Fprintln(w)
	}
	if err := renderUnsafe(w, r, f); err != nil {
		return err
	}
	baseline := sec.Runs == 1 && sec.BaselineAt != nil
	if sec.Live {
		switch {
		case baseline:
			heading(w, f, fmt.Sprintf("First run: %d signals recorded as this host's baseline; later runs show only what changed", len(sec.New)))
		case len(sec.New) > 0:
			heading(w, f, fmt.Sprintf("NEW since the last run: %d", len(sec.New)))
			if err := signalTable(sec.New, r.GeneratedAt, true).write(w, f); err != nil {
				return err
			}
		default:
			heading(w, f, "NEW since the last run: nothing")
		}
		if f == FormatText {
			fmt.Fprintln(w)
		}
		heading(w, f, "Probes")
		t := table{header: []string{"probe", "status", "reason"}}
		for _, p := range sec.Probes {
			reason := p.Reason
			if reason == "" {
				reason = "-"
			}
			t.rows = append(t.rows, []string{p.Name, p.Status, cell(reason, 60)})
		}
		if err := t.write(w, f); err != nil {
			return err
		}
		if f == FormatText {
			fmt.Fprintln(w)
		}
	}
	heading(w, f, "Signals the latest run saw")
	if len(sec.Signals) == 0 {
		para(w, f, "None.")
		return nil
	}
	return signalTable(sec.Signals, r.GeneratedAt, false).write(w, f)
}

func renderHarnesses(w io.Writer, r *Report, f Format) error {
	if f == FormatMarkdown {
		heading(w, f, origin(r))
	}
	para(w, f, summaryLine(r))
	t := table{header: []string{"harness", "sessions", "status", "transitions", "tokens", "cost", "working on", "links", "errors"}}
	for _, h := range r.Harnesses {
		t.rows = append(t.rows, []string{h.Harness, fmt.Sprint(h.Sessions), string(h.Status), string(h.Transitions),
			string(h.Tokens), string(h.Cost), string(h.WorkingOn), string(h.Links), string(h.Errors)})
	}
	if err := t.write(w, f); err != nil {
		return err
	}
	if f == FormatText {
		fmt.Fprintln(w)
	}
	para(w, f, "Capture modes: exact (hooks), sse (server events), transcript, pane (tmux pane), none (the harness cannot report it: stats prints n/a, never 0). custom covers user-defined tools.")
	return nil
}

// linkLabel prints a link as owner/repo#N, with its kind when not a PR.
func linkLabel(l Link) string {
	s := fmt.Sprintf("%s/%s#%d", l.Owner, l.Repo, l.Number)
	if l.Kind != "" && l.Kind != string(links.KindPR) {
		s += " (" + l.Kind + ")"
	}
	return s
}

func renderErrors(w io.Writer, r *Report, f Format) error {
	if f == FormatMarkdown {
		heading(w, f, origin(r))
	}
	para(w, f, summaryLine(r))
	if !r.Sources.SessionLinks {
		para(w, f, "No error or link data: this profile's trace.db has no session link tables yet.")
		return nil
	}
	t := table{header: []string{"status", "tool", "title", "errors", "last error", "links"}}
	cannot := 0
	for _, s := range r.Sessions {
		if len(s.Errors) == 0 && len(s.Links) == 0 {
			if sessionCannot(s, coverage.SignalErrors) && sessionCannot(s, coverage.SignalLinks) {
				cannot++
			}
			continue
		}
		var errs []string
		var lastErr *time.Time
		for _, e := range s.Errors {
			errs = append(errs, fmt.Sprintf("%s x%d", e.Kind, e.Count))
			if at := e.LastAt; lastErr == nil || at.After(*lastErr) {
				lastErr = &at
			}
		}
		var ls []string
		for _, l := range s.Links {
			ls = append(ls, linkLabel(l))
		}
		errCell, lastCell, linkCell := "-", "-", "-"
		if len(errs) > 0 {
			errCell, lastCell = strings.Join(errs, ", "), age(lastErr, r.GeneratedAt)
		}
		if len(ls) > 0 {
			linkCell = strings.Join(ls, ", ")
		}
		t.rows = append(t.rows, []string{s.Status, cell(s.Tool, 12), cell(s.Title, 28), cell(errCell, 48), lastCell, cell(linkCell, 60)})
	}
	if len(t.rows) == 0 {
		para(w, f, "No session has recorded errors or links. They are filled by the transcript scan of `agent-deck stats collect`; until it has run, nothing is stored.")
	} else if err := t.write(w, f); err != nil {
		return err
	}
	if cannot > 0 {
		if f == FormatText {
			fmt.Fprintln(w)
		}
		para(w, f, fmt.Sprintf("%d sessions run a harness that cannot report errors or links (n/a, see stats harnesses).", cannot))
	}
	return nil
}
