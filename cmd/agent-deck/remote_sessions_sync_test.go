package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// `remote sessions --json` goes through the sync client (SSHRunner.SyncSessions
// with scope all). Against the real binary on the far end its output is the
// same as against a binary that predates --sync, which answers the plain
// `list --json`; and a second one-shot call sends the saved cursor and gets a
// delta.
func TestRemoteSessionsJSON_SyncMatchesLegacy(t *testing.T) {
	f := newListSyncFixture(t)
	f.stopLive(t)
	f.edit(t, "s2", func(r *statedb.InstanceRow) { r.Title = "second, renamed" })

	dir := t.TempDir()
	oldBin := filepath.Join(dir, "agent-deck-old")
	oldScript := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = --sync ]; then printf 'flag provided but not defined: -sync\\nUsage of list:\\n  -json\\n' >&2; exit 2; fi\n" +
		"done\n" +
		"exec " + shellQuote(f.sb.BinPath) + " \"$@\"\n"
	if err := os.WriteFile(oldBin, []byte(oldScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// The fake ssh runs the remote command (its last argument) in the remote
	// sandbox's environment and logs it.
	calls := filepath.Join(dir, "ssh-calls")
	var envArgs []string
	for _, kv := range f.env {
		envArgs = append(envArgs, shellQuote(kv))
	}
	sshScript := "#!/bin/sh\n" +
		"for last; do :; done\n" +
		"printf '%s\\n' \"$last\" >> " + shellQuote(calls) + "\n" +
		"exec env -i " + strings.Join(envArgs, " ") + " /bin/sh -c \"$last\"\n"
	sshDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(sshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "ssh"), []byte(sshScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[remotes.new]\nhost = 'u@new.example'\nagent_deck_path = " + tomlQuote(f.sb.BinPath) + "\n" +
		"[remotes.old]\nhost = 'u@old.example'\nagent_deck_path = " + tomlQuote(oldBin) + "\n"
	home := tempHomeWithConfig(t, cfg)
	env := []string{"PATH=" + sshDir + string(os.PathListSeparator) + os.Getenv("PATH"), "AGENT_DECK_REMOTE_CHANNEL=0"}
	run := func(name string) string {
		t.Helper()
		stdout, stderr, code := runAgentDeckEnv(t, home, "", env, "remote", "sessions", name, "--json")
		if code != 0 {
			t.Fatalf("remote sessions %s: exit %d\nstdout=%s\nstderr=%s", name, code, stdout, stderr)
		}
		return stdout
	}
	readCalls := func() []string {
		t.Helper()
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}

	legacy := run("old")
	synced := run("new")
	if legacy != synced {
		t.Fatalf("sync output differs from the legacy output\nlegacy:\n%s\nsync:\n%s", legacy, synced)
	}
	var rows []session.RemoteSessionInfo
	if err := json.Unmarshal([]byte(synced), &rows); err != nil || len(rows) != 5 {
		t.Fatalf("decoded %d rows (%v), want all 5, archived included:\n%s", len(rows), err, synced)
	}
	c := readCalls()
	if last := c[len(c)-1]; !strings.Contains(last, "'--sync'") || strings.Contains(last, "'--cursor'") {
		t.Fatalf("first sync call = %s, want --sync without a cursor", last)
	}

	// A second process: the saved cursor goes out and only the change
	// comes back.
	f.edit(t, "s1", func(r *statedb.InstanceRow) { r.Title = "first, renamed" })
	again := run("new")
	c = readCalls()
	if last := c[len(c)-1]; !strings.Contains(last, "'--cursor'") {
		t.Fatalf("second sync call = %s, want the saved cursor", last)
	}
	if !strings.Contains(again, "first, renamed") || strings.Count(again, `"id":`) != 5 {
		t.Fatalf("second call output lost rows or the change:\n%s", again)
	}
	if legacyAgain := run("old"); legacyAgain != again {
		t.Fatalf("after a delta the outputs differ\nlegacy:\n%s\nsync:\n%s", legacyAgain, again)
	}
}

func tomlQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
