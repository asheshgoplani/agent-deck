package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/require"
)

func TestChildrenOfFiltersByParent(t *testing.T) {
	a := &session.Instance{ID: "p"}
	b := &session.Instance{ID: "c1", ParentSessionID: "p"}
	c := &session.Instance{ID: "c2", ParentSessionID: "other"}
	d := &session.Instance{ID: "c3", ParentSessionID: "p"}
	got := childrenOf("p", []*session.Instance{a, b, c, d})
	if len(got) != 2 {
		t.Fatalf("expected 2 children, got %d", len(got))
	}
	if got[0].ID != "c1" || got[1].ID != "c3" {
		t.Fatalf("unexpected children: %v %v", got[0].ID, got[1].ID)
	}
}

func TestSessionChildrenJSONArchived(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newParentFixture()
	f.other.SetArchivedAtThreadSafe(time.Now()) // unrelated, even with --all
	archived := session.NewInstanceWithTool("archived", f.parent.ProjectPath, "claude")
	archived.SetParentWithPath(f.parent.ID, f.parent.ProjectPath)
	archived.SetArchivedAtThreadSafe(time.Now())
	worker := session.NewInstanceWithTool("worker", f.parent.ProjectPath, "claude")
	worker.SetReportsTo(f.parent.ID)
	worker.SetArchivedAtThreadSafe(time.Now())
	require.NoError(t, saveSessionData(newFleetCLIStorage(t), append(f.all, archived, worker), nil))

	list := func(args ...string) map[string]bool {
		t.Helper()
		out := captureStdout(t, func() { handleSessionChildren("", args) })
		var result struct {
			Children []struct {
				ID       string `json:"id"`
				Archived *bool  `json:"archived"`
			} `json:"children"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &result))
		got := make(map[string]bool)
		for _, row := range result.Children {
			require.NotNil(t, row.Archived, "missing archived in %s", out)
			got[row.ID] = *row.Archived
		}
		return got
	}
	require.Equal(t, map[string]bool{f.child.ID: false}, list("--json", f.parent.ID))
	require.Equal(t, map[string]bool{f.child.ID: false, archived.ID: true, worker.ID: true},
		list(f.parent.ID, "--all", "--json"))

	// The follow stream and prompt context supervise the same active fleet.
	rows, err := loadChildRows("", f.parent.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, f.child.ID, rows[0].ID)
	require.Contains(t, renderChildrenContextSummary(f.parent.ID), "[agent-deck fleet] 1 children")
}
