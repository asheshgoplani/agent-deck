package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// OLD-W-1 review round 1. These tests use only APIs the first fix already
// had, so they fail on it by behaviour.

// WT-1: the generated token must never reach debug.log or the in-memory ring
// buffer a crash dump writes, whatever logs a text that carries it.
func TestWebDefaultToken_NeverInDebugLogOrRingBuffer(t *testing.T) {
	withTempHomeAndConfig(t, "")
	logDir := t.TempDir()
	logging.Shutdown()
	logging.Init(logging.Config{LogDir: logDir, Debug: true, Level: "debug", Format: "json"})
	t.Cleanup(logging.Shutdown)

	if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:8420"}, emptyMenuData{}, noopMutator{}); err != nil {
		t.Fatalf("buildWebServer: %v", err)
	}
	token := readWebTokenFileForTest(t, webTokenFileForTest(t))

	// What a folded footer error looked like: the startup link plus a
	// session-create warning, logged by the UI as ui_error.
	logging.ForComponent(logging.CompUI).Error("ui_error",
		"err", "Web: open http://127.0.0.1:8420/?token="+token+"; setup script failed")
	logging.ForComponent(logging.CompWeb).Info("probe", "token", token)

	dump := filepath.Join(t.TempDir(), "ring.log")
	if err := logging.DumpRingBuffer(dump); err != nil {
		t.Fatal(err)
	}
	logging.Shutdown()
	for _, p := range []string{filepath.Join(logDir, "debug.log"), dump} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), token) {
			t.Fatalf("%s recorded the generated token: %s", filepath.Base(p), data)
		}
		if !strings.Contains(string(data), "?token=<redacted>; setup script failed") {
			t.Fatalf("%s = %s, want the line with the token redacted", filepath.Base(p), data)
		}
	}
}

// WT-3: starts that all find an invalid token file must agree on one token:
// every caller runs with the token the file holds afterwards.
func TestWebDefaultToken_ConcurrentStartsOnInvalidFileAgree(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, defaultWebTokenFileName)
	const starts = 8
	for round := 0; round < 25; round++ {
		if err := os.WriteFile(path, []byte("bad\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		tokens := make([]string, starts)
		errs := make([]error, starts)
		gate := make(chan struct{})
		for i := 0; i < starts; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-gate
				tokens[i], errs[i] = loadOrCreateWebTokenAt(path)
			}(i)
		}
		close(gate)
		wg.Wait()
		inFile := readWebTokenFileForTest(t, path)
		for i := 0; i < starts; i++ {
			if errs[i] != nil {
				t.Fatalf("round %d start %d: %v", round, i, errs[i])
			}
			if tokens[i] != inFile {
				t.Fatalf("round %d start %d runs with a token that is not in the file (file %d chars, got %d chars)", round, i, len(inFile), len(tokens[i]))
			}
		}
		if !validDefaultWebToken(inFile) {
			t.Fatalf("round %d: file holds no valid token", round)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("round %d: leftover files in the data dir: %v", round, names)
		}
	}
}

// --no-auth must fail closed when the --listen address cannot be classified
// as loopback, instead of letting it through.
func TestWebNoAuth_UnclassifiableListenRefused(t *testing.T) {
	withTempHomeAndConfig(t, "")
	for _, args := range [][]string{
		{"--no-auth", "--listen", "127.0.0.1"},
		{"--no-auth", "--insecure-bind", "--listen", "127.0.0.1"},
		{"--no-auth", "--listen", "not an address"},
	} {
		_, err := parseWebCommandOptions(args)
		if err == nil || !strings.Contains(err.Error(), "--no-auth") {
			t.Fatalf("parse %v: err = %v, want a --no-auth refusal", args, err)
		}
		if _, err := buildWebServer("test-profile", args, emptyMenuData{}, noopMutator{}); err == nil || !strings.Contains(err.Error(), "--no-auth") {
			t.Fatalf("build %v: err = %v, want a --no-auth refusal", args, err)
		}
	}
}
