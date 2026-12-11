package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// fakeListingTmux answers tmux listings, alone or chained with ";" in one
// client, and logs each client's argv on one line. display-message -p
// prints its text, as tmux does.
const fakeListingTmux = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
while [ $# -gt 0 ]; do
	case "$1" in
	-u) shift ;;
	-L|-S) shift 2 ;;
	*) break ;;
	esac
done
cmd=""
while [ $# -gt 0 ]; do
	a="$1"
	shift
	if [ "$a" = ";" ]; then cmd=""; continue; fi
	if [ -z "$cmd" ]; then
		cmd="$a"
		case "$cmd" in
		list-windows) printf 'agentdeck_quiet|1700000000|0|@1|main\n' ;;
		list-panes)
			case "$*" in
			*window_activity*) printf 'agentdeck_quiet|1700000000|bash|0|0|0|bash\n' ;;
			*) printf 'agentdeck_quiet|bash|0|0|0|bash\n' ;;
			esac
			;;
		list-sessions) printf 'agentdeck_quiet\n' ;;
		esac
		continue
	fi
	if [ "$cmd" = display-message ] && [ "$a" = -p ]; then
		printf '%s\n' "$1"
		shift
	fi
done
exit 0
`

// TestHeadlessPollWindow_OneTmuxListingPerWindow is the #3419 follow-up: a
// headless web server holds no control pipe, so its 2 s status sweep and its
// 500 ms live-pipe reconciler listed tmux on their own — list-windows and
// list-panes per sweep plus list-clients per reconcile, six clients per 2 s
// window, about 3.6 a second with the web menu pass at 55 sessions. One
// batched listing now serves the whole window.
func TestHeadlessPollWindow_OneTmuxListingPerWindow(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeListingTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TMUX_LOG", logPath)
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName(fmt.Sprintf("headless-poll-%d", os.Getpid()))
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })

	// A pipe manager with no pipe, as in a headless web server.
	ctx, cancel := context.WithCancel(context.Background())
	pm := tmux.NewPipeManager(ctx, nil)
	priorPM := tmux.GetPipeManager()
	tmux.SetPipeManager(pm)
	t.Cleanup(func() {
		tmux.SetPipeManager(priorPM)
		pm.Close()
		cancel()
	})

	h := &Home{liveSet: newPipeLiveSet(livePipeLRUCapacity)}
	h.instances = append(h.instances, &session.Instance{ID: "quiet", Tool: "shell", Status: session.StatusIdle})

	// Warm the server-alive probe so it does not land in the window.
	_ = tmux.IsServerAlive()
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// One 2 s window: one status sweep, four reconciler ticks.
	h.backgroundStatusUpdate()
	for i := 0; i < 4; i++ {
		h.reconcileLivePipes()
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var listings []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.Contains(line, "list-windows") || strings.Contains(line, "list-panes") || strings.Contains(line, "list-clients") {
			listings = append(listings, line)
		}
	}
	if len(listings) != 1 {
		t.Fatalf("headless sweep + 4 reconciles started %d tmux listing clients, want 1:\n%s", len(listings), strings.Join(listings, "\n"))
	}
	for _, sub := range []string{"list-windows", "list-panes", "list-clients"} {
		if !strings.Contains(listings[0], sub) {
			t.Fatalf("the batched listing lacks %s: %s", sub, listings[0])
		}
	}
	if info, ok := tmux.GetCachedPaneInfo("agentdeck_quiet"); !ok || info.CurrentCommand != "bash" {
		t.Fatalf("pane cache after the batched listing = %+v,%v, want bash", info, ok)
	}
}
