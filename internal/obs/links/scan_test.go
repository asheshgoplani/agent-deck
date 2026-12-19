package links

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// fixtureSecret is in every fixture's prompt, tool input, tool output and
// error message. It must never reach a table.
const fixtureSecret = "PROMPT-SECRET-7f3a"

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(filepath.Join(t.TempDir(), "trace.db"))+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return db
}

// copyFixture copies testdata/name into a temp dir, so tests can append to
// or rewrite it; testdata itself is never written.
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write fixture copy: %v", err)
	}
	return path
}

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open for append: %v", err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatalf("append: %v", err)
	}
}

// rootsOf allows exactly the directory s's transcript is in, for s's tool:
// the tests keep each transcript in its own temp dir.
func rootsOf(s Session) []Root {
	return []Root{{Tool: s.Tool, Dir: filepath.Dir(s.TranscriptPath)}}
}

func mustScan(t *testing.T, db *sql.DB, s Session) (int, int) {
	t.Helper()
	nl, ne, err := Scan(context.Background(), db, rootsOf(s), s)
	if err != nil {
		t.Fatalf("Scan(%+v): %v", s, err)
	}
	return nl, ne
}

func linkURLs(t *testing.T, db *sql.DB, id string) []string {
	t.Helper()
	ls, err := Links(db, id)
	if err != nil {
		t.Fatalf("Links: %v", err)
	}
	var out []string
	for _, l := range ls {
		if l.SessionID != id {
			t.Fatalf("link %+v has session %q, want %q", l, l.SessionID, id)
		}
		out = append(out, string(l.Kind)+" "+l.URL)
	}
	sort.Strings(out)
	return out
}

func errorCounts(t *testing.T, db *sql.DB, id string) map[ErrorKind]int64 {
	t.Helper()
	es, err := Errors(db, id)
	if err != nil {
		t.Fatalf("Errors: %v", err)
	}
	out := map[ErrorKind]int64{}
	for _, e := range es {
		out[e.Kind] = e.Count
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalCounts(a, b map[ErrorKind]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestScanFixturePerHarness(t *testing.T) {
	tests := []struct {
		tool, fixture string
		links         []string
		errs          map[ErrorKind]int64
	}{
		{
			tool: "claude", fixture: "claude.jsonl",
			links: []string{
				"issue https://github.com/acme/widgets/issues/7",
				"pr https://github.com/acme/widgets/pull/42",
				"review https://github.com/acme/widgets/pull/42#pullrequestreview-123456",
			},
			errs: map[ErrorKind]int64{ErrTool: 1, ErrAPI: 1, ErrRateLimit: 1, ErrAuth: 1},
		},
		{
			tool: "codex", fixture: "codex.jsonl",
			links: []string{
				"pr https://github.com/acme/gadgets/pull/9",
				"review https://github.com/acme/gadgets/pull/9#pullrequestreview-555",
			},
			errs: map[ErrorKind]int64{ErrTool: 1, ErrRateLimit: 1, ErrAuth: 1, ErrAPI: 1},
		},
		{
			tool: "pi", fixture: "pi.jsonl",
			links: []string{"issue https://github.com/acme/tools/issues/3"},
			errs:  map[ErrorKind]int64{ErrTool: 1, ErrRateLimit: 1},
		},
		{
			tool: "gemini", fixture: "gemini.json",
			links: []string{"pr https://github.com/acme/site/pull/5"},
			errs:  map[ErrorKind]int64{ErrTool: 1, ErrAuth: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			db := openTestDB(t)
			s := Session{ID: "sess-" + tt.tool, Tool: tt.tool, TranscriptPath: copyFixture(t, tt.fixture)}
			var wantErrs int64
			for _, n := range tt.errs {
				wantErrs += n
			}
			nl, ne := mustScan(t, db, s)
			if nl != len(tt.links) || int64(ne) != wantErrs {
				t.Fatalf("Scan = (%d links, %d errors), want (%d, %d)", nl, ne, len(tt.links), wantErrs)
			}
			if got := linkURLs(t, db, s.ID); !equalStrings(got, tt.links) {
				t.Fatalf("links\n got  %q\n want %q", got, tt.links)
			}
			if got := errorCounts(t, db, s.ID); !equalCounts(got, tt.errs) {
				t.Fatalf("errors\n got  %v\n want %v", got, tt.errs)
			}
			// A second pass over an unchanged file adds nothing.
			if nl, ne := mustScan(t, db, s); nl != 0 || ne != 0 {
				t.Fatalf("rescan of unchanged file = (%d, %d), want (0, 0)", nl, ne)
			}
			if got := errorCounts(t, db, s.ID); !equalCounts(got, tt.errs) {
				t.Fatalf("errors after rescan\n got  %v\n want %v", got, tt.errs)
			}
		})
	}
}

func TestScanLinkMetadata(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	mustScan(t, db, s)
	ls, err := Links(db, s.ID)
	if err != nil {
		t.Fatalf("Links: %v", err)
	}
	var pr *Link
	for i := range ls {
		if ls[i].Kind == KindPR {
			pr = &ls[i]
		}
	}
	if pr == nil {
		t.Fatalf("no pr link in %+v", ls)
	}
	if pr.Owner != "acme" || pr.Repo != "widgets" || pr.Number != 42 {
		t.Fatalf("pr link = %+v, want acme/widgets #42", *pr)
	}
	// First seen is the transcript record's own time, not the scan time.
	want := time.Date(2026, 12, 1, 10, 0, 10, 0, time.UTC)
	if !pr.FirstSeen.Equal(want) {
		t.Fatalf("FirstSeen = %v, want %v", pr.FirstSeen, want)
	}
	es, err := Errors(db, s.ID)
	if err != nil {
		t.Fatalf("Errors: %v", err)
	}
	for _, e := range es {
		if e.FirstAt.IsZero() || e.LastAt.Before(e.FirstAt) {
			t.Fatalf("error row %+v: bad first/last", e)
		}
	}
}

func TestScanIncrementalPicksUpOnlyAppendedLines(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	mustScan(t, db, s)

	appendFile(t, s.TranscriptPath,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t9","content":"https://github.com/acme/widgets/pull/43","is_error":true}]},"uuid":"u9","timestamp":"2026-12-01T11:00:00.000Z","sessionId":"s1"}`+"\n")
	nl, ne := mustScan(t, db, s)
	if nl != 1 || ne != 1 {
		t.Fatalf("scan after append = (%d, %d), want (1, 1)", nl, ne)
	}
	got := errorCounts(t, db, s.ID)
	if got[ErrTool] != 2 || got[ErrAPI] != 1 {
		t.Fatalf("errors after append = %v, want tool_error 2 and api_error still 1", got)
	}

	// A torn trailing line (no newline yet) is not consumed.
	torn := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t10","content":"https://github.com/acme/widgets/pull/44","is_error":true}]},"uuid":"u10","timestamp":"2026-12-01T11:01:00.000Z","sessionId":"s1"}`
	appendFile(t, s.TranscriptPath, torn)
	if nl, ne := mustScan(t, db, s); nl != 0 || ne != 0 {
		t.Fatalf("scan with torn tail = (%d, %d), want (0, 0)", nl, ne)
	}
	appendFile(t, s.TranscriptPath, "\n")
	if nl, ne := mustScan(t, db, s); nl != 1 || ne != 1 {
		t.Fatalf("scan after the line completed = (%d, %d), want (1, 1)", nl, ne)
	}
	if got := errorCounts(t, db, s.ID); got[ErrTool] != 3 {
		t.Fatalf("tool_error = %d, want 3", got[ErrTool])
	}
}

func TestScanTruncatedFileResetsCursor(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "codex", TranscriptPath: copyFixture(t, "codex.jsonl")}
	mustScan(t, db, s)

	short := `{"timestamp":"2026-12-02T09:00:00.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"https://github.com/acme/other/pull/77"}}` + "\n"
	if err := os.WriteFile(s.TranscriptPath, []byte(short), 0o600); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	nl, _ := mustScan(t, db, s)
	if nl != 1 {
		t.Fatalf("scan after truncation found %d new links, want 1", nl)
	}
	found := false
	for _, u := range linkURLs(t, db, s.ID) {
		if u == "pr https://github.com/acme/other/pull/77" {
			found = true
		}
	}
	if !found {
		t.Fatalf("link from the truncated-and-rewritten file not found: %q", linkURLs(t, db, s.ID))
	}
}

func TestScanRotatedFileResetsCursor(t *testing.T) {
	db := openTestDB(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	first := `{"timestamp":"2026-12-01T09:00:00.000Z","type":"session_meta","payload":{"id":"old"}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Session{ID: "s1", Tool: "codex", TranscriptPath: path}
	mustScan(t, db, s)

	// Rotate: the old file moves away and a new, longer one takes its path.
	if err := os.Rename(path, filepath.Join(dir, "rollout.jsonl.1")); err != nil {
		t.Fatal(err)
	}
	second := `{"timestamp":"2026-12-02T09:00:00.000Z","type":"session_meta","payload":{"id":"new-session-with-a-longer-id"}}` + "\n" +
		`{"timestamp":"2026-12-02T09:00:01.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"https://github.com/acme/rotated/issues/5"}}` + "\n"
	if err := os.WriteFile(path, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if nl, _ := mustScan(t, db, s); nl != 1 {
		t.Fatalf("scan after rotation found %d links, want 1 (cursor must reset to 0)", nl)
	}
}

func TestScanRewrittenSameInodeResetsCursor(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "pi", TranscriptPath: copyFixture(t, "pi.jsonl")}
	mustScan(t, db, s)
	data, err := os.ReadFile(s.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	// Rewritten in place with different leading bytes and a longer body:
	// size alone cannot tell, the head signature must.
	rewritten := `{"type":"session","id":"p2-rewritten","timestamp":"2026-12-03T12:00:00.000Z","cwd":"/elsewhere"}` + "\n" +
		strings.Repeat(`{"type":"thinking_level_change","timestamp":"2026-12-03T12:00:01.000Z"}`+"\n", 1+len(data)/60) +
		`{"type":"message","timestamp":"2026-12-03T12:00:02.000Z","message":{"role":"toolResult","toolCallId":"z","isError":false,"content":[{"type":"text","text":"https://github.com/acme/again/pull/8"}]}}` + "\n"
	if err := os.WriteFile(s.TranscriptPath, []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	if nl, _ := mustScan(t, db, s); nl != 1 {
		t.Fatalf("scan after in-place rewrite found %d links, want 1", nl)
	}
}

func TestScanGeminiRewriteDoesNotDoubleCount(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
	mustScan(t, db, s)
	data, err := os.ReadFile(s.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	// Gemini rewrites the whole document each turn; add one more error.
	doc := strings.Replace(string(data), "\n  ]\n}", `,
    {"id": "4", "timestamp": "2026-12-01T13:00:04.000Z", "type": "error", "content": "429 Too Many Requests"}
  ]
}`, 1)
	if doc == string(data) {
		t.Fatal("fixture shape changed: could not append a message")
	}
	if err := os.WriteFile(s.TranscriptPath, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	nl, ne := mustScan(t, db, s)
	if nl != 0 || ne != 1 {
		t.Fatalf("scan of rewritten gemini doc = (%d, %d), want (0, 1)", nl, ne)
	}
	want := map[ErrorKind]int64{ErrTool: 1, ErrAuth: 1, ErrRateLimit: 1}
	if got := errorCounts(t, db, s.ID); !equalCounts(got, want) {
		t.Fatalf("errors = %v, want %v", got, want)
	}
}

// TestPrivacyNoTranscriptTextInAnyRow is the slice's privacy gate: after
// scanning every fixture, no column of any row of any table holds fixture
// prompt, tool or error text.
func TestPrivacyNoTranscriptTextInAnyRow(t *testing.T) {
	db := openTestDB(t)
	for _, f := range []struct{ tool, name string }{
		{"claude", "claude.jsonl"}, {"codex", "codex.jsonl"}, {"pi", "pi.jsonl"}, {"gemini", "gemini.json"},
	} {
		mustScan(t, db, Session{ID: "s-" + f.tool, Tool: f.tool, TranscriptPath: copyFixture(t, f.name)})
	}
	forbidden := []string{fixtureSecret, "please open", "Overloaded", "Unauthorized", "usage limit", "no such file", "utm=", "issuecomment", "discussion"}
	tables := []string{"obs_session_link", "obs_session_error", "obs_scan_cursor"}
	rows := 0
	for _, table := range tables {
		dump := dumpTable(t, db, table)
		rows += len(dump)
		for _, line := range dump {
			for _, f := range forbidden {
				if strings.Contains(line, f) {
					t.Errorf("table %s row %q contains transcript text %q", table, line, f)
				}
			}
		}
	}
	if rows == 0 {
		t.Fatal("no rows written: the privacy check proved nothing")
	}
}

func dumpTable(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("SELECT * FROM " + table) // #nosec G202 -- fixed table names in a test
	if err != nil {
		t.Fatalf("select %s: %v", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		for _, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			fmt.Fprintf(&sb, "%v|", v)
		}
		out = append(out, sb.String())
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScanNeverWritesTranscript(t *testing.T) {
	db := openTestDB(t)
	path := copyFixture(t, "claude.jsonl")
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	mustScan(t, db, Session{ID: "s1", Tool: "claude", TranscriptPath: path})
	after, _ := os.ReadFile(path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || !info.ModTime().Equal(old) || info.Mode().Perm() != 0o400 {
		t.Fatalf("transcript changed by Scan (mtime %v, mode %v)", info.ModTime(), info.Mode().Perm())
	}
}

func TestScanUnsupportedAndMissing(t *testing.T) {
	db := openTestDB(t)
	for _, tool := range []string{"hermes", "aider", "shell", ""} {
		s := Session{ID: "x", Tool: tool, TranscriptPath: copyFixture(t, "claude.jsonl")}
		_, _, err := Scan(context.Background(), db, rootsOf(s), s)
		if !errors.Is(err, ErrUnsupportedTool) {
			t.Fatalf("Scan(tool=%q) err = %v, want ErrUnsupportedTool", tool, err)
		}
	}
	gone := Session{ID: "x", Tool: "claude", TranscriptPath: filepath.Join(t.TempDir(), "gone.jsonl")}
	nl, ne, err := Scan(context.Background(), db, rootsOf(gone), gone)
	if err != nil || nl != 0 || ne != 0 {
		t.Fatalf("Scan(missing file) = (%d, %d, %v), want (0, 0, nil)", nl, ne, err)
	}
	noID := Session{Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	if _, _, err := Scan(context.Background(), db, rootsOf(noID), noID); err == nil {
		t.Fatal("Scan with empty session id: want an error")
	}
}

func TestScanKeepsSessionsApart(t *testing.T) {
	db := openTestDB(t)
	mustScan(t, db, Session{ID: "a", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")})
	mustScan(t, db, Session{ID: "b", Tool: "pi", TranscriptPath: copyFixture(t, "pi.jsonl")})
	if got := linkURLs(t, db, "b"); len(got) != 1 {
		t.Fatalf("session b links = %q, want only its own one", got)
	}
	if got := errorCounts(t, db, "a"); got[ErrAuth] != 1 {
		t.Fatalf("session a errors = %v", got)
	}
}

func TestEnsureSchemaIdempotent(t *testing.T) {
	db := openTestDB(t)
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
}

func TestPrune(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	mustScan(t, db, s)

	// Fixture records are dated 2026-12-01; a cutoff before that keeps all.
	n, err := Prune(db, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || n != 0 {
		t.Fatalf("Prune(before records) = (%d, %v), want (0, nil)", n, err)
	}
	if len(linkURLs(t, db, s.ID)) != 3 {
		t.Fatal("links pruned too early")
	}
	// The session is still scanned (its cursor was just written): its
	// links stay, since the scan reads only new data and could never add
	// them back; its old error counts go.
	n, err = Prune(db, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if n != 4 {
		t.Fatalf("Prune removed %d rows, want 4 (the error kinds; a live session keeps its links)", n)
	}
	if len(linkURLs(t, db, s.ID)) != 3 || len(errorCounts(t, db, s.ID)) != 0 {
		t.Fatalf("after prune: links %q errors %v, want 3 links and no errors", linkURLs(t, db, s.ID), errorCounts(t, db, s.ID))
	}
	// The cursor survives: a rescan of the unchanged file does not bring
	// pruned rows back.
	if nl, ne := mustScan(t, db, s); nl != 0 || ne != 0 {
		t.Fatalf("rescan after prune = (%d, %d), want (0, 0)", nl, ne)
	}
}

// A link first seen long ago in a session that is still scanned stays; a
// session not scanned since the cutoff loses its links with its cursor.
func TestPruneLinksFollowSessionActivity(t *testing.T) {
	old := now
	t.Cleanup(func() { now = old })
	db := openTestDB(t)
	live := Session{ID: "live", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	idle := Session{ID: "idle", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	now = func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }
	mustScan(t, db, live)
	mustScan(t, db, idle)

	later := time.Date(2027, 3, 12, 0, 0, 0, 0, time.UTC)
	now = func() time.Time { return later }
	mustScan(t, db, live) // unchanged transcript, still scanned
	if _, err := Prune(db, later.Add(-DefaultRetention)); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if got := linkURLs(t, db, live.ID); len(got) != 3 {
		t.Fatalf("live session links after prune = %q, want its 3 links", got)
	}
	if got := linkURLs(t, db, idle.ID); len(got) != 0 {
		t.Fatalf("idle session links after prune = %q, want none", got)
	}
}

// TestPruneKeepsCursorOfIdleLiveSession: a live session whose transcript
// stops growing is still scanned, so its cursor must stay fresh and survive
// Prune; otherwise the next scan re-reads from 0 and re-adds pruned rows.
func TestPruneKeepsCursorOfIdleLiveSession(t *testing.T) {
	for _, f := range []struct{ tool, name string }{
		{"claude", "claude.jsonl"},
		{"gemini", "gemini.json"},
	} {
		t.Run(f.tool, func(t *testing.T) {
			old := now
			t.Cleanup(func() { now = old })
			db := openTestDB(t)
			s := Session{ID: "s1", Tool: f.tool, TranscriptPath: copyFixture(t, f.name)}

			now = func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }
			mustScan(t, db, s)

			// 100 days later the transcript is unchanged but still scanned.
			later := time.Date(2027, 3, 12, 0, 0, 0, 0, time.UTC)
			now = func() time.Time { return later }
			if nl, ne := mustScan(t, db, s); nl != 0 || ne != 0 {
				t.Fatalf("rescan of unchanged transcript = (%d, %d), want (0, 0)", nl, ne)
			}
			if _, err := Prune(db, later.Add(-DefaultRetention)); err != nil {
				t.Fatalf("Prune: %v", err)
			}
			if nl, ne := mustScan(t, db, s); nl != 0 || ne != 0 {
				t.Fatalf("scan after prune = (%d, %d), want (0, 0): cursor of a live session was pruned", nl, ne)
			}
		})
	}
}

// TestScanGeminiIncompleteDocumentKeepsCounts: a Gemini document caught
// mid-rewrite (cut short) or without a messages array must not replace the
// stored totals or move the cursor.
func TestScanGeminiIncompleteDocumentKeepsCounts(t *testing.T) {
	tests := []struct {
		name   string
		mangle func(string) string
	}{
		{"no messages field", func(string) string { return `{"sessionId":"g","lastUpdated":"2026-12-01T13:00:00.000Z"}` }},
		{"cut inside messages", func(d string) string { return d[:strings.LastIndex(d, "]")-1] }},
		{"cut after messages", func(d string) string { return d[:strings.LastIndex(d, "]")+1] }},
		{"messages not closed", func(d string) string { return d[:strings.LastIndex(d, "]")] }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openTestDB(t)
			s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
			mustScan(t, db, s)
			want := errorCounts(t, db, s.ID)
			if len(want) == 0 {
				t.Fatal("fixture yields no errors")
			}
			data, err := os.ReadFile(s.TranscriptPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.TranscriptPath, []byte(tt.mangle(string(data))), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Scan(context.Background(), db, rootsOf(s), s); err == nil {
				t.Fatal("Scan of an incomplete gemini document succeeded, want an error")
			}
			if got := errorCounts(t, db, s.ID); !equalCounts(got, want) {
				t.Fatalf("errors after incomplete document = %v, want unchanged %v", got, want)
			}
			// Restored, the document scans again without double counting.
			if err := os.WriteFile(s.TranscriptPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, ne := mustScan(t, db, s); ne != 0 {
				t.Fatalf("rescan of restored document counted %d new errors, want 0", ne)
			}
		})
	}
}

// TestScanCopiedHistoryDoesNotDoubleCount: when the cursor resets because
// the same history shows up in a new file (resume or fork copying it, an
// atomic rewrite, a copy), error counts must not double.
func TestScanCopiedHistoryDoesNotDoubleCount(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	mustScan(t, db, s)
	want := errorCounts(t, db, s.ID)
	if len(want) == 0 {
		t.Fatal("fixture yields no errors")
	}
	data, err := os.ReadFile(s.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	// Same content at a new path (new inode).
	s.TranscriptPath = filepath.Join(t.TempDir(), "copied.jsonl")
	if err := os.WriteFile(s.TranscriptPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ne := mustScan(t, db, s); ne != 0 {
		t.Fatalf("scan of copied history counted %d new errors, want 0", ne)
	}
	if got := errorCounts(t, db, s.ID); !equalCounts(got, want) {
		t.Fatalf("errors after copy = %v, want unchanged %v", got, want)
	}
	// New records after the copied history are still counted once.
	appendFile(t, s.TranscriptPath,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t9","content":"x","is_error":true}]},"uuid":"u9","timestamp":"2026-12-01T11:00:00.000Z","sessionId":"s1"}`+"\n")
	if _, ne := mustScan(t, db, s); ne != 1 {
		t.Fatalf("scan after append counted %d new errors, want 1", ne)
	}
	if got := errorCounts(t, db, s.ID); got[ErrTool] != want[ErrTool]+1 {
		t.Fatalf("tool_error = %d, want %d", got[ErrTool], want[ErrTool]+1)
	}
}

// TestScanConcurrentScansCountOnce: a Scan that loses a race with another
// Scan of the same session must not add its counts on top.
func TestScanConcurrentScansCountOnce(t *testing.T) {
	db := openTestDB(t)
	s := Session{ID: "s1", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	ran := false
	beforeCommit = func() {
		if ran {
			return
		}
		ran = true
		mustScan(t, db, s) // the other scan commits first
	}
	t.Cleanup(func() { beforeCommit = nil })
	if nl, ne := mustScan(t, db, s); nl != 0 || ne != 0 {
		t.Fatalf("losing scan = (%d, %d), want (0, 0)", nl, ne)
	}
	beforeCommit = nil
	ref := openTestDB(t)
	mustScan(t, ref, Session{ID: "s1", Tool: "claude", TranscriptPath: s.TranscriptPath})
	if got, want := errorCounts(t, db, s.ID), errorCounts(t, ref, s.ID); !equalCounts(got, want) {
		t.Fatalf("errors after racing scans = %v, want %v", got, want)
	}
}

// TestScanGeminiDocumentEdgeCases: trailing data after the document is
// rejected, a kind gone from a rewritten document is dropped, an unrelated
// field of any shape is skipped, and a syntax error never quotes the
// document.
func TestScanGeminiDocumentEdgeCases(t *testing.T) {
	write := func(t *testing.T, path, doc string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("trailing data", func(t *testing.T) {
		for _, tail := range []string{"x", "{}", `{"messages":[]}`} {
			db := openTestDB(t)
			s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
			data, _ := os.ReadFile(s.TranscriptPath)
			write(t, s.TranscriptPath, string(data)+"\n"+tail)
			if _, _, err := Scan(context.Background(), db, rootsOf(s), s); err == nil {
				t.Fatalf("Scan of a document followed by %q succeeded, want an error", tail)
			}
			if got := errorCounts(t, db, s.ID); len(got) != 0 {
				t.Fatalf("errors written for a document with trailing data: %v", got)
			}
		}
	})
	t.Run("trailing whitespace is fine", func(t *testing.T) {
		db := openTestDB(t)
		s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
		data, _ := os.ReadFile(s.TranscriptPath)
		write(t, s.TranscriptPath, string(data)+"\n\n  \t\n")
		mustScan(t, db, s)
	})
	t.Run("kind gone after rewrite", func(t *testing.T) {
		db := openTestDB(t)
		s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
		mustScan(t, db, s)
		if len(errorCounts(t, db, s.ID)) == 0 {
			t.Fatal("fixture yields no errors")
		}
		write(t, s.TranscriptPath, `{"sessionId":"g1","messages":[{"id":"1","timestamp":"2026-12-01T13:00:01.000Z","type":"user","content":"hi there"}]}`)
		mustScan(t, db, s)
		if got := errorCounts(t, db, s.ID); len(got) != 0 {
			t.Fatalf("errors after rewrite without errors = %v, want none", got)
		}
	})
	t.Run("unrelated nested field is skipped", func(t *testing.T) {
		db := openTestDB(t)
		s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
		data, _ := os.ReadFile(s.TranscriptPath)
		doc := strings.Replace(string(data), `"projectHash": "abc",`,
			`"projectHash": "abc", "extra": {"a": [1, {"b": "c"}, [true, null]], "d": "https://github.com/acme/hidden/pull/9"},`, 1)
		write(t, s.TranscriptPath, doc)
		mustScan(t, db, s)
		want := []string{"pr https://github.com/acme/site/pull/5"}
		if got := linkURLs(t, db, s.ID); !equalStrings(got, want) {
			t.Fatalf("links = %q, want %q", got, want)
		}
	})
	t.Run("syntax error does not quote the document", func(t *testing.T) {
		db := openTestDB(t)
		s := Session{ID: "g", Tool: "gemini", TranscriptPath: copyFixture(t, "gemini.json")}
		write(t, s.TranscriptPath, `{"messages":[Z]}`)
		_, _, err := Scan(context.Background(), db, rootsOf(s), s)
		if err == nil {
			t.Fatal("Scan of a malformed document succeeded")
		}
		if strings.Contains(err.Error(), "Z") {
			t.Fatalf("error %q quotes the document", err)
		}
	})
}

// TestPruneNeverStrandsLinks: Prune never drops links that the cursor would
// then skip. A session not scanned since the cutoff loses its links and its
// cursor together, so its next scan re-reads the transcript from the start
// and the links come back; a session still scanned keeps both.
func TestPruneNeverStrandsLinks(t *testing.T) {
	old := now
	t.Cleanup(func() { now = old })
	db := openTestDB(t)
	idle := Session{ID: "idle", Tool: "claude", TranscriptPath: copyFixture(t, "claude.jsonl")}
	now = func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }
	mustScan(t, db, idle)
	want := linkURLs(t, db, idle.ID)
	if len(want) == 0 {
		t.Fatal("fixture yields no links")
	}

	later := time.Date(2027, 3, 12, 0, 0, 0, 0, time.UTC)
	now = func() time.Time { return later }
	if _, err := Prune(db, later.Add(-DefaultRetention)); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	var cursors int
	if err := db.QueryRow(`SELECT COUNT(*) FROM obs_scan_cursor WHERE session_id = ?`, idle.ID).Scan(&cursors); err != nil {
		t.Fatal(err)
	}
	if got := linkURLs(t, db, idle.ID); len(got) != 0 || cursors != 0 {
		t.Fatalf("idle session after prune: links %q cursors %d, want both gone", got, cursors)
	}
	// The session wakes up: the scan starts over and finds its links again.
	if nl, _ := mustScan(t, db, idle); nl != len(want) {
		t.Fatalf("rescan after prune found %d links, want %d", nl, len(want))
	}
	if got := linkURLs(t, db, idle.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("links after rescan = %q, want %q", got, want)
	}
}
