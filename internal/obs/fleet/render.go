package fleet

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

const na = "n/a"

// Render writes the fleet view as text, Markdown or JSON. An UNSAFE block
// heads the text and Markdown forms when any box has an active new high
// security signal. Every string read from a snapshot is cleaned of control
// and bidi characters before it is printed.
func Render(w io.Writer, v *View, f stats.Format) error {
	if f == stats.FormatJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	md := f == stats.FormatMarkdown
	var b strings.Builder
	now := v.GeneratedAt
	if len(v.Unsafe) > 0 {
		heading(&b, md, fmt.Sprintf("UNSAFE: %d new high security signal(s)", len(v.Unsafe)))
		rows := [][]string{}
		for _, s := range v.Unsafe {
			rows = append(rows, []string{s.Box, s.Kind, s.Change, ago(s.FirstSeen, now)})
		}
		writeTable(&b, md, []string{"box", "kind", "change", "first seen"}, rows)
		b.WriteString("\n")
	}

	t := v.Totals
	line := fmt.Sprintf("Fleet: %d boxes", t.Boxes)
	if t.StaleBoxes > 0 {
		line += fmt.Sprintf(" (%d stale, older than %s)", t.StaleBoxes, time.Duration(v.StaleAfterSeconds)*time.Second)
	}
	if t.ErrorBoxes > 0 {
		line += fmt.Sprintf(" (%d with an error)", t.ErrorBoxes)
	}
	line += fmt.Sprintf(", %d sessions, tokens today %s, tokens 7d %s, est. cost 7d %s",
		t.Sessions, tokensOf(t.Usage, true), tokensOf(t.Usage, false), costOf(t.Usage))
	if t.WithoutUsage > 0 {
		line += fmt.Sprintf(", %d without usage data", t.WithoutUsage)
	}
	para(&b, md, line)

	rows := make([][]string, 0, len(v.Boxes))
	for _, x := range v.Boxes {
		name := x.Box
		if x.Local {
			name += " (local)"
		}
		fresh := "fresh"
		if x.Stale {
			fresh = "stale"
		}
		if x.Error != "" {
			rows = append(rows, []string{name, x.Profile, na, "error: " + x.Error, na, "-", na, na, na, "-"})
			continue
		}
		high := "-"
		if x.SecurityRunAt == nil {
			high = na // never probed: unknown, not clean
		}
		if n := max(x.SecurityHigh, x.HighSignals); n > 0 {
			high = fmt.Sprintf("%d", n)
			if x.HighSignals > 0 {
				high += fmt.Sprintf(" (%d new)", x.HighSignals)
			}
		}
		rows = append(rows, []string{name, x.Profile, ago(x.TakenAt, now), fresh,
			fmt.Sprintf("%d", x.Sessions), statusMix(x.ByStatus),
			tokensOf(x.Usage, true), tokensOf(x.Usage, false), costOf(x.Usage), high})
	}
	writeTable(&b, md, []string{"box", "profile", "age", "freshness", "sessions", "status", "tokens today", "tokens 7d", "est. cost 7d", "high"}, rows)

	if len(v.Problems) > 0 {
		b.WriteString("\n")
		heading(&b, md, "Unreadable snapshots")
		prob := make([][]string, 0, len(v.Problems))
		for _, p := range v.Problems {
			prob = append(prob, []string{p.File, p.Reason})
		}
		writeTable(&b, md, []string{"file", "reason"}, prob)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func heading(b *strings.Builder, md bool, title string) {
	if md {
		fmt.Fprintf(b, "## %s\n\n", title)
		return
	}
	fmt.Fprintln(b, title)
}

func para(b *strings.Builder, md bool, line string) {
	if md {
		fmt.Fprintf(b, "%s\n\n", line)
		return
	}
	fmt.Fprintln(b, line)
}

// writeTable writes a tab-aligned text table or a Markdown table. Cells
// are cleaned; Markdown cells have "|" escaped.
func writeTable(b *strings.Builder, md bool, header []string, rows [][]string) {
	clean := func(cells []string) []string {
		out := make([]string, len(cells))
		for i, c := range cells {
			c = termtext.Clean(c)
			if md {
				c = strings.ReplaceAll(c, "|", `\|`)
			}
			if c == "" {
				c = "-"
			}
			out[i] = c
		}
		return out
	}
	if md {
		fmt.Fprintf(b, "| %s |\n", strings.Join(header, " | "))
		fmt.Fprintf(b, "|%s\n", strings.Repeat(" --- |", len(header)))
		for _, r := range rows {
			fmt.Fprintf(b, "| %s |\n", strings.Join(clean(r), " | "))
		}
		b.WriteString("\n")
		return
	}
	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.ToUpper(strings.Join(header, "\t")))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(clean(r), "\t"))
	}
	_ = tw.Flush()
}

func statusMix(counts []StatusCount) string {
	var parts []string
	for _, c := range counts {
		if c.Sessions > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.Sessions, c.Status))
		}
	}
	return strings.Join(parts, ", ")
}

func window(u Usage, today bool) *Tokens {
	if !u.Known {
		return nil
	}
	if today {
		return u.Today
	}
	return u.Last7
}

func tokensOf(u Usage, today bool) string {
	w := window(u, today)
	if w == nil {
		return na
	}
	return compact(satAdd(w.Input, w.Output))
}

// costOf is the 7-day estimated cost; "+unpriced" (or "unpriced" alone)
// flags tokens of models with no known price, never shown as $0.
func costOf(u Usage) string {
	w := window(u, false)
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

// ago prints how long before now t was: "<1m", "12m", "3h", "2d", or
// "future" for a time more than a minute ahead (clock skew).
func ago(t, now time.Time) string {
	if t.IsZero() {
		return na
	}
	d := now.Sub(t)
	switch {
	case d < -time.Minute:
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
