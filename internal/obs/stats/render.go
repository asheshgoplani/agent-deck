package stats

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/obs/coverage"
)

// na is how every human format prints a value that is not known. Unknown
// is never printed as 0 or $0.
const na = "n/a"

func writeJSON(w io.Writer, r *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("encoding stats JSON: %w", err)
	}
	return nil
}

// table is a header plus rows, printed as an aligned text table or a
// Markdown table.
type table struct {
	header []string
	rows   [][]string
}

func (t table) write(w io.Writer, f Format) error {
	if f == FormatMarkdown {
		var b strings.Builder
		b.WriteString("| " + strings.Join(mdCells(t.header), " | ") + " |\n")
		b.WriteString("|" + strings.Repeat(" --- |", len(t.header)) + "\n")
		for _, row := range t.rows {
			b.WriteString("| " + strings.Join(mdCells(row), " | ") + " |\n")
		}
		b.WriteString("\n")
		_, err := io.WriteString(w, b.String())
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	upper := make([]string, len(t.header))
	for i, h := range t.header {
		upper[i] = strings.ToUpper(h)
	}
	fmt.Fprintln(tw, strings.Join(upper, "\t"))
	for _, row := range t.rows {
		cells := make([]string, len(row))
		for i, c := range row {
			cells[i] = oneLine.Replace(c)
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

// oneLine turns tabs and line breaks into spaces, so a cell never breaks
// its row. Stored text is already cleaned; this keeps the tables safe for a
// Report built some other way.
var oneLine = strings.NewReplacer("\t", " ", "\r\n", " ", "\r", " ", "\n", " ")

func mdCells(cells []string) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		c = strings.ReplaceAll(oneLine.Replace(c), "|", `\|`)
		if c == "" {
			c = " "
		}
		out[i] = c
	}
	return out
}

// cell shortens display text to max columns, on rune boundaries.
func cell(s string, max int) string {
	s = oneLine.Replace(s)
	if s == "" {
		return "-"
	}
	if runewidth.StringWidth(s) <= max {
		return s
	}
	return runewidth.Truncate(s, max, "...")
}

// pathCell shows a project path in max columns: the home dir becomes ~ and
// a path still too long loses its middle, so its start and its last
// segments (the project's own name) both stay visible. Cutting the end
// made every project under one long parent look the same.
func pathCell(s string, max int) string {
	s = oneLine.Replace(s)
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		home = strings.TrimSuffix(home, "/")
		if s == home {
			s = "~"
		} else if strings.HasPrefix(s, home+"/") {
			s = "~" + strings.TrimPrefix(s, home)
		}
	}
	if s == "" {
		return "-"
	}
	if runewidth.StringWidth(s) <= max {
		return s
	}
	const ellipsis = "..."
	room := max - len(ellipsis)
	if room <= 0 {
		return runewidth.Truncate(s, max, "")
	}
	headWidth := room / 4
	head := runewidth.Truncate(s, headWidth, "")
	// The tail: as many trailing grapheme clusters as fit in the rest,
	// measured the way StringWidth measures them, so an emoji with VS16
	// counts its two cells and is never split from its selector.
	tail := runewidth.TruncatePrefix(s, room-runewidth.StringWidth(head), "")
	return head + ellipsis + tail
}

// heading prints a section title: a plain line in text, "## " in Markdown.
func heading(w io.Writer, f Format, title string) {
	if f == FormatMarkdown {
		fmt.Fprintf(w, "## %s\n\n", title)
		return
	}
	fmt.Fprintln(w, title)
}

func para(w io.Writer, f Format, line string) {
	if f == FormatMarkdown {
		fmt.Fprintf(w, "%s\n\n", line)
		return
	}
	fmt.Fprintln(w, line)
}

func origin(r *Report) string {
	switch {
	case r.Box != "" && r.Profile != "":
		return r.Box + "/" + r.Profile
	case r.Box != "":
		return r.Box
	case r.Profile != "":
		return r.Profile
	}
	return "local"
}

// summaryLine is the one line per box/profile.
func summaryLine(r *Report) string {
	var parts []string
	for _, c := range r.Status.Counts {
		if c.Sessions > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.Sessions, c.Status))
		}
	}
	line := fmt.Sprintf("%s: %d sessions", origin(r), r.Totals.Sessions)
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	line += ", tokens today " + tokensOf(r.Totals.Usage.Today)
	line += ", tokens 7d " + tokensOf(r.Totals.Usage.Last7)
	line += ", est. cost 7d " + costOf(r.Totals.Usage.Last7)
	if w := r.Totals.Usage.Last7; w != nil && w.UnpricedTokens > 0 {
		line += ", unpriced tokens 7d " + compact(w.UnpricedTokens)
	}
	if r.Totals.WithoutUsage > 0 {
		line += fmt.Sprintf(", %d without usage data", r.Totals.WithoutUsage)
	}
	if r.Totals.Archived > 0 {
		line += fmt.Sprintf(", %d archived", r.Totals.Archived)
	}
	if !r.Sources.StateDB {
		line += " (no state.db yet)"
	}
	return line
}

// tokensOf is input+output tokens of a window (cache is in the costs view).
func tokensOf(w *TokenWindow) string {
	if w == nil {
		return na
	}
	return compact(w.Input + w.Output)
}

// costOf is the window's estimated cost. Tokens of models with no price
// are not in it: "+unpriced" flags them, and a window of unpriced tokens
// only prints "unpriced", never $0.00.
func costOf(w *TokenWindow) string {
	if w == nil {
		return na
	}
	if w.UnpricedTokens > 0 {
		if w.CostMicrodollars == 0 {
			return "unpriced"
		}
		return fmt.Sprintf("$%.2f+unpriced", float64(w.CostMicrodollars)/1_000_000)
	}
	return fmt.Sprintf("$%.2f", float64(w.CostMicrodollars)/1_000_000)
}

// unpricedOf is the window's unpriced token count.
func unpricedOf(w *TokenWindow) string {
	if w == nil {
		return na
	}
	return compact(w.UnpricedTokens)
}

// compact prints a count as 950, 15.7k, 3.2M, 1.1B.
func compact(n int64) string {
	f := float64(n)
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", f/1e3)
	case n < 1_000_000_000:
		return fmt.Sprintf("%.1fM", f/1e6)
	}
	return fmt.Sprintf("%.1fB", f/1e9)
}

// age prints how long ago t was, relative to the report time. A time a
// minute or more after the report time (clock skew, a bad stored value)
// prints "future"; less than that is a write racing the report, "<1m".
func age(t *time.Time, now time.Time) string {
	if t == nil {
		return na
	}
	d := now.Sub(*t)
	switch {
	case d <= -time.Minute:
		return "future"
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

// duration prints seconds as 45s, 5m, 2h00m.
func duration(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%dh%02dm", sec/3600, (sec%3600)/60)
}

func pct(p *float64) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", *p)
}

func limitOf(l *Limit) string {
	if l == nil {
		return na
	}
	s := pct(l.FiveHourPct) + "/" + pct(l.SevenDayPct)
	if l.Stale {
		s += " (stale)"
	}
	return s
}

// sessionCost is the est. cost 7d cell. A subscription session pays its
// plan, not API prices: it shows the plan's 7-day limit use ("63% 7d"), or
// "-" when the quota cache has no 7-day figure, never a dollar estimate
// (the JSON keeps the estimate).
func sessionCost(s Session) string {
	if s.Billing == BillingSubscription {
		if s.Limit == nil || s.Limit.SevenDayPct == nil {
			return "-"
		}
		return pct(s.Limit.SevenDayPct) + " 7d"
	}
	return costOf(s.Usage.Last7)
}

func renderSessions(w io.Writer, r *Report, f Format) error {
	if err := renderUnsafe(w, r, f); err != nil {
		return err
	}
	if f == FormatMarkdown {
		heading(w, f, origin(r))
	}
	para(w, f, summaryLine(r))
	if len(r.Sessions) == 0 {
		para(w, f, "No sessions match.")
		return nil
	}
	withHistory := r.Sources.StatusHistory
	header := []string{"status", "for", "tool", "title", "working on", "group", "account", "branch",
		"tokens today", "tokens 7d", "est. cost 7d", "limit 5h/7d", "active"}
	if withHistory {
		header = append(header, "time today")
	}
	t := table{header: header}
	for _, s := range r.Sessions {
		status := s.Status
		if s.Archived {
			status += " (archived)"
		}
		today, week, cost := tokensOf(s.Usage.Today), tokensOf(s.Usage.Last7), sessionCost(s)
		// The coverage registry says this harness cannot report tokens or
		// cost: n/a, whatever stray rows exist, never 0 or $0.
		if sessionCannot(s, coverage.SignalTokens) {
			today, week = na, na
		}
		if sessionCannot(s, coverage.SignalCost) {
			cost = na
		}
		row := []string{
			status, age(s.StatusSince, r.GeneratedAt), cell(s.Tool, 12), cell(s.Title, 28), cell(s.WorkingOn, 40),
			cell(s.Group, 18), cell(s.Account, 12), cell(s.Branch, 20),
			today, week, cost, limitOf(s.Limit),
			age(s.LastActivity, r.GeneratedAt),
		}
		if withHistory {
			row = append(row, timeToday(s.History))
		}
		t.rows = append(t.rows, row)
	}
	return t.write(w, f)
}

// timeToday prints a session's two longest states today, e.g.
// "running 9h55m, idle 2h00m"; "-" when it has none.
func timeToday(h *History) string {
	if h == nil || len(h.TimeToday) == 0 {
		return "-"
	}
	var parts []string
	for i, d := range h.TimeToday {
		if i == 2 {
			break
		}
		parts = append(parts, d.Status+" "+duration(d.Seconds))
	}
	return strings.Join(parts, ", ")
}

func renderCosts(w io.Writer, r *Report, f Format) error {
	if f == FormatMarkdown {
		heading(w, f, origin(r))
	}
	para(w, f, summaryLine(r))
	for _, part := range []struct {
		title     string
		groups    []CostGroup
		byAccount bool
		byProject bool
	}{
		{"By project", r.Costs.ByProject, false, true},
		{"By account", r.Costs.ByAccount, true, false},
		{"By tool", r.Costs.ByTool, false, false},
	} {
		if f == FormatMarkdown {
			fmt.Fprintf(w, "### %s\n\n", part.title)
		} else {
			fmt.Fprintln(w)
			fmt.Fprintln(w, part.title)
		}
		t := table{header: []string{"key", "sessions", "with usage", "tokens today", "tokens 7d",
			"cache r/w 7d", "est. cost today", "est. cost 7d", "unpriced 7d", "billing"}}
		for _, g := range part.groups {
			key := cell(g.Key, 48)
			switch {
			case g.Key == "":
				key = "(none)"
			case part.byProject:
				key = pathCell(g.Key, 48)
			}
			cache, billing := na, na
			costToday, cost7 := costOf(g.Usage.Today), costOf(g.Usage.Last7)
			if part.byAccount && g.Subscription {
				// An account on a plan pays the plan: its limit use is in
				// the sessions view, not a dollar estimate.
				costToday, cost7 = "-", "-"
			}
			if g.Usage.Known {
				cache = compact(g.Usage.Last7.CacheRead) + "/" + compact(g.Usage.Last7.CacheWrite)
				billing = "estimate"
				if g.Subscription {
					billing = "subscription"
				}
			}
			t.rows = append(t.rows, []string{
				key, fmt.Sprint(g.Sessions), fmt.Sprint(g.WithUsage),
				tokensOf(g.Usage.Today), tokensOf(g.Usage.Last7), cache,
				costToday, cost7, unpricedOf(g.Usage.Last7), billing,
			})
		}
		if err := t.write(w, f); err != nil {
			return err
		}
	}
	if f == FormatText {
		fmt.Fprintln(w)
	}
	para(w, f, "Tokens are counted; costs are estimates at API prices (est.). Tokens of a model with no known price are unpriced, never $0. A subscription account pays its plan: it shows \"-\" here and its limit use in the sessions view; the JSON keeps the estimate. n/a: no usage events for that harness or session.")
	return nil
}

func renderStatus(w io.Writer, r *Report, f Format) error {
	if f == FormatMarkdown {
		heading(w, f, origin(r))
	}
	para(w, f, summaryLine(r))
	t := table{header: []string{"status", "sessions", "time today"}}
	for _, c := range r.Status.Counts {
		today := na
		if c.SecondsToday != nil {
			today = duration(*c.SecondsToday)
		}
		t.rows = append(t.rows, []string{c.Status, fmt.Sprint(c.Sessions), today})
	}
	if err := t.write(w, f); err != nil {
		return err
	}
	if !r.Status.HistoryAvailable {
		if f == FormatText {
			fmt.Fprintln(w)
		}
		para(w, f, "Time in each status needs status history, which this state.db does not have yet.")
	}
	return nil
}
