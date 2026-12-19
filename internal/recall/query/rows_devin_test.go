package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// devinFixtureSchema is the part of Devin's sessions.db schema the rows
// reader reads, column for column as `devin` creates it.
const devinFixtureSchema = `
CREATE TABLE sessions (
  id TEXT PRIMARY KEY,
  working_directory TEXT NOT NULL,
  backend_type TEXT NOT NULL,
  model TEXT NOT NULL,
  agent_mode TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  last_activity_at INTEGER NOT NULL, title TEXT, main_chain_id INTEGER, shell_last_seen_index INTEGER DEFAULT 0, cogs_json TEXT, workspace_dirs TEXT, hidden INTEGER NOT NULL DEFAULT 0, metadata TEXT);
CREATE TABLE message_nodes (
  row_id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  node_id INTEGER NOT NULL,
  parent_node_id INTEGER,
  chat_message TEXT NOT NULL,
  created_at INTEGER NOT NULL, metadata TEXT,
  FOREIGN KEY (session_id) REFERENCES sessions(id),
  UNIQUE(session_id, node_id));
CREATE TABLE tool_call_state (
  session_id TEXT NOT NULL,
  tool_call_id TEXT NOT NULL,
  tool_call_json TEXT,
  tool_call_update_json TEXT, source_node_ids TEXT,
  PRIMARY KEY (session_id, tool_call_id),
  FOREIGN KEY (session_id) REFERENCES sessions(id));`

// devinFixture is testdata/rows/devin-session.json: a trimmed real sample
// of one Devin session (see its _comment).
type devinFixture struct {
	Session struct {
		ID               string `json:"id"`
		WorkingDirectory string `json:"working_directory"`
		BackendType      string `json:"backend_type"`
		Model            string `json:"model"`
		AgentMode        string `json:"agent_mode"`
		CreatedAt        int64  `json:"created_at"`
		LastActivityAt   int64  `json:"last_activity_at"`
		Title            string `json:"title"`
		MainChainID      int64  `json:"main_chain_id"`
	} `json:"session"`
	MessageNodes []struct {
		NodeID       int64           `json:"node_id"`
		ParentNodeID *int64          `json:"parent_node_id"`
		CreatedAt    int64           `json:"created_at"`
		ChatMessage  json.RawMessage `json:"chat_message"`
	} `json:"message_nodes"`
	ToolCallState []struct {
		ToolCallID         string          `json:"tool_call_id"`
		ToolCallJSON       json.RawMessage `json:"tool_call_json"`
		ToolCallUpdateJSON json.RawMessage `json:"tool_call_update_json"`
	} `json:"tool_call_state"`
}

// devinExec writes to the test store the way Devin writes to its own: the
// store is in WAL mode (the live sessions.db has -wal and -shm files), so a
// follow reader polling it never blocks the writer, and a busy timeout
// covers a checkpoint in progress. With the default rollback journal and no
// timeout, a write that landed during a poll failed with SQLITE_BUSY.
func devinExec(t *testing.T, path, stmt string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

// devinStore builds a sessions.db from the fixture and returns its source.
func devinStore(t *testing.T) RowsSource {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "rows", "devin-session.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx devinFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sessions.db")
	devinExec(t, path, devinFixtureSchema)
	s := fx.Session
	devinExec(t, path, `INSERT INTO sessions (id, working_directory, backend_type, model, agent_mode, created_at, last_activity_at, title, main_chain_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.WorkingDirectory, s.BackendType, s.Model, s.AgentMode, s.CreatedAt, s.LastActivityAt, s.Title, s.MainChainID)
	src := RowsSource{Harness: DevinHarness, Path: path, NativeID: s.ID}
	for _, n := range fx.MessageNodes {
		var parent any
		if n.ParentNodeID != nil {
			parent = *n.ParentNodeID
		}
		devinExec(t, path, `INSERT INTO message_nodes (session_id, node_id, parent_node_id, chat_message, created_at) VALUES (?, ?, ?, ?, ?)`,
			s.ID, n.NodeID, parent, string(n.ChatMessage), n.CreatedAt)
	}
	for _, st := range fx.ToolCallState {
		devinExec(t, path, `INSERT INTO tool_call_state (session_id, tool_call_id, tool_call_json, tool_call_update_json) VALUES (?, ?, ?, ?)`,
			s.ID, st.ToolCallID, string(st.ToolCallJSON), string(st.ToolCallUpdateJSON))
	}
	return src
}

// addDevinNode appends a message under parent (nil for a root) and makes it
// the chain head.
func addDevinNode(t *testing.T, src RowsSource, node int64, parent any, msg string) {
	t.Helper()
	devinExec(t, src.Path, `INSERT INTO message_nodes (session_id, node_id, parent_node_id, chat_message, created_at) VALUES (?, ?, ?, ?, 1796000000)`, src.NativeID, node, parent, msg)
	setDevinHead(t, src, node)
}

func setDevinHead(t *testing.T, src RowsSource, node int64) {
	t.Helper()
	devinExec(t, src.Path, `UPDATE sessions SET main_chain_id = ?, last_activity_at = last_activity_at + 1 WHERE id = ?`, node, src.NativeID)
}

const (
	devinNewCall   = `{"message_id":"m-new","role":"assistant","content":"Running the build.","tool_calls":[{"id":"call_new","name":"exec","arguments":{"command":"go build ./..."},"index":0,"kind":"function"}],"metadata":{"created_at":"2026-11-30T00:00:00Z","telemetry":{"source":"assistant","operation":"inference"}}}`
	devinNewResult = `{"message_id":"m-res","role":"tool","content":"exit status 1","tool_call_id":"call_new","metadata":{"created_at":"2026-11-30T00:00:01Z","telemetry":{"source":"tool_result","operation":"exec"},"extensions":{"chisel/tool_result_meta":{"success":false,"kind":"execute"},"chisel/terminal_output":{"text":"exit status 1","exit":{"terminal_id":"t1","exit_code":1}}}}}`
)

// devinFixtureRowIDs is the fixture's main chain as rows, in order: the
// system prompt, the partial copy and the abandoned branch are not on it.
var devinFixtureRowIDs = []string{
	"ad8a4baf-c20d-4c41-82cd-e229a86add85",
	"68acb0ff-1df3-4668-904f-c74fa00f5ceb",
	"6b037967-4d35-48fb-9e58-5a4074426388#thinking",
	"6b037967-4d35-48fb-9e58-5a4074426388",
	"exec:0#b9cabe88f5224c5ca98e6242e554d1a7",
	"a074ebf0-055f-4129-a86e-81866ddc97dc#thinking",
	"a074ebf0-055f-4129-a86e-81866ddc97dc",
	"call_a388f89eaad00ce3#36d74d4aa0ad4558b1ea39ec73b3635c",
	"43c5bf0f-9f22-4b0c-9795-cfa8642ffa6a",
	"call_aa0e3890b5eaecaa#6be54ccfc9a74ce593a2bf37924b298d",
	"d0579fbd-389b-434a-9999-210fe941ae8f",
	"8154f4df-4e01-4b39-bd62-cc8b1ef43a7d",
	"013b4ba7-bd21-4c9d-a014-59c8a59df764#thinking",
	"013b4ba7-bd21-4c9d-a014-59c8a59df764",
}

func rowIDs(rows []Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func readDevin(t *testing.T, src RowsSource, opts RowsOptions) RowsTimeline {
	t.Helper()
	tl, err := ReadRows(context.Background(), src, opts)
	if err != nil {
		t.Fatalf("ReadRows(devin, %+v): %v", opts, err)
	}
	return tl
}

func TestRowsDevinMapping(t *testing.T) {
	tl := readDevin(t, devinStore(t), RowsOptions{})
	if got := rowIDs(tl.Turns); !reflect.DeepEqual(got, devinFixtureRowIDs) {
		t.Fatalf("row ids:\n got %v\nwant %v", got, devinFixtureRowIDs)
	}
	if tl.ThroughCursor == "" || tl.BeforeCursor == "" {
		t.Fatalf("cursors missing: %+v", tl)
	}
	tests := []struct {
		id, kind, title, bodyPrefix, detailPrefix string
		finished                                  bool
		meta                                      map[string]any
		summary                                   string
	}{
		{id: "ad8a4baf-c20d-4c41-82cd-e229a86add85", kind: "compaction", title: "Context compacted", bodyPrefix: "You are continuing work from a previous conversation thread."},
		{id: "68acb0ff-1df3-4668-904f-c74fa00f5ceb", kind: "user", bodyPrefix: "CI on fork PR #9"},
		{id: "6b037967-4d35-48fb-9e58-5a4074426388#thinking", kind: "thinking", title: "Thinking"},
		{id: "6b037967-4d35-48fb-9e58-5a4074426388", kind: "assistant", bodyPrefix: "Let me look at the actual failure messages"},
		{id: "exec:0#b9cabe88f5224c5ca98e6242e554d1a7", kind: "bash", title: "cd /home/user/agent-deck/.worktrees/devin-tool && grep -n -A 8", bodyPrefix: "Output from command in shell 4bb1dd:", detailPrefix: "cd /home/user/agent-deck/.worktrees/devin-tool && grep", finished: true, meta: map[string]any{"tool_name": "exec", "exit_code": 0}},
		{id: "call_a388f89eaad00ce3#36d74d4aa0ad4558b1ea39ec73b3635c", kind: "read", title: "Read file", bodyPrefix: "<file-view", detailPrefix: "/home/user/agent-deck/.worktrees/devin-tool/internal/session/devin_session_persist.go", finished: true, meta: map[string]any{"tool_name": "read"}},
		{id: "call_aa0e3890b5eaecaa#6be54ccfc9a74ce593a2bf37924b298d", kind: "edit", title: "Edit file", bodyPrefix: "The file /home/user", detailPrefix: "/home/user/agent-deck/.worktrees/devin-tool/internal/statedb/statedb.go", finished: true, meta: map[string]any{"tool_name": "edit", "added": 9, "removed": 0}, summary: "Added 9 lines, removed 0 lines"},
		{id: "d0579fbd-389b-434a-9999-210fe941ae8f", kind: "system", title: "[Response interrupted by user]"},
		{id: "8154f4df-4e01-4b39-bd62-cc8b1ef43a7d", kind: "user", bodyPrefix: "Correction to .devin-task.md"},
		{id: "013b4ba7-bd21-4c9d-a014-59c8a59df764", kind: "assistant", bodyPrefix: "Phase 1 complete"},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			row, ok := rowByID(tl.Turns, tt.id)
			if !ok {
				t.Fatal("row missing")
			}
			if row.Kind != tt.kind || (tt.title == "") != (row.Title == "") || !strings.HasPrefix(row.Title, tt.title) {
				t.Errorf("kind/title = %q/%q, want %q/%q", row.Kind, row.Title, tt.kind, tt.title)
			}
			if !strings.HasPrefix(row.Body, tt.bodyPrefix) || !strings.HasPrefix(row.Detail, tt.detailPrefix) {
				t.Errorf("body/detail = %.60q/%.60q, want prefixes %q/%q", row.Body, row.Detail, tt.bodyPrefix, tt.detailPrefix)
			}
			if tt.finished != (row.Finished != nil && *row.Finished) {
				t.Errorf("finished = %v, want %v", row.Finished, tt.finished)
			}
			if tt.finished && (row.IsError == nil || *row.IsError || row.ToolID != tt.id) {
				t.Errorf("tool result: is_error=%v tool_id=%q", row.IsError, row.ToolID)
			}
			for k, v := range tt.meta {
				if row.Meta[k] != v {
					t.Errorf("meta[%s] = %v, want %v", k, row.Meta[k], v)
				}
			}
			if tt.summary != "" && row.Summary != tt.summary {
				t.Errorf("summary = %q, want %q", row.Summary, tt.summary)
			}
			if row.RawType != devinRawType || row.TS == "" {
				t.Errorf("raw_type/ts = %q/%q", row.RawType, row.TS)
			}
		})
	}
}

// TestRowsDevinPaging pages the fixture backwards from a tail and gets every
// row exactly once, in order.
func TestRowsDevinPaging(t *testing.T) {
	src := devinStore(t)
	tl := readDevin(t, src, RowsOptions{Tail: 4})
	got := rowIDs(tl.Turns)
	if want := devinFixtureRowIDs[len(devinFixtureRowIDs)-4:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("tail = %v, want %v", got, want)
	}
	for before := tl.BeforeCursor; before != ""; {
		page := readDevin(t, src, RowsOptions{Before: before, Limit: 5})
		if len(page.Turns) == 0 {
			break
		}
		got = append(rowIDs(page.Turns), got...)
		before = page.BeforeCursor
	}
	if !reflect.DeepEqual(got, devinFixtureRowIDs) {
		t.Fatalf("paged rows:\n got %v\nwant %v", got, devinFixtureRowIDs)
	}
}

// TestRowsDevinSince resumes after the fixture: a new tool call arrives as a
// row, and its result as an update to a row the client already holds.
func TestRowsDevinSince(t *testing.T) {
	src := devinStore(t)
	cursor := readDevin(t, src, RowsOptions{}).ThroughCursor
	if tl := readDevin(t, src, RowsOptions{Since: cursor}); len(tl.Turns)+len(tl.Updates) != 0 {
		t.Fatalf("unchanged store returned rows: %+v", tl)
	}
	addDevinNode(t, src, 15, 13, devinNewCall)
	tl := readDevin(t, src, RowsOptions{Since: cursor})
	if got := rowIDs(tl.Turns); !reflect.DeepEqual(got, []string{"m-new", "call_new"}) {
		t.Fatalf("new rows = %v", got)
	}
	if call := tl.Turns[1]; call.Kind != "bash" || call.Title != "go build ./..." || call.Finished == nil || *call.Finished {
		t.Errorf("pending call row: %+v", call)
	}
	addDevinNode(t, src, 16, 15, devinNewResult)
	tl = readDevin(t, src, RowsOptions{Since: tl.ThroughCursor})
	if len(tl.Turns) != 0 || len(tl.Updates) != 1 {
		t.Fatalf("result read: turns %v updates %v", rowIDs(tl.Turns), rowIDs(tl.Updates))
	}
	u := tl.Updates[0]
	if u.ID != "call_new" || u.Finished == nil || !*u.Finished || u.IsError == nil || !*u.IsError || u.Summary != "Exit code 1" || u.Meta["exit_code"] != 1 || u.Body != "exit status 1" {
		t.Errorf("result update: %+v", u)
	}
}

// TestRowsDevinPartialCopyKeepsCursor reads while the head is Devin's
// partial copy of a message; the final copy that replaces it keeps the
// message_id, so the cursor resumes without a resync or a duplicate row.
func TestRowsDevinPartialCopyKeepsCursor(t *testing.T) {
	src := devinStore(t)
	setDevinHead(t, src, 4)
	first := readDevin(t, src, RowsOptions{})
	if got, want := rowIDs(first.Turns), devinFixtureRowIDs[:5]; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows at the partial head = %v, want %v", got, want)
	}
	setDevinHead(t, src, 13)
	next := readDevin(t, src, RowsOptions{Since: first.ThroughCursor})
	if got, want := rowIDs(next.Turns), devinFixtureRowIDs[5:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows after the final copy = %v, want %v", got, want)
	}
	if len(next.Updates) != 1 || next.Updates[0].ID != "exec:0#b9cabe88f5224c5ca98e6242e554d1a7" {
		t.Fatalf("the exec result should patch the row read earlier: %v", rowIDs(next.Updates))
	}
}

func TestRowsDevinResync(t *testing.T) {
	tests := []struct {
		name   string
		head   int64 // chain head when the cursor is taken
		move   int64 // chain head when it is resumed
		source func(RowsSource) RowsSource
		cursor func(string) string
		reason string
	}{
		{name: "garbage cursor", head: 13, move: 13, cursor: func(string) string { return "garbage" }, reason: "invalid_cursor"},
		{name: "another devin session", head: 13, move: 13, source: func(s RowsSource) RowsSource { s.NativeID = "other"; return s }, reason: "source_moved"},
		{name: "another store", head: 13, move: 13, source: func(s RowsSource) RowsSource { s.Path += ".copy"; return s }, reason: "source_moved"},
		{name: "chain shortened", head: 13, move: 3, reason: "source_shortened"},
		// Positions 1-3 hold the same nodes, then the head moves to the
		// abandoned branch: position 3 is now a different message.
		{name: "chain rewritten", head: 3, move: 14, reason: "source_rewritten"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := devinStore(t)
			setDevinHead(t, src, tt.head)
			cursor := readDevin(t, src, RowsOptions{}).ThroughCursor
			setDevinHead(t, src, tt.move)
			if tt.cursor != nil {
				cursor = tt.cursor(cursor)
			}
			if tt.source != nil {
				src = tt.source(src)
			}
			_, err := ReadRows(context.Background(), src, RowsOptions{Since: cursor})
			var re *ResyncError
			if !errors.As(err, &re) || re.Reason != tt.reason {
				t.Fatalf("ReadRows err = %v, want resync %s", err, tt.reason)
			}
			if err := CheckFollowCursor(src, cursor); !errors.As(err, &re) || re.Reason != tt.reason {
				t.Fatalf("CheckFollowCursor err = %v, want resync %s", err, tt.reason)
			}
		})
	}
}

func TestRowsDevinMissing(t *testing.T) {
	src := devinStore(t)
	for name, s := range map[string]RowsSource{
		"no such session": {Harness: DevinHarness, Path: src.Path, NativeID: "nope"},
		"no store":        {Harness: DevinHarness, Path: filepath.Join(t.TempDir(), "sessions.db"), NativeID: src.NativeID},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadRows(context.Background(), s, RowsOptions{Tail: 10}); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("err = %v, want os.ErrNotExist", err)
			}
		})
	}
	// A session with no messages yet reads as an empty timeline that a
	// later read resumes.
	devinExec(t, src.Path, `INSERT INTO sessions (id, working_directory, backend_type, model, agent_mode, created_at, last_activity_at) VALUES ('fresh', '/w', 'b', 'm', 'smart', 1, 1)`)
	fresh := RowsSource{Harness: DevinHarness, Path: src.Path, NativeID: "fresh"}
	tl := readDevin(t, fresh, RowsOptions{Tail: 10})
	if len(tl.Turns) != 0 || tl.ThroughCursor == "" {
		t.Fatalf("fresh session: %+v", tl)
	}
	addDevinNode(t, fresh, 1, nil, `{"message_id":"first","role":"user","content":"hello","metadata":{"is_user_input":true}}`)
	if got := rowIDs(readDevin(t, fresh, RowsOptions{Since: tl.ThroughCursor}).Turns); !reflect.DeepEqual(got, []string{"first"}) {
		t.Fatalf("first message = %v", got)
	}
}

// TestRowsFollowDevin follows the store from its end: a tool call and its
// result arrive as a row and an update, and the last cursor resumes.
func TestRowsFollowDevin(t *testing.T) {
	src := devinStore(t)
	after := readDevin(t, src, RowsOptions{Tail: 1}).ThroughCursor
	c := &followCollector{set: newRowSet()}
	stop := startFollow(t, src, after, nil, c)
	addDevinNode(t, src, 15, 13, devinNewCall)
	waitFor(t, "the new tool call", func() bool {
		rows, _ := c.snapshot()
		_, ok := rowByID(rows, "call_new")
		return ok
	})
	addDevinNode(t, src, 16, 15, devinNewResult)
	waitFor(t, "the tool result", func() bool {
		rows, _ := c.snapshot()
		r, _ := rowByID(rows, "call_new")
		return r.Finished != nil && *r.Finished
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	rows, cursors := c.snapshot()
	if got := rowIDs(rows); !reflect.DeepEqual(got, []string{"m-new", "call_new"}) {
		t.Fatalf("followed rows = %v", got)
	}
	last := cursors[len(cursors)-1]
	if err := CheckFollowCursor(src, last); err != nil {
		t.Fatalf("last cursor does not resume: %v", err)
	}
	if tl := readDevin(t, src, RowsOptions{Since: last}); len(tl.Turns)+len(tl.Updates) != 0 {
		t.Fatalf("resume from the last cursor repeats rows: %+v", tl)
	}
}

func TestRowsFollowDevinResync(t *testing.T) {
	src := devinStore(t)
	after := readDevin(t, src, RowsOptions{}).ThroughCursor
	setDevinHead(t, src, 3)
	var got []RowFrame
	err := FollowRows(context.Background(), src, after, 10*time.Millisecond, nil, nil, func(f RowFrame) error { got = append(got, f); return nil })
	if err != nil || len(got) != 1 || got[0].Frame != "resync_required" || got[0].Reason != "source_shortened" {
		t.Fatalf("FollowRows = %v, frames %+v", err, got)
	}
}

// A follow keeps one connection to sessions.db, which would keep reading a
// store that was removed or replaced. Either way the follow answers
// resync_required instead of going quiet.
func TestRowsFollowDevinStoreGone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, src RowsSource)
	}{
		{"removed", func(t *testing.T, src RowsSource) { removeDevinStore(t, src.Path) }},
		{"replaced", func(t *testing.T, src RowsSource) {
			other := devinStore(t)
			removeDevinStore(t, src.Path)
			if err := os.Rename(other.Path, src.Path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := devinStore(t)
			after := readDevin(t, src, RowsOptions{}).ThroughCursor
			frames := make(chan RowFrame, 16)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// extra runs once per poll, after the follow has opened the store
			// and recorded which file it opened: the first call means the
			// baseline is in place, so the change below is seen as a replace.
			ready := make(chan struct{})
			var once sync.Once
			extra := func() []RowFrame { once.Do(func() { close(ready) }); return nil }
			done := make(chan error, 1)
			go func() {
				done <- FollowRows(ctx, src, after, 10*time.Millisecond, nil, extra, func(f RowFrame) error { frames <- f; return nil })
			}()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("follow ended before its first poll: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("follow never reached its first poll")
			}
			tc.change(t, src)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("FollowRows: %v", err)
				}
			case <-time.After(5 * time.Second):
				cancel()
				<-done
				t.Fatal("follow kept running on a store that is gone")
			}
			close(frames)
			var last RowFrame
			for f := range frames {
				last = f
			}
			if last.Frame != "resync_required" || last.Reason != "source_replaced" {
				t.Fatalf("last frame = %+v, want resync_required source_replaced", last)
			}
		})
	}
}

func removeDevinStore(t *testing.T, path string) {
	t.Helper()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestDevinToolKind(t *testing.T) {
	tests := []struct{ name, state, want string }{
		{"exec", "execute", "bash"},
		{"get_output", "", "bash"},
		{"read", "read", "read"},
		{"grep", "search", "read"},
		{"find_file_by_name", "", "read"},
		{"edit", "edit", "edit"},
		{"write", "edit", "edit"},
		{"todo_write", "", "todo"},
		{"run_subagent", "", "subagent"},
		{"ask_user_question", "", "question"},
		{"skill", "", "skill"},
		{"some_mcp_tool", "execute", "bash"},
		{"some_mcp_tool", "fetch", "tool"},
		{"some_mcp_tool", "", "tool"},
	}
	for _, tt := range tests {
		if got := devinToolKind(tt.name, tt.state); got != tt.want {
			t.Errorf("devinToolKind(%q, %q) = %q, want %q", tt.name, tt.state, got, tt.want)
		}
	}
}

// rebuildDevin applies a page to a client's copy of the timeline the way
// the web view does: new rows append, updates patch rows already held.
func rebuildDevin(t *testing.T, held *rowSet, page RowsTimeline, applied map[string]int) {
	t.Helper()
	for _, r := range page.Turns {
		if _, dup := held.idx[r.ID]; dup {
			t.Fatalf("row %s arrived twice", r.ID)
		}
		held.apply(RowFrame{Frame: "row", Row: &r})
		if r.Finished != nil && *r.Finished {
			applied[r.ID]++
		}
	}
	for _, u := range page.Updates {
		if _, ok := held.idx[u.ID]; !ok {
			t.Fatalf("update for %s, a row the client never got", u.ID)
		}
		held.apply(RowFrame{Frame: "update", Row: &u})
		if u.Finished != nil && *u.Finished {
			applied[u.ID]++
		}
	}
}

// TestRowsDevinForwardPagesKeepLimit pages the fixture forward one row at a
// time. A message with thinking, text and a tool call spans three pages,
// each page holds at most one row, and the pages rebuild the one-shot read
// with every tool result applied exactly once.
func TestRowsDevinForwardPagesKeepLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kinds []string
	}{
		{name: "unfiltered"},
		{name: "filtered", kinds: []string{"thinking", "assistant", "bash", "read", "edit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := devinStore(t)
			want := readDevin(t, src, RowsOptions{Kinds: tc.kinds})
			held, applied := newRowSet(), map[string]int{}
			cursor := ""
			for page := 0; ; page++ {
				if page > 2*len(devinFixtureRowIDs) {
					t.Fatal("paging does not end")
				}
				opts := RowsOptions{Since: cursor, Limit: 1, Kinds: tc.kinds}
				tl := readDevin(t, src, opts)
				if len(tl.Turns) > 1 {
					t.Fatalf("page %d holds %d rows: %v", page, len(tl.Turns), rowIDs(tl.Turns))
				}
				rebuildDevin(t, held, tl, applied)
				next := tl.ThroughCursor
				if tc.kinds != nil {
					next = tl.NextCursor
				}
				if len(tl.Turns)+len(tl.Updates) == 0 && next == cursor {
					break
				}
				cursor = next
			}
			if got := held.list(); !reflect.DeepEqual(got, want.Turns) {
				t.Fatalf("paged rows:\n got %v\nwant %v", rowIDs(got), rowIDs(want.Turns))
			}
			for _, r := range want.Turns {
				if r.Finished != nil && *r.Finished && applied[r.ID] != 1 {
					t.Errorf("result for %s applied %d times", r.ID, applied[r.ID])
				}
			}
		})
	}
}

// TestRowsDevinShortPageDecodesOnlyABatch: a one-row page from the start of
// a long session decodes the first batch of nodes, not the whole history,
// so a node that cannot be decoded far down the chain does not fail it.
func TestRowsDevinShortPageDecodesOnlyABatch(t *testing.T) {
	src := devinStore(t)
	parent := int64(13)
	for i := int64(0); i < 2*devinBatch; i++ {
		node := 100 + i
		addDevinNode(t, src, node, parent, fmt.Sprintf(`{"message_id":"fill-%d","role":"user","content":"filler %d","metadata":{"is_user_input":true}}`, i, i))
		parent = node
	}
	addDevinNode(t, src, 999, parent, `{"message_id": not json`)
	tl := readDevin(t, src, RowsOptions{Limit: 1})
	if got := rowIDs(tl.Turns); !reflect.DeepEqual(got, devinFixtureRowIDs[:1]) {
		t.Fatalf("first page = %v", got)
	}
}

// TestRowsFollowDevinSkipsWalkOnSameHead: a follow walks the chain once,
// then while the head stays put it only polls the head, and still sends
// status frames. A new message moves the head and is walked again.
func TestRowsFollowDevinSkipsWalkOnSameHead(t *testing.T) {
	var walks atomic.Int64
	prev := devinChainWalked
	devinChainWalked = func() { walks.Add(1) }
	t.Cleanup(func() { devinChainWalked = prev })
	src := devinStore(t)
	after := readDevin(t, src, RowsOptions{}).ThroughCursor
	walks.Store(0)
	var ticks atomic.Int64
	c := &followCollector{set: newRowSet()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	status := func() *LiveStatus { return &LiveStatus{Running: true} }
	extra := func() []RowFrame { ticks.Add(1); return nil }
	go func() { done <- FollowRows(ctx, src, after, 5*time.Millisecond, status, extra, c.emit) }()
	// Registered after the hook restore, so it runs first: the follow has
	// returned before the hook is put back, even when a wait below fails.
	var stopErr error
	var stopOnce sync.Once
	stop := func() error {
		stopOnce.Do(func() { cancel(); stopErr = <-done })
		return stopErr
	}
	t.Cleanup(func() { _ = stop() })
	waitFor(t, "idle polls", func() bool { return ticks.Load() >= 10 })
	if n := walks.Load(); n != 1 {
		t.Errorf("chain walks over %d idle polls = %d, want 1", ticks.Load(), n)
	}
	addDevinNode(t, src, 15, 13, devinNewCall)
	waitFor(t, "the new tool call", func() bool {
		rows, _ := c.snapshot()
		_, ok := rowByID(rows, "call_new")
		return ok
	})
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n := walks.Load(); n != 2 {
		t.Errorf("chain walks after one new message = %d, want 2", n)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.status) == 0 {
		t.Error("no status frame while idle")
	}
}

// TestDevinResultRowError: a result is an error when Devin marks it failed
// or its command exits nonzero, whichever of the two it records.
func TestDevinResultRowError(t *testing.T) {
	yes, no := true, false
	one, zero := 1, 0
	for _, tc := range []struct {
		name    string
		success *bool
		exit    *int
		want    bool
	}{
		{name: "nothing recorded", want: false},
		{name: "success", success: &yes, want: false},
		{name: "failure", success: &no, want: true},
		{name: "exit 0", exit: &zero, want: false},
		{name: "exit 1 without success", exit: &one, want: true},
		{name: "exit 1 marked success", success: &yes, exit: &one, want: true},
		{name: "exit 0 marked failure", success: &no, exit: &zero, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := devinResultRow(devinNode{toolCallID: "c1", success: tc.success, exitCode: tc.exit}, "out", devinTool{})
			if row.IsError == nil || *row.IsError != tc.want {
				t.Fatalf("is_error = %v, want %v", row.IsError, tc.want)
			}
		})
	}
}

// TestRowsDevinSinceKeepsCursorOnBatchError: when a later batch fails after
// an earlier one was read, since returns the cursor it was given, so the
// next poll reads the dropped rows again instead of skipping them.
func TestRowsDevinSinceKeepsCursorOnBatchError(t *testing.T) {
	src := devinStore(t)
	start, err := devinCursor(src, readDevin(t, src, RowsOptions{}).ThroughCursor)
	if err != nil {
		t.Fatal(err)
	}
	parent := int64(13)
	for i := int64(0); i < devinBatch; i++ {
		node := 100 + i
		addDevinNode(t, src, node, parent, fmt.Sprintf(`{"message_id":"fill-%d","role":"user","content":"filler %d","metadata":{"is_user_input":true}}`, i, i))
		parent = node
	}
	addDevinNode(t, src, 999, parent, `{"message_id": not json`)
	r, err := openDevinReader(src)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	ctx := context.Background()
	chain, err := r.chain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checked := int64(-1)
	frames, next, err := r.since(ctx, chain, start, &checked)
	if err == nil {
		t.Fatalf("since read past an undecodable node: %d frames", len(frames))
	}
	if !reflect.DeepEqual(next, start) {
		t.Fatalf("cursor after a failed batch = %+v, want the input %+v", next, start)
	}
}

// TestRowsDevinBeforeKeepsPartialBoundary: a page that ends inside a message
// keeps that boundary through a Before read. Paging back from it and then
// resuming from the older page's cursor returns the same remaining rows as
// resuming the original page.
func TestRowsDevinBeforeKeepsPartialBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
		kinds []string
	}{
		{name: "unfiltered", limit: 3},
		{name: "filtered", limit: 1, kinds: []string{"thinking", "assistant", "bash"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := devinStore(t)
			next := func(tl RowsTimeline) string {
				if tc.kinds != nil {
					return tl.NextCursor
				}
				return tl.ThroughCursor
			}
			page := readDevin(t, src, RowsOptions{Limit: tc.limit, Kinds: tc.kinds})
			if c, _ := decodeRowsCursor(next(page)); c.F == 0 {
				t.Fatalf("page %v does not end inside a message", rowIDs(page.Turns))
			}
			last := page.Turns[len(page.Turns)-1].ID
			direct := readDevin(t, src, RowsOptions{Since: next(page), Kinds: tc.kinds})

			for name, before := range map[string]string{"through_cursor": next(page), "before_cursor": page.BeforeCursor} {
				back := readDevin(t, src, RowsOptions{Before: before, Limit: 1, Kinds: tc.kinds})
				if name == "through_cursor" && !reflect.DeepEqual(rowIDs(back.Turns), []string{last}) {
					t.Fatalf("Before %s = %v, want the page's last row %s", name, rowIDs(back.Turns), last)
				}
				resumed := readDevin(t, src, RowsOptions{Since: next(back), Kinds: tc.kinds})
				if !reflect.DeepEqual(rowIDs(resumed.Turns), rowIDs(direct.Turns)) || !reflect.DeepEqual(rowIDs(resumed.Updates), rowIDs(direct.Updates)) {
					t.Fatalf("resume after Before %s:\n got %v + updates %v\nwant %v + updates %v", name, rowIDs(resumed.Turns), rowIDs(resumed.Updates), rowIDs(direct.Turns), rowIDs(direct.Updates))
				}
			}
		})
	}
}

// TestRowsDevinOlderDropsOpenCallsAcrossSnapshot: a filtered tail or Before
// page lists every open call the filter dropped on the whole snapshot in its
// cursor, not only those in the window it read. A call that sits more than
// one window back and is answered later must not leak its result update to
// a client that never held the call.
func TestRowsDevinOlderDropsOpenCallsAcrossSnapshot(t *testing.T) {
	kinds := []string{"user"}
	for name, page := range map[string]func(RowsSource) string{
		"full read": func(src RowsSource) string { return readDevin(t, src, RowsOptions{Kinds: kinds}).NextCursor },
		"tail": func(src RowsSource) string {
			return readDevin(t, src, RowsOptions{Tail: 1, Kinds: kinds}).NextCursor
		},
		"before": func(src RowsSource) string {
			full := readDevin(t, src, RowsOptions{Kinds: kinds})
			return readDevin(t, src, RowsOptions{Before: full.NextCursor, Limit: 1, Kinds: kinds}).NextCursor
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := devinStore(t)
			addDevinNode(t, src, 15, 13, devinNewCall)
			parent := int64(15)
			for i := int64(0); i < devinBatch; i++ {
				node := 100 + i
				addDevinNode(t, src, node, parent, fmt.Sprintf(`{"message_id":"later-%d","role":"user","content":"later %d","metadata":{"is_user_input":true}}`, i, i))
				parent = node
			}
			cursor := page(src)
			addDevinNode(t, src, 999, parent, devinNewResult)
			tl := readDevin(t, src, RowsOptions{Since: cursor, Kinds: kinds})
			if got := rowIDs(tl.Updates); len(got) != 0 {
				t.Fatalf("updates for rows the filter dropped: %v", got)
			}
		})
	}
}

// TestRowsDevinNullToolCalls: an assistant message whose tool_calls is JSON
// null reads like one with no tool_calls at all, on filtered tail and
// Before pages as on a full read.
func TestRowsDevinNullToolCalls(t *testing.T) {
	src := devinStore(t)
	addDevinNode(t, src, 15, 13, `{"message_id":"m-null","role":"assistant","content":"No tools this time.","tool_calls":null,"metadata":{"created_at":"2026-11-30T00:00:00Z"}}`)
	addDevinNode(t, src, 16, 15, `{"message_id":"m-empty","role":"assistant","content":"Nor here.","tool_calls":[],"metadata":{"created_at":"2026-11-30T00:00:01Z"}}`)
	kinds := []string{"user"}
	full := readDevin(t, src, RowsOptions{Kinds: kinds})
	for name, opts := range map[string]RowsOptions{
		"tail":   {Tail: 1, Kinds: kinds},
		"before": {Before: full.NextCursor, Limit: 1, Kinds: kinds},
	} {
		if _, err := ReadRows(context.Background(), src, opts); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	tl := readDevin(t, src, RowsOptions{Tail: 2})
	if got := rowIDs(tl.Turns); !reflect.DeepEqual(got, []string{"m-null", "m-empty"}) {
		t.Errorf("tail rows = %v", got)
	}
}

// TestRowsDevinParentCycle: a corrupt store whose parent links loop reads
// each node once instead of walking the loop up to the chain cap.
func TestRowsDevinParentCycle(t *testing.T) {
	src := devinStore(t)
	devinExec(t, src.Path, `INSERT INTO sessions (id, working_directory, backend_type, model, agent_mode, created_at, last_activity_at) VALUES ('loop', '/w', 'b', 'm', 'smart', 1, 1)`)
	loop := RowsSource{Harness: DevinHarness, Path: src.Path, NativeID: "loop"}
	devinExec(t, src.Path, `INSERT INTO message_nodes (session_id, node_id, parent_node_id, chat_message, created_at) VALUES
		('loop', 1, 2, '{"message_id":"a","role":"assistant","content":"calling","tool_calls":[{"id":"c1","name":"exec","arguments":{"command":"ls"}}]}', 1),
		('loop', 2, 1, '{"message_id":"u","role":"user","content":"hi","metadata":{"is_user_input":true}}', 1)`)
	setDevinHead(t, loop, 1)
	r, err := openDevinReader(loop)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	chain, err := r.chain(context.Background())
	if err != nil || !reflect.DeepEqual(chain, []int64{2, 1}) {
		t.Fatalf("chain has %d nodes (%v), %v; want [2 1]", len(chain), chain[:min(len(chain), 6)], err)
	}
	if tl := readDevin(t, loop, RowsOptions{Tail: 1, Kinds: []string{"user"}}); !reflect.DeepEqual(rowIDs(tl.Turns), []string{"u"}) {
		t.Fatalf("filtered tail = %v", rowIDs(tl.Turns))
	}
}

// TestRowsDevinStringToolCall: a tool_calls entry that is a plain string
// has no id to read; filtered tail and Before pages read it as an open call
// without an id instead of failing on malformed JSON.
func TestRowsDevinStringToolCall(t *testing.T) {
	src := devinStore(t)
	addDevinNode(t, src, 15, 13, `{"message_id":"m-str","role":"assistant","content":"odd","tool_calls":["not an object"]}`)
	kinds := []string{"user"}
	full := readDevin(t, src, RowsOptions{Kinds: kinds})
	for name, opts := range map[string]RowsOptions{
		"tail":   {Tail: 1, Kinds: kinds},
		"before": {Before: full.NextCursor, Limit: 1, Kinds: kinds},
	} {
		if _, err := ReadRows(context.Background(), src, opts); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestRowsDevinDroppedCallPastFirstPage: open calls the filter keeps fill
// the first page of the open-calls query; the dropped call behind them is
// still found and listed, so its later result does not leak.
func TestRowsDevinDroppedCallPastFirstPage(t *testing.T) {
	src := devinStore(t)
	kinds := []string{"user", "bash"}
	addDevinNode(t, src, 15, 13, `{"message_id":"m-read","role":"assistant","content":"","tool_calls":[{"id":"call_read","name":"read","arguments":{"file_path":"/x"}}]}`)
	var b strings.Builder
	b.WriteString(`INSERT INTO message_nodes (session_id, node_id, parent_node_id, chat_message, created_at) VALUES `)
	parent := int64(15)
	for i := int64(0); i < devinOpenCallsPage+10; i++ {
		node := 1000 + i
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `('%s', %d, %d, '{"message_id":"m-%d","role":"assistant","content":"","tool_calls":[{"id":"call_%d","name":"exec","arguments":{"command":"sleep 1"}}]}', 1796000000)`, src.NativeID, node, parent, i, i)
		parent = node
	}
	devinExec(t, src.Path, b.String())
	setDevinHead(t, src, parent)
	cursor := readDevin(t, src, RowsOptions{Tail: 1, Kinds: kinds}).NextCursor
	c, err := decodeRowsCursor(cursor)
	if err != nil || !slices.Contains(c.D, "call_read") {
		t.Fatalf("dropped list %v (%v) misses call_read", c.D, err)
	}
	addDevinNode(t, src, 5000, parent, `{"message_id":"m-read-res","role":"tool","content":"x","tool_call_id":"call_read"}`)
	if tl := readDevin(t, src, RowsOptions{Since: cursor, Kinds: kinds}); len(tl.Updates) != 0 {
		t.Fatalf("updates for a dropped call: %v", rowIDs(tl.Updates))
	}
}
