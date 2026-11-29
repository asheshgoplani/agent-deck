package ui

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// RS-3: a startup snapshot saved by an older build holds remote rows as the
// remote sent them. They pass the same gate as a live fetch: a malformed ID
// drops the row, every printable field is cleaned.
func TestRemoteSessionsCache_SnapshotRowsPassTheRemoteGate(t *testing.T) {
	h := &Home{}
	h.applyRemoteSessionsSnapshot(remoteSessionsCache{
		SavedAt: time.Now(),
		Sessions: map[string][]session.RemoteSessionInfo{
			"box": {
				{ID: "abc​", Title: "zero-width id"},
				{ID: "good-1", Title: "t\x1b]52;c;cHduZWQ=\aitle", Tool: "claude\x1b[2J", Status: "running‮"},
			},
		},
	})
	rows := h.remoteSessions["box"]
	if len(rows) != 1 || rows[0].ID != "good-1" {
		t.Fatalf("rows = %+v, want only good-1", rows)
	}
	if r := rows[0]; r.Title != "title" || r.Tool != "claude" || r.Status != "running" || r.RemoteName != "box" {
		t.Fatalf("row not cleaned: %+v", r)
	}
}
