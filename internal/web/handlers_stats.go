package web

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// StatsSource builds the stats record of the server's profile, read-only,
// the same record `agent-deck stats --json` prints. It must not probe the
// host or write anything. live holds the statuses /api/menu shows, by
// session id (nil when the menu could not be loaded): the record shows
// them instead of the stored ones, which go stale when nothing writes the
// observed status back (web --no-tui with no TUI or notify daemon).
type StatsSource func(ctx context.Context, filter stats.Filter, live map[string]stats.LiveStatus) (*stats.Report, error)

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
	report, err := s.statsSource(r.Context(), filter, s.menuLiveStatuses())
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

// menuLiveStatuses returns the status and substate of every session as
// /api/menu reports them: the same snapshot load and hook overlay, so no
// tmux beyond what a menu refresh runs. Nil when the menu cannot be loaded;
// the record then shows the stored statuses.
func (s *Server) menuLiveStatuses() map[string]stats.LiveStatus {
	if s.menuData == nil {
		return nil
	}
	snapshot, err := s.menuData.LoadMenuSnapshot()
	if err != nil || snapshot == nil {
		if err != nil {
			slog.Warn("api_stats_menu_status_failed", slog.String("error", err.Error()))
		}
		return nil
	}
	refreshSnapshotHookStatuses(snapshot, s.hookStatusLoader)
	live := make(map[string]stats.LiveStatus, len(snapshot.Items))
	for _, item := range snapshot.Items {
		if item.Type != MenuItemTypeSession || item.Session == nil || item.Session.ID == "" {
			continue
		}
		live[item.Session.ID] = stats.LiveStatus{Status: string(item.Session.Status), Substate: item.Session.Substate}
	}
	return live
}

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
	d, err := stats.ParseSince(q.Get("since"))
	if err != nil {
		return f, fmt.Errorf("since: %w", err)
	}
	f.Since = d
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
