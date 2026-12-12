package costs

import (
	"fmt"
	"sort"
	"time"
)

// UsageDim names what UsageBy groups tokens by.
type UsageDim string

const (
	DimProject UsageDim = "project"
	DimAccount UsageDim = "account"
	DimModel   UsageDim = "model"
	DimSession UsageDim = "session"
)

// UsageTotal is the token use of one project, account, model or session.
// Tokens are always counted; CostMicrodollars is an estimate at API list
// prices and covers only the tokens of priced models (UnpricedTokens counts
// the rest), so an unknown model never shows as a fake $0.
type UsageTotal struct {
	Key              string `json:"key"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	Messages         int64  `json:"messages"`
	CostMicrodollars int64  `json:"estimated_cost_microdollars"`
	UnpricedTokens   int64  `json:"unpriced_tokens"`
	Sessions         int64  `json:"sessions"`
}

// TotalTokens is input + output + cache read + cache write.
func (u UsageTotal) TotalTokens() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// BillableTokens is input + output + cache write: the tokens that are not
// cheap cache hits (the measure most limit dashboards track).
func (u UsageTotal) BillableTokens() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheWriteTokens
}

// The SQL key of each dimension. Rows written by the Stop hook before a
// transcript scan carry no project or account: fall back to the deck
// session's project, else "(unknown)".
const (
	keyProject = `COALESCE(NULLIF(ce.project_path, ''), NULLIF(i.project_path, ''), '(unknown)')`
	keyAccount = `COALESCE(NULLIF(ce.account, ''), '(unknown)')`
	keyModel   = `COALESCE(NULLIF(ce.model, ''), '(unknown)')`
	keySession = `COALESCE(NULLIF(i.title, ''), ce.session_id)`
)

// Both queries take the since bound twice: (”, ”) means all time.
const (
	usageFromWhere = `
		FROM cost_events ce LEFT JOIN instances i ON i.id = ce.session_id
		WHERE (? = '' OR ce.timestamp >= ?)`
	totalsSelect = `
		SELECT `
	totalsCols = ` AS k, ce.model,
			COALESCE(SUM(ce.input_tokens), 0), COALESCE(SUM(ce.output_tokens), 0),
			COALESCE(SUM(ce.cache_read_tokens), 0), COALESCE(SUM(ce.cache_write_tokens), 0),
			COUNT(*), COALESCE(SUM(ce.cost_microdollars), 0)` + usageFromWhere + `
		GROUP BY k, ce.model`
	sessionsCols = ` AS k,
			COUNT(DISTINCT ` + conversationID + `)` + usageFromWhere + `
		GROUP BY k`
	// pairsCols lists each distinct (key, conversation) pair, so session
	// counts stay distinct when UsageByAliased folds keys together.
	pairsCols = ` AS k, ` + conversationID + usageFromWhere + `
		GROUP BY k, ` + conversationID
	conversationID = `CASE WHEN ce.harness_session_id != '' THEN ce.harness_session_id ELSE ce.session_id END`
)

// usageQueries is the fixed table of queries per dimension. A dimension
// only selects a whole constant query; no input is ever spliced into SQL.
var usageQueries = map[UsageDim]struct{ totals, sessions, pairs string }{
	DimProject: {totalsSelect + keyProject + totalsCols, totalsSelect + keyProject + sessionsCols, totalsSelect + keyProject + pairsCols},
	DimAccount: {totalsSelect + keyAccount + totalsCols, totalsSelect + keyAccount + sessionsCols, totalsSelect + keyAccount + pairsCols},
	DimModel:   {totalsSelect + keyModel + totalsCols, totalsSelect + keyModel + sessionsCols, totalsSelect + keyModel + pairsCols},
	DimSession: {totalsSelect + keySession + totalsCols, totalsSelect + keySession + sessionsCols, totalsSelect + keySession + pairsCols},
}

// UsageBy returns token totals per dim for events at or after since (zero
// since means all), largest total first. The cost is recomputed from the
// pricer per model so the flag for unpriced tokens is exact.
func (s *Store) UsageBy(dim UsageDim, since time.Time, pricer *Pricer) ([]UsageTotal, error) {
	return s.UsageByAliased(dim, since, pricer, nil)
}

// UsageByAliased is UsageBy with stored keys renamed first: a row whose
// key is in aliases counts under aliases[key] (an account an older version
// named after its dir, folded into its slot). Session counts stay distinct
// across the folded keys.
func (s *Store) UsageByAliased(dim UsageDim, since time.Time, pricer *Pricer, aliases map[string]string) ([]UsageTotal, error) {
	q, ok := usageQueries[dim]
	if !ok {
		return nil, fmt.Errorf("unknown usage dimension %q", dim)
	}
	bound := ""
	if !since.IsZero() {
		bound = since.UTC().Format(time.RFC3339)
	}
	args := []any{bound, bound}
	rows, err := s.db.Query(q.totals, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	byKey := map[string]*UsageTotal{}
	for rows.Next() {
		var k, model string
		var in, out, cr, cw, n, stored int64
		if err := rows.Scan(&k, &model, &in, &out, &cr, &cw, &n, &stored); err != nil {
			return nil, err
		}
		if to, ok := aliases[k]; ok {
			k = to
		}
		t := byKey[k]
		if t == nil {
			t = &UsageTotal{Key: k}
			byKey[k] = t
		}
		t.InputTokens += in
		t.OutputTokens += out
		t.CacheReadTokens += cr
		t.CacheWriteTokens += cw
		t.Messages += n
		if pricer != nil {
			if _, ok := pricer.GetPrice(model); ok {
				t.CostMicrodollars += pricer.ComputeCost(model, in, out, cr, cw)
			} else {
				t.UnpricedTokens += in + out + cr + cw
			}
		} else {
			t.CostMicrodollars += stored
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(aliases) == 0 {
		if err := s.fillSessionCounts(q.sessions, args, byKey); err != nil {
			return nil, err
		}
	} else if err := s.fillAliasedSessionCounts(q.pairs, args, aliases, byKey); err != nil {
		return nil, err
	}
	out := make([]UsageTotal, 0, len(byKey))
	for _, t := range byKey {
		out = append(out, *t)
	}
	sortUsage(out)
	return out, nil
}

// sortUsage orders rows largest total first, then by key.
func sortUsage(out []UsageTotal) {
	sort.Slice(out, func(a, b int) bool {
		if out[a].TotalTokens() != out[b].TotalTokens() {
			return out[a].TotalTokens() > out[b].TotalTokens()
		}
		return out[a].Key < out[b].Key
	})
}

// fillAliasedSessionCounts sets the distinct conversations behind each key
// after renaming keys by aliases. query is one of the constant pairs
// queries.
func (s *Store) fillAliasedSessionCounts(query string, args []any, aliases map[string]string, byKey map[string]*UsageTotal) error {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]map[string]bool{}
	for rows.Next() {
		var k, conv string
		if err := rows.Scan(&k, &conv); err != nil {
			return err
		}
		if to, ok := aliases[k]; ok {
			k = to
		}
		if seen[k] == nil {
			seen[k] = map[string]bool{}
		}
		seen[k][conv] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for k, convs := range seen {
		if t := byKey[k]; t != nil {
			t.Sessions = int64(len(convs))
		}
	}
	return nil
}

// fillSessionCounts sets the distinct conversations behind each key. query
// is one of the constant usageQueries.
func (s *Store) fillSessionCounts(query string, args []any, byKey map[string]*UsageTotal) error {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return err
		}
		if t := byKey[k]; t != nil {
			t.Sessions = n
		}
	}
	return rows.Err()
}

// FormatTokens renders a token count compactly: 950, 12.3K, 4.56M, 1.20B.
func FormatTokens(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return fmt.Sprintf("%d", n)
}
