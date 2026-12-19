package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// Host-wide singletons (conductor bridge, heartbeat and notifier units, the
// standing-orders timer, the update timer) are default-deck-only: from a
// deck run with AGENT_DECK_HOME the commands that manage them refuse and
// write nothing, and the automatic paths do nothing.

// recordingServiceManagerDir writes systemctl, launchctl and loginctl
// stubs into a new dir that append their argv to the returned log and
// fail. The caller puts the dir first on PATH.
func recordingServiceManagerDir(t *testing.T) (dir, logPath string) {
	t.Helper()
	dir = t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	for _, name := range []string{"systemctl", "launchctl", "loginctl"} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + logPath + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, logPath
}

func newCustomDeck(t *testing.T) string {
	t.Helper()
	deck := filepath.Join(t.TempDir(), "deck")
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	return deck
}

func requireNoServiceFiles(t *testing.T, home string) {
	t.Helper()
	for _, dir := range []string{
		filepath.Join(home, ".config", "systemd", "user"),
		filepath.Join(home, "Library", "LaunchAgents"),
	} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, e := range entries {
			t.Errorf("service file written under AGENT_DECK_HOME: %s", filepath.Join(dir, e.Name()))
		}
	}
}

func requireNoServiceManagerCalls(t *testing.T, logPath string) {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(data) > 0 {
		t.Errorf("service manager invoked under AGENT_DECK_HOME:\n%s", data)
	}
}

func TestAgentDeckHome_OrdersInstallRefuses(t *testing.T) {
	home := t.TempDir()
	stubs, calls := recordingServiceManagerDir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(agentpaths.HomeEnv, newCustomDeck(t))

	for _, install := range []bool{true, false} {
		var out bytes.Buffer
		err := runOrdersInstall(&out, nil, install)
		if err == nil || !strings.Contains(err.Error(), agentpaths.HomeEnv) {
			t.Errorf("orders install=%v under AGENT_DECK_HOME: err = %v, out = %q; want the default-deck-only refusal", install, err, out.String())
		}
	}
	requireNoServiceFiles(t, home)
	requireNoServiceManagerCalls(t, calls)
}

func TestAgentDeckHome_ConductorCommandsRefuse(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	home := t.TempDir()
	deck := newCustomDeck(t)
	stubs, calls := recordingServiceManagerDir(t)
	env := []string{
		agentpaths.HomeEnv + "=" + deck,
		"XDG_RUNTIME_DIR=" + t.TempDir(),
		"PATH=" + stubs + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	for _, args := range [][]string{
		{"conductor", "setup", "ops"},
		{"conductor", "teardown", "--all"},
		{"conductor", "migrate-dir", filepath.Join(home, "elsewhere"), "--apply"},
	} {
		stdout, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
		if code == 0 || !strings.Contains(stderr, agentpaths.HomeEnv) {
			t.Errorf("%v under AGENT_DECK_HOME: exit %d; want non-zero with the refusal naming %s\nstdout: %s\nstderr: %s", args, code, agentpaths.HomeEnv, stdout, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(deck, "conductor")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("conductor setup wrote into the deck under AGENT_DECK_HOME (stat err %v)", err)
	}
	requireNoServiceFiles(t, home)
	requireNoServiceManagerCalls(t, calls)
}

func TestAgentDeckHome_UpdateTimerCommands(t *testing.T) {
	cfg := linuxTestTimerConfig(t)
	t.Setenv(agentpaths.HomeEnv, newCustomDeck(t))
	for _, tc := range []struct {
		action string
		code   int
	}{
		{"install", 1},
		{"uninstall", 1},
		{"ensure", 0}, // the automatic form: a skip, not a failure
	} {
		r := &cannedRunner{}
		var out bytes.Buffer
		code := runTimerCommandOpts(cfg, r, tc.action, timerCommandOptions{ManageTimer: true}, &out)
		if code != tc.code || !strings.Contains(out.String(), agentpaths.HomeEnv) {
			t.Errorf("%s under AGENT_DECK_HOME: exit %d, out %q; want exit %d naming %s", tc.action, code, out.String(), tc.code, agentpaths.HomeEnv)
		}
		if len(r.calls) > 0 {
			t.Errorf("%s under AGENT_DECK_HOME ran %v", tc.action, r.calls)
		}
	}
	requireNoServiceFiles(t, cfg.Home)
	if entries, _ := os.ReadDir(cfg.SystemdUserDir); len(entries) > 0 {
		t.Errorf("timer files written under AGENT_DECK_HOME in %s", cfg.SystemdUserDir)
	}
}

// Under AGENT_DECK_HOME no supervisor restarts a notify daemon (its unit
// is the default deck's), so the version watcher never exits it for one.
func TestAgentDeckHome_NotifyDaemonDoesNotRecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake binary")
	}
	exe := filepath.Join(t.TempDir(), "agent-deck")
	writeVersionScript(t, exe, Version+"-next")
	t.Setenv(agentpaths.HomeEnv, newCustomDeck(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		watchBinaryVersionAt(ctx, cancel, func() (string, error) { return exe, nil }, 10*time.Millisecond)
		close(done)
	}()
	time.Sleep(500 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("notify daemon exited for a supervisor restart under AGENT_DECK_HOME")
	}
	cancel()
	<-done
}
