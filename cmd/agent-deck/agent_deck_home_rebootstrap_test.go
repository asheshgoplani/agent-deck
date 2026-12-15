package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// isolateDeckDirs gives the test a throwaway HOME and XDG_CACHE_HOME (the
// default deck's cache, where the launchd pending marker lives) and returns
// that default cache dir.
func isolateDeckDirs(t *testing.T) (defaultCache string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	xdgCache := filepath.Join(home, "xdg-cache")
	t.Setenv("XDG_CACHE_HOME", xdgCache)
	return filepath.Join(xdgCache, agentpaths.AppDirName)
}

// An update run from a custom AGENT_DECK_HOME replaces the shared binary, so
// it must still re-register the com.agentdeck.* agents that run it: launchd
// refuses an agent whose program file was replaced until it is
// re-registered, and the default deck has no record that it should. The
// re-registration only boots out and bootstraps the plists already on disk,
// so nothing of the custom home reaches them.
func TestAgentDeckHome_UpdateRebootstrapsDefaultDeckLaunchAgents(t *testing.T) {
	isolateDeckDirs(t)
	for _, value := range []string{"", t.TempDir()} {
		t.Setenv(agentpaths.HomeEnv, value)
		called := false
		orig := rebootstrapLaunchAgentsSeam
		rebootstrapLaunchAgentsSeam = func(update.RebootstrapOptions) (update.RebootstrapResult, error) {
			called = true
			return update.RebootstrapResult{}, nil
		}
		out := captureStdout(t, func() {
			if err := rebootstrapLaunchAgentsOn("darwin", slog.Default()); err != nil {
				t.Errorf("rebootstrapLaunchAgentsOn: %v", err)
			}
		})
		rebootstrapLaunchAgentsSeam = orig
		if !called {
			t.Fatalf("%s=%q: launch agents running the replaced binary were not re-registered (output %q)", agentpaths.HomeEnv, value, out)
		}
		if strings.Contains(out, "Skipped") {
			t.Fatalf("%s=%q: output still reports a skip: %q", agentpaths.HomeEnv, value, out)
		}
	}
}

// A pending marker (an agent a run deferred or could not bring back) is
// host-wide state about the default deck's agents: a run from a custom
// AGENT_DECK_HOME must find it in the default deck's cache and drain it,
// never look for it inside the custom home and silently drop it.
func TestAgentDeckHome_DrainFindsDefaultDeckPendingMarker(t *testing.T) {
	defaultCache := isolateDeckDirs(t)
	if err := os.MkdirAll(defaultCache, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := `{"labels":["com.agentdeck.web"],"updated_at":"2026-12-15T10:00:00Z"}`
	if err := os.WriteFile(filepath.Join(defaultCache, update.PendingRebootstrapFileName), []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	custom := t.TempDir()
	t.Setenv(agentpaths.HomeEnv, custom)

	called := false
	orig := drainPendingRebootstrapSeam
	drainPendingRebootstrapSeam = func(update.RebootstrapOptions) (update.RebootstrapResult, error) {
		called = true
		return update.RebootstrapResult{}, nil
	}
	t.Cleanup(func() { drainPendingRebootstrapSeam = orig })

	out := captureStdout(t, func() {
		if err := drainPendingLaunchAgentsOn("darwin", slog.Default()); err != nil {
			t.Errorf("drainPendingLaunchAgentsOn: %v", err)
		}
	})
	if !called {
		t.Fatalf("the default deck's pending launch agents were not drained from a custom %s (output %q)", agentpaths.HomeEnv, out)
	}
	if _, err := os.Stat(filepath.Join(custom, update.PendingRebootstrapFileName)); err == nil {
		t.Fatalf("a pending marker appeared inside the custom home %s", custom)
	}
}

// Round-3 review (Fable 4): the pending marker is the default deck's, and
// so is the web service whose sweep child the drain guard protects. A drain
// run from a custom AGENT_DECK_HOME must see a sweep recorded in the default
// deck's cache and defer, not read the custom home's (empty) sweep record
// and boot that service out mid-sweep.
func TestAgentDeckHome_DrainDefersForDefaultDeckSweep(t *testing.T) {
	defaultCache := isolateDeckDirs(t)
	if err := os.MkdirAll(defaultCache, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := `{"labels":["com.agentdeck.web"],"updated_at":"2026-12-15T10:00:00Z"}`
	if err := os.WriteFile(filepath.Join(defaultCache, update.PendingRebootstrapFileName), []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	sweep := fmt.Sprintf(`{"remotes":{},"sweep":{"pid":%d,"started_at":%q,"remotes":["box"]}}`, os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(defaultCache, "remote-versions.json"), []byte(sweep), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentpaths.HomeEnv, t.TempDir())

	called := false
	orig := drainPendingRebootstrapSeam
	drainPendingRebootstrapSeam = func(update.RebootstrapOptions) (update.RebootstrapResult, error) {
		called = true
		return update.RebootstrapResult{}, nil
	}
	t.Cleanup(func() { drainPendingRebootstrapSeam = orig })

	out := captureStdout(t, func() {
		if err := drainPendingLaunchAgentsOn("darwin", slog.Default()); err != nil {
			t.Errorf("drainPendingLaunchAgentsOn: %v", err)
		}
	})
	if called {
		t.Fatalf("drained the default deck's launch agents during its running sweep (output %q)", out)
	}
	if !strings.Contains(out, "deferred") {
		t.Fatalf("output does not report the deferral: %q", out)
	}
}
