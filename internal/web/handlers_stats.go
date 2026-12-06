package web

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// StatsSource builds the stats record of the server's profile, read-only,
// the same record `agent-deck stats --json` prints. It must not probe the
// host or write anything.
type StatsSource func(ctx context.Context, filter stats.Filter) (*stats.Report, error)

// SetStatsSource injects the stats record builder behind GET /api/stats.
func (s *Server) SetStatsSource(src StatsSource) {
	s.statsSource = src
}

// handleStats serves GET /api/stats: the agent-deck.stats/v1 record as
// JSON, behind the same auth as /api/costs/*. Query parameters mirror the
// CLI filters: tool, group, account, status (comma-separated), all
// (include archived) and since (30m, 24h, 7d). Read-only: it never runs the
// security probes (stats security does), so the security block is what the
// last probe run stored.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if !s.authorizeRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
		return
	}
	if s.statsSource == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "stats not available")
		return
	}
	filter, err := statsFilterFromQuery(r)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	report, err := s.statsSource(r.Context(), filter)
	if err != nil {
		slog.Warn("api_stats_build_failed", slog.String("error", err.Error()))
		writeAPIError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to build stats")
		return
	}
	var buf bytes.Buffer
	if err := stats.Render(&buf, report, "sessions", stats.FormatJSON); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to encode stats")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// maxStatsSinceDays bounds since=Nd as the CLI does (100 years).
const maxStatsSinceDays = 36500

// statsFilterFromQuery reads the CLI's filters from the query string.
func statsFilterFromQuery(r *http.Request) (stats.Filter, error) {
	q := r.URL.Query()
	f := stats.Filter{
		Tools:    splitStatsList(q.Get("tool")),
		Groups:   splitStatsList(q.Get("group")),
		Accounts: splitStatsList(q.Get("account")),
		Statuses: splitStatsList(q.Get("status")),
	}
	switch v := strings.TrimSpace(q.Get("all")); v {
	case "", "0", "false":
	case "1", "true":
		f.IncludeArchived = true
	default:
		return f, fmt.Errorf("all must be true or false")
	}
	if v := strings.TrimSpace(q.Get("since")); v != "" {
		var d time.Duration
		if days, ok := strings.CutSuffix(v, "d"); ok {
			n, err := strconv.Atoi(days)
			if err != nil || n <= 0 || n > maxStatsSinceDays {
				return f, fmt.Errorf("invalid since %q (use 30m, 24h or 7d)", v)
			}
			d = time.Duration(n) * 24 * time.Hour
		} else {
			parsed, err := time.ParseDuration(v)
			if err != nil {
				return f, fmt.Errorf("invalid since %q (use 30m, 24h or 7d)", v)
			}
			d = parsed
		}
		if d <= 0 {
			return f, fmt.Errorf("since %q must be positive", v)
		}
		f.Since = d
	}
	return f, nil
}

func splitStatsList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func init() {
	registerFeatureRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("/api/stats", s.handleStats)
	})
}
