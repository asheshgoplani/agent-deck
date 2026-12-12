package main

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

func writeHarnessFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

// `stats collect` scans Gemini, Pi and OpenCode sessions too: each
// live session's native record is found from its stored identity, read
// inside that harness's transcript root, and its links land in trace.db
// under the agent-deck session id. Hermes sessions are skipped.
func TestScanLiveSessionLinksAllTranscriptHarnesses(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	project := filepath.Join(home, "src", "proj")
	now := time.Now()

	const gemID = "4d8fcb4d-1111-2222-3333-444455556666"
	writeHarnessFile(t, filepath.Join(session.GetGeminiSessionsDir(project), "session-2026-12-01T10-00-4d8fcb4d.json"),
		`{"sessionId":"`+gemID+`","projectHash":"x","messages":[{"id":"1","timestamp":"2026-12-01T10:00:01.000Z","type":"gemini","content":"opened https://github.com/acme/gem/pull/1"}]}`)
	gem := &session.Instance{ID: "gem-1", Title: "g", Tool: "gemini", ProjectPath: project, Status: session.StatusIdle, CreatedAt: now, GeminiSessionID: gemID}

	pi := &session.Instance{ID: "pi-1", Title: "p", Tool: "pi", ProjectPath: project, Status: session.StatusIdle, CreatedAt: now}
	writeHarnessFile(t, filepath.Join(home, ".pi", "agent-deck", pi.ID, "2026-12-01T00-00-00-000Z_a.jsonl"),
		`{"type":"session","version":3,"id":"pi-a","cwd":"`+project+`"}`+"\n"+
			`{"type":"message","id":"m1","timestamp":"2026-12-01T10:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"see https://github.com/acme/pi/issues/2"}]}}`+"\n")

	storage := filepath.Join(home, ".local", "share", "opencode", "storage")
	writeHarnessFile(t, filepath.Join(storage, "session", "proj1", "ses_X.json"), `{"id":"ses_X"}`)
	writeHarnessFile(t, filepath.Join(storage, "message", "ses_X", "msg_1.json"), `{"id":"msg_1","sessionID":"ses_X","role":"assistant","time":{"created":1764590400000}}`)
	writeHarnessFile(t, filepath.Join(storage, "part", "msg_1", "prt_1.json"), `{"id":"prt_1","messageID":"msg_1","type":"text","text":"https://github.com/acme/oc/pull/4"}`)
	oc := &session.Instance{ID: "oc-1", Title: "o", Tool: "opencode", ProjectPath: project, Status: session.StatusIdle, CreatedAt: now, OpenCodeSessionID: "ses_X"}

	// Hermes keeps every session in one SQLite store and is not scanned.
	writeHarnessFile(t, filepath.Join(home, ".hermes", "state.db"), "store")
	hermes := &session.Instance{ID: "her-1", Title: "h", Tool: "hermes", ProjectPath: project, Status: session.StatusIdle, CreatedAt: now, HermesSessionID: "hs-1"}

	targets := liveLinkTargets([]*session.Instance{gem, pi, hermes, oc})
	var tools []string
	for _, tg := range targets {
		tools = append(tools, tg.tool)
	}
	sort.Strings(tools)
	require.Equal(t, []string{"gemini", "opencode", "pi"}, tools)

	scanned, failed, err := scanLiveSessionLinks(context.Background(), []*session.Instance{gem, pi, hermes, oc}, profileDir)
	require.NoError(t, err)
	require.Equal(t, 3, scanned)
	require.Zero(t, failed)

	st, err := trace.Open(trace.DBPath(profileDir))
	require.NoError(t, err)
	defer st.Close()
	all, err := links.AllLinks(st.DB())
	require.NoError(t, err)
	want := map[string]string{
		"gem-1": "https://github.com/acme/gem/pull/1",
		"pi-1":  "https://github.com/acme/pi/issues/2",
		"oc-1":  "https://github.com/acme/oc/pull/4",
	}
	for id, url := range want {
		require.Len(t, all[id], 1, "session %s", id)
		require.Equal(t, url, all[id][0].URL, "session %s", id)
	}
	require.Empty(t, all["her-1"], "a Hermes session was scanned")
}

// An archived or remote session of these harnesses is never scanned.
func TestLiveLinkTargetsSkipsArchivedAndRemote(t *testing.T) {
	home := t.TempDir()
	seedFleetProfile(t, home)
	project := filepath.Join(home, "src", "proj")
	const gemID = "aaaabbbb-1111-2222-3333-444455556666"
	writeHarnessFile(t, filepath.Join(session.GetGeminiSessionsDir(project), "session-2026-12-01T10-00-aaaabbbb.json"),
		`{"sessionId":"`+gemID+`","messages":[]}`)
	archived := &session.Instance{ID: "a", Tool: "gemini", ProjectPath: project, GeminiSessionID: gemID, ArchivedAt: time.Now()}
	remote := &session.Instance{ID: "r", Tool: "gemini", ProjectPath: project, GeminiSessionID: gemID, SSHHost: "box"}
	live := &session.Instance{ID: "l", Tool: "gemini", ProjectPath: project, GeminiSessionID: gemID}
	targets := liveLinkTargets([]*session.Instance{archived, remote, live})
	require.Len(t, targets, 1)
	require.Equal(t, "l", targets[0].id)
}
