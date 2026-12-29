package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestSessionListLargeFleetKeepsOrderAndRows: a listing past the parallel
// threshold runs its per-session status checks on a pool but still returns one
// row per session, in storage order, each row carrying its own tmux session,
// and the tmux process count stays flat in the number of sessions.
func TestSessionListLargeFleetKeepsOrderAndRows(t *testing.T) {
	const n = 80
	dir := t.TempDir()
	t.Setenv("LIST_BUDGET", dir)
	profile := fmt.Sprintf("_core_list_parallel_rows_%d", time.Now().UnixNano())
	instances := make([]*session.Instance, 0, n)
	var names strings.Builder
	for j := 0; j < n; j++ {
		inst := session.NewInstanceWithTool(fmt.Sprintf("fleet-%03d", j), t.TempDir(), "claude")
		inst.Status = session.StatusWaiting
		instances = append(instances, inst)
		fmt.Fprintln(&names, inst.GetTmuxSession().Name)
	}
	for name, body := range map[string]string{"names": names.String(), "tmux": listBudgetTmux} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Keep synthetic inventory evidence off the real fixture socket.
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	seedStore(t, profile, nil, instances...)

	out, res := Invoke[SessionListOut](context.Background(), testRegistry(t, Deps{}), IDSessionList, SessionListIn{Profile: profile, LiveStatus: true})
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(out.Sessions) != n {
		t.Fatalf("listed %d sessions, want %d", len(out.Sessions), n)
	}
	byID := map[string]*session.Instance{}
	for _, inst := range instances {
		byID[inst.ID] = inst
	}
	stored := loadStore(t, profile)
	for i, row := range out.Sessions {
		if row.ID != stored[i].ID {
			t.Fatalf("row %d is %s, want storage order (%s)", i, row.ID, stored[i].ID)
		}
		if want := byID[row.ID].GetTmuxSession().Name; row.TmuxSession != want {
			t.Fatalf("row %s tmux_session = %q, want %q", row.ID, row.TmuxSession, want)
		}
		if row.Status == "" {
			t.Fatalf("row %s has no status", row.ID)
		}
	}
	if out.Stats == nil || out.Stats.TmuxCalls > 10 {
		t.Fatalf("stats = %+v, want a bounded handful of tmux calls for %d sessions", out.Stats, n)
	}
}
