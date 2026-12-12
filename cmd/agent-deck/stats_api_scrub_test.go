package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// GET /api/stats, wired as the web command wires it (buildStatsReport),
// serves the scrubbed record: a key-shaped value stored in a session's
// group, branch or project path never reaches the response.
func TestAPIStatsServesScrubbedRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	gh := "ghp_" + strings.Repeat("Q7w8E9r0T1", 3) + "y2U3i4"
	project := filepath.Join(home, "proj-"+gh)
	require.NoError(t, os.MkdirAll(project, 0o700))
	storage, err := session.NewStorageWithProfile("default")
	require.NoError(t, err)
	inst := &session.Instance{ID: "api-1", Title: "plain title", Tool: "claude", ProjectPath: project,
		GroupPath: "work/" + gh, Status: session.StatusIdle, CreatedAt: time.Now()}
	instances := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	storage.Close()

	srv := web.NewServer(web.Config{ListenAddr: "127.0.0.1:0", Token: "tok"})
	srv.SetStatsSource(func(ctx context.Context, filter stats.Filter, _ map[string]stats.LiveStatus) (*stats.Report, error) {
		return buildStatsReport(ctx, "default", filter, time.Now(), nil, nil)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/stats", nil)
	req.Host = "localhost"
	req.Header.Set("Authorization", "Bearer tok")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	body := rr.Body.String()
	require.Contains(t, body, `"api-1"`)
	require.NotContains(t, body, gh, "planted token reached /api/stats")
	require.Contains(t, body, "[redacted]")
}
