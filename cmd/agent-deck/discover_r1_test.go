package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Review round 1 of `agent-deck discover`: hostile transcript fields must
// never yield a runnable resume command, option-shaped ids give no hint,
// SQLite stores of other apps get no -wal/-shm, agent-deck's own pi
// sessions are not offered, every JSON string is display-safe, secrets are
// redacted from titles, FIFOs and links outside $HOME are not followed, and
// one huge record cannot outlast the per-file budget. Several tests are the
// reviewers' repro tests turned into assertions.

func discoverHuman(t *testing.T, now time.Time) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, runDiscover(context.Background(), &out, "", discoverOptions{Days: 14, Limit: 25}, now))
	return out.String()
}

func discoverResumeBlock(human string) string {
	_, after, ok := strings.Cut(human, "Resume commands:\n")
	if !ok {
		return ""
	}
	block, _, _ := strings.Cut(after, "\nNothing was imported")
	return block
}

// discoverPaste runs the printed resume block in sh, in a scratch dir with
// stub harness commands, as a user pasting it would.
func discoverPaste(t *testing.T, block string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o700))
	for _, name := range []string{"claude", "codex", "opencode", "hermes", "pi", "gemini"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700)) //nolint:gosec // test stub
	}
	cmd := exec.Command("sh", "-c", block)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + dir}
	_, _ = cmd.CombinedOutput()
	return dir
}

func requireNoPwned(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"PWNED", "PWNED2"} {
		_, err := os.Stat(filepath.Join(dir, name))
		require.True(t, os.IsNotExist(err), "pasting the printed resume commands ran injected code (%s exists)", name)
	}
}

// F1 (both reviews): a cwd ending in an escape sequence used to eat the
// closing quote once the quoted command was filtered for display.
func TestDiscoverResumeHintNoInjectionOpenCode(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	p := filepath.Join(home, ".local", "share", "opencode", "storage", "session", "proj", "a ;touch PWNED; #.json")
	writeFileAt(t, p, `{"id":"","directory":"/tmp/x\u001b[","title":"Fix login bug"}`, now.Add(-time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Len(t, rep.Recent, 1)
	require.Empty(t, rep.Recent[0].ResumeHint, "a hostile cwd or id must give no resume hint")
	block := discoverResumeBlock(discoverHuman(t, now))
	require.Contains(t, block, "(no safe resume command)")
	requireNoPwned(t, discoverPaste(t, block))
}

func TestDiscoverResumeHintNoInjectionClaudeTwoLines(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	writeClaude(t, home, "/tmp/a\x1b[", claudeID1, "hello", "Fix login bug", now.Add(-time.Hour))
	path := filepath.Join(home, ".claude", "projects", "slug2", claudeID2+".jsonl")
	writeFileAt(t, path, claudeTranscript(t, claudeID2, "x;touch PWNED2;#", "hello", "Refactor"), now.Add(-2*time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Len(t, rep.Recent, 2)
	for _, r := range rep.Recent {
		require.Empty(t, r.ResumeHint, "cwd %q must give no resume hint", r.CWD)
	}
	requireNoPwned(t, discoverPaste(t, discoverResumeBlock(discoverHuman(t, now))))
}

func TestDiscoverResumeHintNoInjectionCodexESC(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	writeCodex(t, home, "/x\x1b", "019aaaaa-0000-7000-8000-00000000000a", "fix the build", "", now.Add(-time.Minute*20))
	writeCodex(t, home, "$(touch PWNED)\x1b", "019aaaaa-0000-7000-8000-00000000000b", "write docs", "", now.Add(-time.Minute*30))
	writeCodex(t, home, filepath.Join(home, "ok dir"), codexID1, "fine", "", now.Add(-time.Minute*40))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Len(t, rep.Recent, 3)
	require.Empty(t, rep.Recent[0].ResumeHint)
	require.Empty(t, rep.Recent[1].ResumeHint)
	require.Equal(t, "cd -- '"+filepath.Join(home, "ok dir")+"' && codex resume "+codexID1, rep.Recent[2].ResumeHint)
	block := discoverResumeBlock(discoverHuman(t, now))
	require.Contains(t, block, "codex resume "+codexID1)
	requireNoPwned(t, discoverPaste(t, block))
}

// F2 (security review): ids shaped like options, and relative or
// option-shaped cwds, give no hint.
func TestDiscoverResumeHintRejectsOptionShapedFields(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	path := filepath.Join(home, ".claude", "projects", "slug", "--dangerously-skip-permissions.jsonl")
	writeFileAt(t, path, claudeTranscript(t, claudeID1, filepath.Join(home, "proj"), "hello", "Dash id"), now.Add(-time.Hour))
	writeCodex(t, home, "-", codexID1, "relative cwd", "", now.Add(-2*time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Len(t, rep.Recent, 2)
	for _, r := range rep.Recent {
		require.Empty(t, r.ResumeHint, "%s %q (cwd %q) must give no resume hint", r.Harness, r.NativeID, r.CWD)
	}
}

func makeWALDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec(`PRAGMA journal_mode=WAL`)
	require.NoError(t, err)
	for _, q := range stmts {
		_, err := db.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, db.Close())
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + side); err == nil {
			require.NoError(t, os.Rename(path+side, filepath.Join(t.TempDir(), filepath.Base(path)+side)))
		}
	}
}

// F2/F3: a cleanly closed WAL-mode Hermes state.db and Codex projection db
// have no sidecars; discover must not create them.
func TestDiscoverSQLiteStoresStayUntouched(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	ts := now.Add(-time.Hour).Unix()
	makeWALDB(t, filepath.Join(home, ".hermes", "state.db"),
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, parent_session_id TEXT, cwd TEXT, git_branch TEXT, title TEXT, title_source TEXT, model TEXT, started_at REAL, input_tokens INT, output_tokens INT, cache_read_tokens INT, cache_write_tokens INT)`,
		`CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, role TEXT, content TEXT, tool_calls TEXT, tool_name TEXT, tool_call_id TEXT, timestamp REAL, compacted INT)`,
		`INSERT INTO sessions (id,cwd,title,started_at) VALUES ('-hsess','/tmp','Dash',`+discoverItoa(ts)+`)`,
		`INSERT INTO messages (session_id,role,content,timestamp) VALUES ('-hsess','user','hi',`+discoverItoa(ts)+`)`,
		`INSERT INTO sessions (id,cwd,title,started_at) VALUES ('20261209_ok','`+home+`','Hermes ok',`+discoverItoa(ts-60)+`)`,
		`INSERT INTO messages (session_id,role,content,timestamp) VALUES ('20261209_ok','user','hello',`+discoverItoa(ts-60)+`)`,
	)
	// A fresh rollout makes the Codex reader consult its projection db.
	writeCodex(t, home, filepath.Join(home, "proj"), codexID1, "codex work", "", now.Add(-time.Second))
	makeWALDB(t, filepath.Join(home, ".codex", "thread_history_1.sqlite"),
		`CREATE TABLE thread_history_projection_state (thread_id TEXT PRIMARY KEY, next_rollout_byte_offset INT)`)

	before := discoverSnapshot(t, home)
	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	_ = discoverHuman(t, now)
	require.Empty(t, discoverSnapshotDiff(before, discoverSnapshot(t, home)), "discover must not create or modify anything under HOME")

	byID := map[string]discoverRecent{}
	for _, r := range rep.Recent {
		byID[r.NativeID] = r
	}
	require.Contains(t, byID, "-hsess")
	require.Empty(t, byID["-hsess"].ResumeHint, "an option-shaped Hermes id gives no hint")
	require.Equal(t, "Hermes ok", byID["20261209_ok"].Title)
	require.Contains(t, byID, codexID1)
}

func discoverItoa(n int64) string { return strconv.FormatInt(n, 10) }

// F4 (core review): agent-deck launches every pi instance under
// <pi home>/agent-deck/<instance>; those are agent-deck's own sessions.
func TestDiscoverSkipsAgentDeckPiSessions(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	piSession := func(id, cwd, prompt string) string {
		return jsonLine(t, map[string]any{"type": "session", "id": id, "cwd": cwd, "timestamp": "2026-12-08T10:00:00Z"}) +
			jsonLine(t, map[string]any{"type": "message", "id": "m1", "timestamp": "2026-12-08T10:00:01Z",
				"message": map[string]any{"role": "user", "content": prompt}})
	}
	own := "aaaaaaaa-1111-4111-8111-111111111111"
	mine := "bbbbbbbb-2222-4222-8222-222222222222"
	writeFileAt(t, filepath.Join(home, ".pi", "agent-deck", "inst123", "2026-12-08T10-00-00_"+own+".jsonl"),
		piSession(own, filepath.Join(home, "proj"), "agent-deck's own pi"), now.Add(-time.Hour))
	writeFileAt(t, filepath.Join(home, ".pi", "agent", "sessions", "--proj--", "2026-12-08T10-00-00_"+mine+".jsonl"),
		piSession(mine, filepath.Join(home, "proj"), "my pi work"), now.Add(-2*time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Equal(t, []string{"pi:" + mine}, recentIDs(rep))
	require.Empty(t, rep.Recent[0].ResumeHint, "pi's resume flag is not verified: no hint")
}

// Minor (core review): a conversation another profile tracks is not
// offered either.
func TestDiscoverDedupesOtherProfiles(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(proj, 0o700))
	writeClaude(t, home, proj, claudeID1, "mine", "", now.Add(-time.Hour))
	writeClaude(t, home, proj, claudeID2, "work's", "", now.Add(-2*time.Hour))

	storage, err := session.NewStorageWithProfile("work")
	require.NoError(t, err)
	inst := session.NewInstance("work one", proj)
	inst.Tool = "claude"
	inst.ClaudeSessionID = claudeID2
	instances := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	require.NoError(t, storage.Close())

	before := discoverSnapshot(t, home)
	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Equal(t, []string{"claude:" + claudeID1}, recentIDs(rep))
	require.Empty(t, discoverSnapshotDiff(before, discoverSnapshot(t, home)))
}

// Minor (security review): every JSON string is display-safe, and titles
// carry no secret.
func TestDiscoverJSONFieldsSanitizedAndRedacted(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	stubDiscoverTmux(t, []discoverTmuxSession{{Name: "n\u009b31m‮evil", CWD: "/tmp/\u009b2J", Command: "c\x1b[2J"}})
	path := filepath.Join(home, ".claude", "projects", "slug", claudeID1+".jsonl")
	writeFileAt(t, path, claudeTranscript(t, claudeID1, "/tmp/\u009b2J‮x\x1b]0;t\x07", "my token is sk-ant-api03-SECRETSECRETSECRET", ""), now.Add(-time.Hour))

	var out bytes.Buffer
	require.NoError(t, runDiscover(context.Background(), &out, "", discoverOptions{Days: 14, Limit: 25, JSON: true}, now))
	rep := discoverReport{}
	require.NoError(t, json.Unmarshal(out.Bytes(), &rep))
	var fields []string
	for _, s := range rep.Tmux {
		fields = append(fields, s.Name, s.CWD, s.Command, s.Created)
	}
	for _, r := range rep.Recent {
		fields = append(fields, r.Harness, r.NativeID, r.Title, r.CWD, r.LastActive, r.ResumeHint, r.Transcript)
	}
	for _, f := range fields {
		for _, c := range f {
			require.False(t, c < 0x20 || (c >= 0x7f && c <= 0x9f) || (c >= 0x202a && c <= 0x202e) || (c >= 0x2066 && c <= 0x2069),
				"unsafe rune %U in JSON field %q", c, f)
		}
	}
	require.NotContains(t, out.String(), "sk-ant-api03", "a secret in the first prompt must not reach the title")
	human := discoverHuman(t, now)
	require.NotContains(t, human, "sk-ant-api03")
	require.NotContains(t, human, "\x1b")
	require.NotContains(t, human, "\u009b")
}

// runDiscoverBounded runs discover with a deadline and fails when it does
// not return within limit.
func runDiscoverBounded(t *testing.T, now time.Time, limit time.Duration, unblock func()) (string, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		var out bytes.Buffer
		err := runDiscover(ctx, &out, "", discoverOptions{Days: 14, Limit: 25, JSON: true}, now)
		done <- result{out.String(), err}
	}()
	select {
	case r := <-done:
		require.NoError(t, r.err)
		return r.out, time.Since(start)
	case <-time.After(limit):
		if unblock != nil {
			unblock()
		}
		t.Fatalf("discover did not return within %s", limit)
		return "", 0
	}
}

func unblockFIFO(path string) func() {
	return func() {
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
	}
}

// Minor (security review): a FIFO in the OpenCode message dir or as the
// Codex title index must not block discover.
func TestDiscoverDoesNotOpenFIFOs(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	storage := filepath.Join(home, ".local", "share", "opencode", "storage")
	writeFileAt(t, filepath.Join(storage, "session", "proj", "ses_1.json"), `{"id":"ses_1","directory":"/tmp","title":"T"}`, now.Add(-time.Hour))
	mdir := filepath.Join(storage, "message", "ses_1")
	require.NoError(t, os.MkdirAll(mdir, 0o700))
	msgFIFO := filepath.Join(mdir, "msg_1.json")
	require.NoError(t, syscall.Mkfifo(msgFIFO, 0o600))
	writeCodex(t, home, filepath.Join(home, "proj"), codexID1, "codex work", "", now.Add(-2*time.Hour))
	indexFIFO := filepath.Join(home, ".codex", "session_index.jsonl")
	require.NoError(t, syscall.Mkfifo(indexFIFO, 0o600))

	out, _ := runDiscoverBounded(t, now, 8*time.Second, func() { unblockFIFO(msgFIFO)(); unblockFIFO(indexFIFO)() })
	require.Contains(t, out, codexID1)
}

// Minor: a Codex title index that is a link outside $HOME is not read.
func TestDiscoverCodexIndexOutsideHomeIgnored(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	writeCodex(t, home, filepath.Join(home, "proj"), codexID1, "codex work", "", now.Add(-time.Hour))
	outside := filepath.Join(t.TempDir(), "session_index.jsonl")
	writeFileAt(t, outside, jsonLine(t, map[string]any{"id": codexID1, "thread_name": "OUTSIDE NAME"}), now)
	require.NoError(t, os.Symlink(outside, filepath.Join(home, ".codex", "session_index.jsonl")))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Len(t, rep.Recent, 1)
	require.Equal(t, "codex work", rep.Recent[0].Title, "a title index outside $HOME must not be read")
}

// Minor (security review): the per-file budget holds inside one record: a
// huge single-line transcript is not read to its end.
func TestDiscoverHugeRecordStopsAtBudget(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	path := filepath.Join(home, ".claude", "projects", "slug", claudeID1+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	f, err := os.Create(path)
	require.NoError(t, err)
	if err := f.Truncate(64 << 30); err != nil {
		_ = f.Close()
		t.Skipf("cannot make a sparse file: %v", err)
	}
	require.NoError(t, f.Close())
	require.NoError(t, os.Chtimes(path, now.Add(-time.Hour), now.Add(-time.Hour)))
	writeClaude(t, home, filepath.Join(home, "proj"), claudeID2, "small", "", now.Add(-2*time.Hour))

	out, took := runDiscoverBounded(t, now, 30*time.Second, nil)
	require.Contains(t, out, claudeID2)
	require.Less(t, took, 2*discoverFileTime, "a 64 GiB single record must stop at the per-file budget")
}
