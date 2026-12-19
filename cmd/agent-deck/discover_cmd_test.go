package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `agent-deck discover` lists what a first-run user could import: live tmux
// sessions agent-deck does not track and recent harness conversations. It
// is strictly read-only; these tests pin the JSON shape, the filters
// (tracked, sidechain/subagent, outside $HOME, --days, --limit), title
// sanitizing and that nothing under HOME is created or modified.

// discoverHome isolates HOME and every harness location env var, so the
// recall roots resolve inside the temp HOME only.
func discoverHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	t.Setenv("HOME", home)
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR", "XDG_DATA_HOME", "AGENTDECK_PROFILE"} {
		t.Setenv(k, "")
	}
	stubDiscoverTmux(t, nil)
	return home
}

// stubDiscoverTmux replaces the live tmux listing: tests never reach a tmux
// server.
func stubDiscoverTmux(t *testing.T, sessions []discoverTmuxSession) {
	t.Helper()
	prev := discoverLiveTmux
	discoverLiveTmux = func(string) ([]discoverTmuxSession, error) { return sessions, nil }
	t.Cleanup(func() { discoverLiveTmux = prev })
}

func writeFileAt(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	require.NoError(t, os.Chtimes(path, mtime, mtime))
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b) + "\n"
}

// claudeTranscript is a minimal Claude Code transcript: one user record
// (sessionId, cwd) and, when title is set, an ai-title record.
func claudeTranscript(t *testing.T, id, cwd, prompt, title string) string {
	t.Helper()
	s := jsonLine(t, map[string]any{
		"type": "user", "sessionId": id, "cwd": cwd, "uuid": id + "-u1",
		"timestamp": "2026-12-08T10:00:00Z",
		"message":   map[string]any{"role": "user", "content": prompt},
	})
	s += jsonLine(t, map[string]any{
		"type": "assistant", "sessionId": id, "cwd": cwd, "uuid": id + "-a1",
		"timestamp": "2026-12-08T10:00:05Z",
		"message": map[string]any{"role": "assistant", "model": "claude-x",
			"content": []map[string]any{{"type": "text", "text": "ok"}}},
	})
	if title != "" {
		s += jsonLine(t, map[string]any{"type": "ai-title", "aiTitle": title, "sessionId": id})
	}
	return s
}

func writeClaude(t *testing.T, home, cwd, id, prompt, title string, mtime time.Time) string {
	t.Helper()
	slug := strings.ReplaceAll(cwd, string(os.PathSeparator), "-")
	path := filepath.Join(home, ".claude", "projects", slug, id+".jsonl")
	writeFileAt(t, path, claudeTranscript(t, id, cwd, prompt, title), mtime)
	return path
}

// codexRollout is a minimal Codex rollout: session_meta then one user
// message. threadSource "subagent" marks a child thread.
func codexRollout(t *testing.T, id, cwd, prompt, threadSource string) string {
	t.Helper()
	meta := map[string]any{"id": id, "cwd": cwd, "cli_version": "0.99.0", "source": "cli"}
	if threadSource != "" {
		meta["thread_source"] = threadSource
	}
	s := jsonLine(t, map[string]any{"timestamp": "2026-12-08T09:00:00Z", "type": "session_meta", "payload": meta})
	s += jsonLine(t, map[string]any{"timestamp": "2026-12-08T09:00:01Z", "type": "response_item",
		"payload": map[string]any{"type": "message", "role": "user",
			"content": []map[string]any{{"type": "input_text", "text": prompt}}}})
	return s
}

func writeCodex(t *testing.T, home, cwd, id, prompt, threadSource string, mtime time.Time) string {
	t.Helper()
	path := filepath.Join(home, ".codex", "sessions", "2026", "12", "08", "rollout-2026-12-08T09-00-00-"+id+".jsonl")
	writeFileAt(t, path, codexRollout(t, id, cwd, prompt, threadSource), mtime)
	return path
}

func runDiscoverJSON(t *testing.T, opts discoverOptions, now time.Time) discoverReport {
	t.Helper()
	opts.JSON = true
	var out bytes.Buffer
	require.NoError(t, runDiscover(context.Background(), &out, "", opts, now))
	var rep discoverReport
	require.NoError(t, json.Unmarshal(out.Bytes(), &rep), out.String())
	return rep
}

func recentIDs(rep discoverReport) []string {
	ids := make([]string, 0, len(rep.Recent))
	for _, r := range rep.Recent {
		ids = append(ids, r.Harness+":"+r.NativeID)
	}
	return ids
}

const (
	claudeID1 = "11111111-1111-4111-8111-111111111111"
	claudeID2 = "22222222-2222-4222-8222-222222222222"
	claudeOld = "33333333-3333-4333-8333-333333333333"
	claudeSym = "44444444-4444-4444-8444-444444444444"
	claudeTrk = "55555555-5555-4555-8555-555555555555"
	codexID1  = "019aaaaa-0000-7000-8000-000000000001"
	codexSub  = "019aaaaa-0000-7000-8000-000000000002"
)

func TestDiscoverCommandRegistered(t *testing.T) {
	require.True(t, commandRegistry["discover"], "discover is not in commandRegistry")
	require.True(t, storeRootQuietCommands["discover"], "discover must skip the state-root chmod and install-default writes")
	require.Contains(t, discoverUsage, "Usage: agent-deck discover")
	for _, field := range []string{"tmux", "recent", "harness", "native_id", "title", "cwd", "last_active", "resume_hint", "--days", "--limit", "--json"} {
		require.Contains(t, discoverUsage, field, "discover --help must document %q", field)
	}
	found := false
	for _, n := range completionTree {
		if n.name == "discover" {
			found = true
		}
	}
	require.True(t, found, "discover missing from completionTree")
	help := captureHelp(t)
	require.Contains(t, help, "  discover ", "printHelp must list discover")
}

func TestDiscoverJSONShapeClaudeAndCodex(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "src", "app")
	writeClaude(t, home, proj, claudeID1, "Fix the login bug", "Login bug fix", now.Add(-2*time.Hour))
	writeClaude(t, home, proj, claudeID2, "Write the README", "", now.Add(-1*time.Hour))
	writeCodex(t, home, filepath.Join(home, "src", "api"), codexID1, "Add rate limiting", "", now.Add(-30*time.Minute))
	// A Claude subagent transcript and a Codex subagent thread: never listed.
	sub := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(proj, "/", "-"), claudeID1, "subagents", "agent-abc.jsonl")
	writeFileAt(t, sub, claudeTranscript(t, claudeID1, proj, "subagent work", ""), now.Add(-10*time.Minute))
	writeCodex(t, home, proj, codexSub, "child thread work", "subagent", now.Add(-5*time.Minute))

	stubDiscoverTmux(t, []discoverTmuxSession{{Name: "scratch", CWD: proj, Command: "zsh"}})

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Equal(t, []string{"codex:" + codexID1, "claude:" + claudeID2, "claude:" + claudeID1}, recentIDs(rep))

	byID := map[string]discoverRecent{}
	for _, r := range rep.Recent {
		byID[r.NativeID] = r
	}
	c1 := byID[claudeID1]
	require.Equal(t, "Login bug fix", c1.Title)
	require.Equal(t, proj, c1.CWD)
	require.Contains(t, c1.ResumeHint, "claude --resume "+claudeID1)
	_, err := time.Parse(time.RFC3339, c1.LastActive)
	require.NoError(t, err, "last_active must be RFC3339")
	require.Equal(t, "Write the README", byID[claudeID2].Title, "first prompt is the fallback title")
	cx := byID[codexID1]
	require.Equal(t, "Add rate limiting", cx.Title)
	require.Equal(t, filepath.Join(home, "src", "api"), cx.CWD)
	require.Contains(t, cx.ResumeHint, "codex resume "+codexID1)

	require.Len(t, rep.Tmux, 1)
	require.Equal(t, "scratch", rep.Tmux[0].Name)
	require.Equal(t, proj, rep.Tmux[0].CWD)

	// The raw JSON uses the documented field names.
	var out bytes.Buffer
	require.NoError(t, runDiscover(context.Background(), &out, "", discoverOptions{Days: 14, Limit: 25, JSON: true}, now))
	var generic map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out.Bytes(), &generic))
	require.Contains(t, generic, "tmux")
	require.Contains(t, generic, "recent")
	var recents []map[string]any
	require.NoError(t, json.Unmarshal(generic["recent"], &recents))
	for _, k := range []string{"harness", "native_id", "title", "cwd", "last_active", "resume_hint"} {
		require.Contains(t, recents[0], k)
	}

	// The human table names every entry too.
	out.Reset()
	require.NoError(t, runDiscover(context.Background(), &out, "", discoverOptions{Days: 14, Limit: 25}, now))
	text := out.String()
	for _, want := range []string{"scratch", "Login bug fix", "Add rate limiting", "codex resume"} {
		require.Contains(t, text, want)
	}
}

func TestDiscoverDedupesTrackedSessions(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(proj, 0o700))
	writeClaude(t, home, proj, claudeTrk, "tracked work", "", now.Add(-time.Hour))
	writeClaude(t, home, proj, claudeID1, "new work", "", now.Add(-2*time.Hour))

	storage, err := session.NewStorageWithProfile("default")
	require.NoError(t, err)
	inst := session.NewInstance("tracked", proj)
	inst.Tool = "claude"
	inst.ClaudeSessionID = claudeTrk
	tracked := inst.GetTmuxSession().Name
	instances := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	require.NoError(t, storage.Close())

	stubDiscoverTmux(t, []discoverTmuxSession{{Name: tracked, CWD: proj}, {Name: "loose", CWD: proj}})
	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Equal(t, []string{"claude:" + claudeID1}, recentIDs(rep))
	require.Len(t, rep.Tmux, 1)
	require.Equal(t, "loose", rep.Tmux[0].Name)
}

func TestDiscoverSkipsSymlinkOutsideHome(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "proj")
	outside := t.TempDir()
	target := filepath.Join(outside, claudeSym+".jsonl")
	writeFileAt(t, target, claudeTranscript(t, claudeSym, proj, "secret elsewhere", ""), now.Add(-time.Hour))
	link := filepath.Join(home, ".claude", "projects", "-proj", claudeSym+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
	require.NoError(t, os.Symlink(target, link))
	writeClaude(t, home, proj, claudeID1, "inside", "", now.Add(-2*time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Equal(t, []string{"claude:" + claudeID1}, recentIDs(rep))
}

func TestDiscoverDaysAndLimit(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "proj")
	writeClaude(t, home, proj, claudeID1, "one", "", now.Add(-1*time.Hour))
	writeClaude(t, home, proj, claudeID2, "two", "", now.Add(-2*time.Hour))
	writeClaude(t, home, proj, claudeOld, "old", "", now.Add(-20*24*time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Equal(t, []string{"claude:" + claudeID1, "claude:" + claudeID2}, recentIDs(rep))
	rep = runDiscoverJSON(t, discoverOptions{Days: 30, Limit: 25}, now)
	require.Equal(t, []string{"claude:" + claudeID1, "claude:" + claudeID2, "claude:" + claudeOld}, recentIDs(rep))
	rep = runDiscoverJSON(t, discoverOptions{Days: 30, Limit: 1}, now)
	require.Equal(t, []string{"claude:" + claudeID1}, recentIDs(rep))

	// Defaults and bounds.
	opts, err := parseDiscoverArgs(nil)
	require.NoError(t, err)
	require.Equal(t, 14, opts.Days)
	require.Equal(t, 25, opts.Limit)
	require.False(t, opts.JSON)
	opts, err = parseDiscoverArgs([]string{"--json", "--days", "7", "--limit", "5"})
	require.NoError(t, err)
	require.Equal(t, discoverOptions{Days: 7, Limit: 5, JSON: true}, opts)
	for _, bad := range [][]string{
		{"--days", "0"}, {"--days", "-1"}, {"--days", fmt.Sprint(discoverMaxDays + 1)},
		{"--limit", "0"}, {"--limit", fmt.Sprint(discoverMaxLimit + 1)},
		{"extra-operand"},
	} {
		_, err := parseDiscoverArgs(bad)
		require.Error(t, err, "%v must be rejected", bad)
	}
}

func TestDiscoverSanitizesTitles(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "proj")
	writeClaude(t, home, proj, claudeID1, "x", "\x1b[31mred\x1b[0m title\x07 with\nnewline", now.Add(-time.Hour))
	writeClaude(t, home, proj, claudeID2, strings.Repeat("long ", 100), "", now.Add(-2*time.Hour))

	rep := runDiscoverJSON(t, discoverOptions{Days: 14, Limit: 25}, now)
	require.Len(t, rep.Recent, 2)
	require.Equal(t, "red title with newline", rep.Recent[0].Title)
	long := rep.Recent[1].Title
	require.LessOrEqual(t, len([]rune(long)), discoverTitleMax)
	require.True(t, strings.HasPrefix(long, "long long"))
	for _, r := range rep.Recent {
		for _, c := range r.Title {
			require.False(t, c < 0x20 || c == 0x7f, "control char %q in %q", c, r.Title)
		}
	}
}

// discoverSnapshot records every path under root with its size, mode and
// mtime, so a test can prove a command created or changed nothing.
func discoverSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		snap[path] = fmt.Sprintf("%d %v %d", info.Size(), info.Mode(), info.ModTime().UnixNano())
		return nil
	}))
	return snap
}

func discoverSnapshotDiff(before, after map[string]string) []string {
	var diff []string
	for p, v := range after {
		if b, ok := before[p]; !ok {
			diff = append(diff, "created: "+p)
		} else if b != v {
			diff = append(diff, "modified: "+p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			diff = append(diff, "removed: "+p)
		}
	}
	sort.Strings(diff)
	return diff
}

func TestDiscoverIsReadOnly(t *testing.T) {
	home := discoverHome(t)
	now := time.Now()
	proj := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(proj, 0o700))
	writeClaude(t, home, proj, claudeID1, "work", "", now.Add(-time.Hour))
	writeCodex(t, home, proj, codexID1, "codex work", "", now.Add(-time.Hour))

	storage, err := session.NewStorageWithProfile("default")
	require.NoError(t, err)
	inst := session.NewInstance("tracked", proj)
	inst.Tool = "claude"
	inst.ClaudeSessionID = claudeTrk
	instances := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	require.NoError(t, storage.Close())

	before := discoverSnapshot(t, home)
	for _, js := range []bool{true, false} {
		var out bytes.Buffer
		require.NoError(t, runDiscover(context.Background(), &out, "", discoverOptions{Days: 14, Limit: 25, JSON: js}, now))
	}
	require.Empty(t, discoverSnapshotDiff(before, discoverSnapshot(t, home)), "discover must not create or modify anything under HOME")
}

// TestDiscoverBinaryIsReadOnly runs the real binary (main's preamble
// included) against a fresh HOME holding only transcripts: it prints the
// JSON and leaves HOME exactly as it was.
func TestDiscoverBinaryIsReadOnly(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	now := time.Now()
	proj := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(proj, 0o700))
	writeClaude(t, home, proj, claudeID1, "binary work", "", now.Add(-time.Hour))
	writeCodex(t, home, proj, codexID1, "codex binary work", "", now.Add(-time.Hour))

	before := discoverSnapshot(t, home)
	bin := channelsCLIBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "discover", "--json")
	cmd.Env = append(os.Environ(),
		"AGENTDECK_TELEMETRY=0",
		"AGENTDECK_SKIP_UPDATE_CHECK=1",
		"AGENTDECK_PROFILE=",
		"CLAUDE_CONFIG_DIR=",
		"CODEX_HOME=",
		"PI_CODING_AGENT_DIR=",
		"HOME="+home,
		"TMUX_TMPDIR="+t.TempDir(),
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), "stderr: %s", stderr.String())
	var rep discoverReport
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rep), stdout.String())
	ids := recentIDs(rep)
	sort.Strings(ids)
	require.Equal(t, []string{"claude:" + claudeID1, "codex:" + codexID1}, ids)
	require.Empty(t, discoverSnapshotDiff(before, discoverSnapshot(t, home)), "discover must not create or modify anything under HOME")
}

func TestDiscoverFilePathHermes(t *testing.T) {
	const db = "/home/team#one/state.db"
	ref := reader.SourceRef{Harness: reader.HarnessHermes, NativeID: "odd#id", Path: db + "#odd#id"}
	require.Equal(t, db, discoverFilePath(ref))
	ref.NativeID, ref.Path = "", db+"#plain"
	require.Equal(t, db, discoverFilePath(ref))
	ref.Aux = "/home/other/state.db"
	require.Equal(t, ref.Aux, discoverFilePath(ref))
}
