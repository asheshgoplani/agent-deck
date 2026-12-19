package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestNotificationSweep_ReusesTheSweepListing is #3657: with the tmux
// notification bar on, every status sweep ran a `list-clients` client of its
// own to find the attached session, right after the sweep's batched listing
// had already listed the clients. The bar now reads that listing, so a quiet
// sweep starts one tmux listing client, not two.
func TestNotificationSweep_ReusesTheSweepListing(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls")
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeListingTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TMUX_LOG", logPath)
	socket := fmt.Sprintf("notif-sweep-%d", os.Getpid())
	prior := tmux.DefaultSocketName()
	tmux.SetDefaultSocketName(socket)
	t.Cleanup(func() { tmux.SetDefaultSocketName(prior) })

	ctx, cancel := context.WithCancel(context.Background())
	pm := tmux.NewPipeManager(ctx, nil)
	priorPM := tmux.GetPipeManager()
	tmux.SetPipeManager(pm)
	t.Cleanup(func() {
		tmux.SetPipeManager(priorPM)
		pm.Close()
		cancel()
	})

	h := &Home{
		liveSet:                 newPipeLiveSet(livePipeLRUCapacity),
		manageTmuxNotifications: true,
		notificationsEnabled:    true,
		notificationManager:     session.NewNotificationManager(6, false, false),
		boundKeys:               map[string]string{},
	}
	h.instances = append(h.instances, &session.Instance{ID: "quiet", Tool: "shell", Status: session.StatusIdle})

	_ = tmux.IsServerAlive()
	// The first sweep sets the (empty) bar; the quiet sweeps after it
	// change nothing.
	h.backgroundStatusUpdate()
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	const sweeps = 3
	for i := 0; i < sweeps; i++ {
		// Sweeps run every 2 s: each one takes a listing of its own.
		time.Sleep(tmux.PollCacheReuseAge + 100*time.Millisecond)
		h.backgroundStatusUpdate()
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var listings []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		// Only this test's server: goroutines of earlier tests in the
		// package can still run tmux through the fake on PATH.
		if !strings.Contains(line, "-L "+socket+" ") {
			continue
		}
		if strings.Contains(line, "list-windows") || strings.Contains(line, "list-panes") || strings.Contains(line, "list-clients") {
			listings = append(listings, line)
		}
	}
	if len(listings) != sweeps {
		t.Fatalf("%d quiet sweeps with the notification bar on started %d tmux listing clients, want %d:\n%s",
			sweeps, len(listings), sweeps, strings.Join(listings, "\n"))
	}
}
