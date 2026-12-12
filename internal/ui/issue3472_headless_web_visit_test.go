package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// #3472, end to end in the reporter's setup (`web --no-tui`): a Claude
// session finished its turn (Stop hook on disk) while its stored status still
// says running, because headless nothing rewrites it. The web shows it
// waiting; opening it must turn it idle in the web's next session list.

func seedHeadlessWaitingSession(t *testing.T, stopAgo time.Duration) (profile, id string, db *statedb.StateDB) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	if os.Getenv("AGENT_DECK_TEST_HOME_ISOLATED") != "1" || os.Getenv("AGENT_DECK_TEST_ISOLATED") != "1" {
		t.Skip("needs the isolated HOME and tmux dir from TestMain")
	}
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "1")

	suffix := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000)
	profile = "issue3472-" + suffix
	socket := "issue3472" + suffix
	id = "issue3472-" + suffix

	path, err := session.GetDBPathForProfile(profile)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	db, err = statedb.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Migrate())
	prev := statedb.GetGlobal()
	statedb.SetGlobal(db)
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	project := t.TempDir()
	row := &statedb.InstanceRow{
		ID: id, Title: "headless visit", ProjectPath: project, GroupPath: "my-sessions",
		Tool: "claude", Status: string(session.StatusRunning), TmuxSession: "agentdeck_" + id,
		TmuxSocketName: socket, CreatedAt: time.Now().Add(-time.Hour), ToolData: json.RawMessage(`{}`),
	}
	require.NoError(t, db.SaveInstance(row))

	hook, _ := json.Marshal(map[string]any{"status": "waiting", "event": "Stop", "cwd": project, "ts": time.Now().Add(-stopAgo).Unix()})
	hookPath := filepath.Join(session.GetHooksDir(), id+".json")
	require.NoError(t, os.MkdirAll(filepath.Dir(hookPath), 0o700))
	require.NoError(t, os.WriteFile(hookPath, hook, 0o600))
	t.Cleanup(func() { _ = os.Remove(hookPath) })

	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })
	out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", row.TmuxSession, "sleep", "300").CombinedOutput()
	require.NoError(t, err, "tmux new-session: %s", out)
	prevSocket := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName(socket)
	t.Cleanup(func() { tmux.SetDefaultSocketName(prevSocket) })
	return profile, id, db
}

func headlessWebServer(t *testing.T, profile string, cfg web.Config) *web.Server {
	t.Helper()
	cfg.ListenAddr, cfg.Profile = "127.0.0.1:0", profile
	srv := web.NewServer(cfg)
	h := NewHome()
	if h.storageWatcher != nil {
		_ = h.storageWatcher.Close()
		h.storageWatcher = nil
	}
	h.headless = true
	srv.SetMutator(NewWebMutator(h))
	return srv
}

func webListedStatus(t *testing.T, srv *web.Server, id string) session.Status {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	req.Host = "localhost"
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var resp struct {
		Sessions []struct {
			ID     string         `json:"id"`
			Status session.Status `json:"status"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	for _, s := range resp.Sessions {
		if s.ID == id {
			return s.Status
		}
	}
	t.Fatalf("session %s not listed: %s", id, rr.Body.String())
	return ""
}

func webVisit(t *testing.T, srv *web.Server, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/acknowledge", nil)
	req.Host = "localhost"
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func TestIssue3472_HeadlessWebVisitTurnsIdle(t *testing.T) {
	profile, id, _ := seedHeadlessWaitingSession(t, 30*time.Second)
	srv := headlessWebServer(t, profile, web.Config{WebMutations: true})
	require.Equal(t, session.StatusWaiting, webListedStatus(t, srv, id), "precondition: the web shows the finished turn as waiting")

	rr := webVisit(t, srv, id)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), `"acknowledged":true`)

	require.Equal(t, session.StatusIdle, webListedStatus(t, srv, id), "the visit did not stick: the session is still waiting")
}

func TestIssue3472_HeadlessReadOnlyVisitStaysWaiting(t *testing.T) {
	profile, id, db := seedHeadlessWaitingSession(t, 30*time.Second)
	srv := headlessWebServer(t, profile, web.Config{ReadOnly: true})
	require.Equal(t, session.StatusWaiting, webListedStatus(t, srv, id))

	rr := webVisit(t, srv, id)
	require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	require.Equal(t, session.StatusWaiting, webListedStatus(t, srv, id))
	rows, err := db.ReadAllStatuses()
	require.NoError(t, err)
	require.False(t, rows[id].Acknowledged, "a read-only viewer wrote the seen mark")
	require.Equal(t, string(session.StatusRunning), rows[id].Status, "a read-only viewer wrote the status")
}
