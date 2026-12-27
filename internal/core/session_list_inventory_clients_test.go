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

// TestSessionListAsksEachSocketForItsInventoryWithOneClient guards the tmux
// clients of one `list --json` pass: the stopped rows' session listing, the
// session and pane cache warm-up and the viewer listing are one tmux client
// per socket (`list-sessions ; list-windows -a ; list-panes -a ;
// list-clients`), not one client each. Every client costs a fork, an exec
// and a server connection.
func TestSessionListAsksEachSocketForItsInventoryWithOneClient(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LIST_BUDGET", dir)
	profile := fmt.Sprintf("_core_list_inventory_%d", time.Now().UnixNano())
	var instances []*session.Instance
	var names strings.Builder
	for j := 0; j < 3; j++ {
		inst := session.NewInstanceWithTool(fmt.Sprintf("inventory-%d", j), t.TempDir(), "claude")
		inst.Status = session.StatusWaiting
		instances = append(instances, inst)
		fmt.Fprintln(&names, inst.GetTmuxSession().Name)
	}
	// A stopped row whose tmux session is gone: only the session listing
	// decides it.
	stopped := session.NewInstanceWithTool("inventory-stopped", t.TempDir(), "claude")
	stopped.Status = session.StatusStopped
	instances = append(instances, stopped)
	if err := os.WriteFile(filepath.Join(dir, "names"), []byte(names.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(listBudgetTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	// Keep synthetic inventory evidence off the real fixture socket.
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	seedStore(t, profile, nil, instances...)

	out, res := Invoke[SessionListOut](context.Background(), testRegistry(t, Deps{}), IDSessionList, SessionListIn{Profile: profile, LiveStatus: true})
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(out.Sessions) != len(instances) {
		t.Fatalf("listed %d sessions, want %d", len(out.Sessions), len(instances))
	}
	for _, row := range out.Sessions {
		switch {
		case row.ID == stopped.ID:
			if row.StatusSource != "cached" || row.Status != string(session.StatusStopped) {
				t.Errorf("stopped row: status %q source %q, want stopped from the stored row", row.Status, row.StatusSource)
			}
		case row.StatusSource != "live":
			t.Errorf("row %s: status source %q, want live", row.Title, row.StatusSource)
		}
		if row.Viewers == nil {
			t.Errorf("row %s: viewers unknown, want the (empty) listing", row.Title)
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var inventory []string
	for _, call := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		// The frame-key listing of the batched capture (list-panes with
		// #{window_active}) is not part of the inventory.
		if strings.Contains(call, "list-sessions") || strings.Contains(call, "list-windows") ||
			strings.Contains(call, "list-clients") || strings.Contains(call, "#{pane_current_command}") {
			inventory = append(inventory, call)
		}
	}
	if len(inventory) != 1 {
		t.Fatalf("one list pass started %d inventory tmux clients, want 1:\n%s", len(inventory), strings.Join(inventory, "\n"))
	}
	for _, cmd := range []string{"list-sessions", "list-windows", "list-panes", "list-clients"} {
		if !strings.Contains(inventory[0], cmd) {
			t.Errorf("the inventory client does not run %s: %s", cmd, inventory[0])
		}
	}
}
