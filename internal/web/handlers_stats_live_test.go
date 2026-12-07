package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// GET /api/stats shows the status /api/menu shows: with only `web --no-tui`
// running nothing writes the observed status back to state.db, so the
// stored one is stale. The handler hands the menu snapshot's statuses to
// the record builder (no tmux of its own).
func TestAPIStatsUsesMenuStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := statstest.WriteFixture(path, statstest.FixtureOptions{}); err != nil {
		t.Fatal(err)
	}
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })

	// Stored: s-alpha waiting. Live (what /api/menu shows): idle.
	menu := &fakeMenuDataLoader{snapshot: &MenuSnapshot{Items: []MenuItem{
		{Type: MenuItemTypeSession, Session: &MenuSession{ID: "s-alpha", Tool: "claude", Status: session.StatusIdle}},
	}}}
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: "secret", MenuData: menu})
	srv.SetStatsSource(func(ctx context.Context, filter stats.Filter, live map[string]stats.LiveStatus) (*stats.Report, error) {
		return stats.Build(ctx, stats.Options{DB: ro.DB(), Profile: "default", Now: statstest.Now,
			Location: time.UTC, Filter: filter, LiveStatus: live})
	})

	req := newLocalRequest(http.MethodGet, "/api/stats", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/stats = %d: %s", rr.Code, rr.Body.String())
	}
	var r stats.Report
	if err := json.Unmarshal(rr.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	for _, s := range r.Sessions {
		if s.ID == "s-alpha" {
			if s.Status != "idle" {
				t.Fatalf("/api/stats s-alpha status = %q, /api/menu says idle", s.Status)
			}
			return
		}
	}
	t.Fatalf("s-alpha not in /api/stats: %s", rr.Body.String())
}
