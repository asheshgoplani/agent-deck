package query

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// RowsSource is a native transcript read directly, never through the Recall
// index: the session's Claude Code JSONL or Codex rollout. Resolve, when
// set, re-resolves the live path (Codex re-creates its rollout after the
// trust prompt); follow emits resync_required when the answer changes, or
// when Resolve fails with ErrSourceUnresolved. Other Resolve errors are
// treated as transient and the follow keeps reading.
//
// A Devin source (DevinHarness) is not a file of its own: Path is Devin's
// session store and NativeID the session inside it (rows_devin.go).
type RowsSource struct {
	Harness  string
	Path     string
	NativeID string
	Resolve  func() (string, error)
}

// RowsSession identifies the conversation a rows timeline belongs to.
type RowsSession struct {
	ID       string `json:"id,omitempty"`
	Harness  string `json:"harness"`
	NativeID string `json:"native_id,omitempty"`
	Path     string `json:"path,omitempty"`
	Title    string `json:"title,omitempty"`
	Cwd      string `json:"cwd,omitempty"`
}

// RowsTimeline is the `recall timeline --json` result. With --since, Turns
// holds only rows that started after the cursor; Updates carries changes to
// earlier rows (merge them by id) and Removed the ids to drop.
type RowsTimeline struct {
	Schema        string      `json:"schema"`
	Session       RowsSession `json:"session"`
	Source        string      `json:"source"`
	Turns         []Row       `json:"turns"`
	Updates       []Row       `json:"updates,omitempty"`
	Removed       []string    `json:"removed,omitempty"`
	ThroughCursor string      `json:"through_cursor,omitempty"`
	BeforeCursor  string      `json:"before_cursor,omitempty"`
	// NextCursor is set only when a filter (Kinds, SkipEmptyBody) is on:
	// the --since cursor that resumes after every row this read covered,
	// filtered or not. It equals ThroughCursor; a client that derived its
	// cursor from the last row it received would go backwards whenever
	// that row was filtered out.
	NextCursor string      `json:"next_cursor,omitempty"`
	Status     *LiveStatus `json:"status,omitempty"`
}

// RowsOptions bounds a timeline read.
//   - Since resumes after a cursor (incremental fetch).
//   - Before returns Limit older rows before an exclusive row boundary.
//   - Limit stops after that many new rows; the cursor points there, so the
//     next call with --since pages forward.
//   - Tail returns only the last N rows, reading backwards in growing byte
//     windows so a 100 MB transcript answers from its end.
//   - AgentID returns one Claude Code sub-agent sidechain.
//   - Kinds keeps only rows of these kinds (RowKinds); SkipEmptyBody drops
//     rows whose body is only whitespace, except a tool call still waiting
//     for its result. Both filter before serialization;
//     Limit and Tail count rows that pass, and cursors still cover the
//     rows filtered out (see RowsTimeline.NextCursor).
type RowsOptions struct {
	Since         string
	Before        string
	Limit         int
	Tail          int
	AgentID       string
	Kinds         []string
	SkipEmptyBody bool
}

// ValidateRowsOptions rejects combinations that cannot describe one page.
func ValidateRowsOptions(opts RowsOptions) error {
	if opts.Limit < 0 || opts.Tail < 0 {
		return errors.New("recall rows: --limit and --tail must not be negative")
	}
	if opts.Before != "" && (opts.Limit <= 0 || opts.Since != "" || opts.Tail != 0 || opts.AgentID != "") {
		return errors.New("recall rows: --before requires a positive --limit and cannot combine with --since, --tail or --agent")
	}
	return validateRowKinds(opts.Kinds)
}

// ErrRowsUnsupported is returned for a harness whose native format the rows
// reader does not stream directly.
var ErrRowsUnsupported = errors.New("recall rows: harness is not read directly")

// ErrSourceUnresolved, from RowsSource.Resolve, means the session no longer
// resolves to one native file (a Pi session that gained a second session
// document without a saved identity). Follow answers resync_required.
var ErrSourceUnresolved = errors.New("recall rows: source no longer resolves to one file")

// SupportsDirectRows reports whether ReadRows/FollowRows read the harness's
// native file without the index.
func SupportsDirectRows(harness string) bool {
	return harness == "claude" || harness == "codex" || harness == "pi"
}

type rowsCursor struct {
	V int            `json:"v"`
	P string         `json:"p"`
	O int64          `json:"o"`
	A string         `json:"a"`
	S rowParserState `json:"s"`
	B string         `json:"b,omitempty"` // exclusive row boundary for older-history paging
	// D lists open rows (a tool call waiting for its result, a queued
	// message) that a --kinds / --skip-empty-body read dropped. Their later
	// update patches name no kind, so a resumed filtered read drops patches
	// for these ids instead of sending them to a client that never held
	// the row. Only filtered reads set it; an unfiltered cursor is unchanged.
	D []string `json:"d,omitempty"`
	// N is the Devin session id a Devin cursor resumes; there O is a
	// position on the session's main chain and A the message_id before it.
	N string `json:"n,omitempty"`
	// F is how many frames of the Devin message at O a limited page already
	// read; the message's remaining frames come first on the next page.
	F int `json:"f,omitempty"`
}

func encodeRowsCursor(c rowsCursor) string {
	c.V = 2
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeRowsCursor(s string) (rowsCursor, error) {
	var c rowsCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.V != 2 || c.P == "" || c.O < 0 {
		return c, errors.New("recall rows: invalid cursor")
	}
	return c, nil
}

// anchorAt hashes the bytes just before off, so a resumed read detects a
// rewritten or replaced file instead of splicing two different histories.
func anchorAt(f io.ReaderAt, off int64) (string, error) {
	start := max(off-256, 0)
	buf := make([]byte, off-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	h := sha256.Sum256(buf)
	return fmt.Sprintf("%x", h[:8]), nil
}

// ResyncError reports that a cursor no longer describes the source.
type ResyncError struct{ Reason string }

func (e *ResyncError) Error() string { return "recall rows: resync required: " + e.Reason }

// cursorPath is the file a cursor resumes. A cursor can come from a client
// (the web timeline route passes it through), so its path is untrusted:
// when the source has a path, the cursor must name it and the source's own
// path is opened; only a source without one (a follow by cursor alone)
// opens the cursor's path, and then a path with ".." is refused, the
// traversal check CodeQL go/path-injection recognises. A trusted source
// path may hold ".." inside a name (a home folder like a..b).
func cursorPath(src RowsSource, c rowsCursor) (string, error) {
	if src.Path == "" {
		if strings.Contains(c.P, "..") {
			return "", &ResyncError{"invalid_cursor"}
		}
		return c.P, nil
	}
	if c.P != src.Path {
		return "", &ResyncError{"source_moved"}
	}
	return src.Path, nil
}

// openAtCursor opens path, the cursor's file from cursorPath, and checks
// that the bytes before the cursor are the ones it was issued for.
func openAtCursor(path string, c rowsCursor) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, &ResyncError{"source_missing"}
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if info.Size() < c.O {
		f.Close()
		return nil, nil, &ResyncError{"source_shortened"}
	}
	if a, err := anchorAt(f, c.O); err != nil || a != c.A {
		f.Close()
		return nil, nil, &ResyncError{"source_rewritten"}
	}
	return f, info, nil
}

// rowSet applies frames in order, which is exactly what a client does with a
// follow stream: rows append, updates merge by id (an update that sets
// queued:false moves the row to its absorb time, the end), removes drop.
type rowSet struct {
	rows []Row
	idx  map[string]int
	// Out-of-window changes (--since / --tail): patches and removals for
	// rows this set never saw.
	updates     []Row
	updateIdx   map[string]int
	removed     []string
	keepForeign bool
}

func newRowSet() *rowSet { return &rowSet{idx: map[string]int{}, updateIdx: map[string]int{}} }

func (s *rowSet) apply(f RowFrame) {
	switch f.Frame {
	case "row":
		if i, ok := s.idx[f.Row.ID]; ok {
			s.rows[i] = *f.Row
			return
		}
		s.idx[f.Row.ID] = len(s.rows)
		s.rows = append(s.rows, *f.Row)
	case "update":
		i, ok := s.idx[f.Row.ID]
		if !ok {
			if s.keepForeign {
				if j, seen := s.updateIdx[f.Row.ID]; seen {
					MergeRow(&s.updates[j], *f.Row)
				} else {
					s.updateIdx[f.Row.ID] = len(s.updates)
					s.updates = append(s.updates, *f.Row)
				}
			}
			return
		}
		MergeRow(&s.rows[i], *f.Row)
		if f.Row.Queued != nil && !*f.Row.Queued && f.Row.TS != "" && i != len(s.rows)-1 {
			row := s.rows[i]
			s.rows[i].ID = ""
			s.idx[row.ID] = len(s.rows)
			s.rows = append(s.rows, row)
		}
	case "remove":
		if i, ok := s.idx[f.ID]; ok {
			s.rows[i].ID = ""
			delete(s.idx, f.ID)
		} else if s.keepForeign {
			s.removed = append(s.removed, f.ID)
		}
	}
}

func (s *rowSet) list() []Row {
	out := make([]Row, 0, len(s.rows))
	for _, r := range s.rows {
		if r.ID != "" {
			out = append(out, r)
		}
	}
	return out
}

func (s *rowSet) len() int { return len(s.idx) }

// MergeRow applies an update frame's row to dst: every field present in the
// patch replaces dst's, meta keys merge.
func MergeRow(dst *Row, patch Row) {
	set := func(d *string, v string) {
		if v != "" {
			*d = v
		}
	}
	set(&dst.Kind, patch.Kind)
	set(&dst.TS, patch.TS)
	set(&dst.Title, patch.Title)
	set(&dst.Body, patch.Body)
	set(&dst.Summary, patch.Summary)
	set(&dst.Detail, patch.Detail)
	set(&dst.ToolID, patch.ToolID)
	set(&dst.RawType, patch.RawType)
	if patch.Finished != nil {
		dst.Finished = patch.Finished
	}
	if patch.IsError != nil {
		dst.IsError = patch.IsError
	}
	if patch.Queued != nil {
		dst.Queued = patch.Queued
	}
	if len(patch.Meta) > 0 {
		if dst.Meta == nil {
			dst.Meta = map[string]any{}
		}
		for k, v := range patch.Meta {
			dst.Meta[k] = v
		}
	}
	if patch.Children != nil {
		dst.Children = patch.Children
	}
}

// scanLines feeds every complete line of f in [from, to) to fn with the
// offset just past that line. A torn final line is left for the next read.
// fn returning errStopScan ends the scan after that line.
func scanLines(ctx context.Context, f io.ReaderAt, from, to int64, fn func(line []byte, end int64) error) (int64, error) {
	r := bufio.NewReaderSize(io.NewSectionReader(f, from, to-from), 256<<10)
	off := from
	for {
		if err := ctx.Err(); err != nil {
			return off, err
		}
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return off, nil
		}
		if err != nil {
			return off, err
		}
		off += int64(len(line))
		if err := fn(bytes.TrimRight(line, "\r\n"), off); err != nil {
			if errors.Is(err, errStopScan) {
				return off, nil
			}
			return off, err
		}
	}
}

var errStopScan = errors.New("stop scan")

// applyLines is a scanLines callback that parses each line into set.
func applyLines(p *rowParser, set *rowSet) func([]byte, int64) error {
	return func(line []byte, _ int64) error {
		for _, fr := range p.line(line) {
			set.apply(fr)
		}
		return nil
	}
}

// tailStart returns the first line start at or after size-tail.
func tailStart(f io.ReaderAt, size, tail int64) int64 {
	if tail <= 0 || tail >= size {
		return 0
	}
	start := size - tail
	buf := make([]byte, 64<<10)
	for pos := start - 1; pos < size; pos += int64(len(buf)) {
		n, err := f.ReadAt(buf, pos)
		if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
			return pos + int64(i) + 1
		}
		if err != nil {
			break
		}
	}
	return size
}

// ReadRows parses a native transcript into rows and returns the resume
// cursor for FollowRows or a later --since read. It never touches the index.
func ReadRows(ctx context.Context, src RowsSource, opts RowsOptions) (RowsTimeline, error) {
	var tl RowsTimeline
	if err := ValidateRowsOptions(opts); err != nil {
		return tl, err
	}
	if src.Harness == DevinHarness {
		return readDevinRows(ctx, src, opts)
	}
	if !SupportsDirectRows(src.Harness) {
		return tl, fmt.Errorf("%w: %s", ErrRowsUnsupported, src.Harness)
	}
	if opts.AgentID != "" {
		if src.Harness != "claude" {
			return tl, fmt.Errorf("recall rows: --agent is supported for Claude Code sidechains only")
		}
		rows, err := claudeSidechainRows(ctx, src.Path, opts.AgentID)
		tl.Turns = FilterRows(rows, opts)
		return tl, err
	}
	var f *os.File
	var size, start int64
	st := rowParserState{}
	set := newRowSet()
	cursor := opts.Since
	if opts.Before != "" {
		cursor = opts.Before
	}
	var before *rowsCursor
	var dropped []string
	if cursor != "" {
		c, err := decodeRowsCursor(cursor)
		if err != nil {
			return tl, &ResyncError{"invalid_cursor"}
		}
		path, err := cursorPath(src, c)
		if err != nil {
			return tl, err
		}
		file, info, err := openAtCursor(path, c)
		if err != nil {
			return tl, err
		}
		f, size, start, st = file, info.Size(), c.O, c.S
		set.keepForeign = true
		dropped = c.D
		if opts.Before != "" {
			before = &c
			size, start = c.O, 0
		}
	} else {
		file, err := os.Open(src.Path)
		if err != nil {
			return tl, err
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return tl, err
		}
		f, size = file, info.Size()
	}
	defer f.Close()
	path := f.Name()
	if before != nil {
		return readOlderRows(ctx, src, f, size, opts.Limit, before, opts)
	}
	if opts.Tail > 0 && opts.Since == "" {
		return readOlderRows(ctx, src, f, size, opts.Tail, nil, opts)
	}
	p := newRowParser(src.Harness, st)
	// With a filter, --limit counts rows that pass it, tracked per frame.
	kept := newKeptCounter(opts)
	end, err := scanLines(ctx, f, start, size, func(line []byte, _ int64) error {
		for _, fr := range p.line(line) {
			set.apply(fr)
			kept.touch(set, fr)
		}
		if opts.Limit <= 0 {
			return nil
		}
		if !opts.Filtered() {
			if set.len() >= opts.Limit {
				return errStopScan
			}
			return nil
		}
		if kept.n >= opts.Limit {
			return errStopScan
		}
		return nil
	})
	if err != nil {
		return tl, err
	}
	tl.Turns = FilterRows(set.list(), opts)
	tl.Updates, tl.Removed = filterUpdates(set.updates, opts, dropped), set.removed
	if src.Harness == "claude" {
		tl.Turns = filterChildren(withClaudeSidechains(ctx, src.Path, tl.Turns), opts)
		tl.Updates = filterChildren(withClaudeSidechains(ctx, src.Path, tl.Updates), opts)
	}
	anchor, err := anchorAt(f, end)
	if err != nil {
		return tl, err
	}
	tl.ThroughCursor = encodeRowsCursor(rowsCursor{P: path, O: end, A: anchor, S: p.st, D: stillDropped(dropped, set, opts)})
	if opts.Since == "" && len(tl.Turns) > 0 {
		tl.BeforeCursor = encodeRowsCursor(rowsCursor{P: path, O: end, A: anchor, B: tl.Turns[0].ID})
	}
	if opts.Filtered() {
		tl.NextCursor = tl.ThroughCursor
	}
	return tl, nil
}

// readOlderRows parses growing windows through the snapshot end until n
// rows before the boundary are found, preserving later updates to older rows.
// With a filter in opts only rows that pass it count toward n.
func readOlderRows(ctx context.Context, src RowsSource, f *os.File, size int64, n int, before *rowsCursor, opts RowsOptions) (RowsTimeline, error) {
	var tl RowsTimeline
	for window := int64(256 << 10); ; window *= 4 {
		start := tailStart(f, size, window)
		p := newRowParser(src.Harness, rowParserState{})
		set := newRowSet()
		// First establish final ordering with lightweight row identities only.
		// Late results and queue moves can affect rows long before the boundary.
		end, err := scanLines(ctx, f, start, size, func(line []byte, _ int64) error {
			for _, frame := range p.line(line) {
				if frame.Row != nil {
					id := filterIdentity(*frame.Row, opts)
					frame.Row = &id
				}
				set.apply(frame)
			}
			return nil
		})
		if err != nil {
			return tl, err
		}
		rows := set.list()
		drop := droppedOpen(nil, claudeLiveOnly(src.Harness, rows), opts)
		boundaryFound := before == nil || before.B == ""
		if before != nil && before.B != "" {
			for i, row := range rows {
				if row.ID == before.B {
					rows, boundaryFound = rows[:i], true
					break
				}
			}
		}
		if start == 0 && !boundaryFound {
			return tl, &ResyncError{"row_boundary_missing"}
		}
		rows = FilterRows(rows, opts)
		if boundaryFound && (len(rows) >= n || start == 0) {
			if len(rows) > n {
				rows = rows[len(rows)-n:]
			}
			if src.Harness == "claude" && opts.Filtered() {
				// Open calls can sit before the window; find them from the
				// last assistant group instead of trusting the window.
				live, err := liveDropped(ctx, f, end, opts)
				if err != nil {
					return tl, err
				}
				for _, id := range live {
					if !slices.Contains(drop, id) {
						drop = append(drop, id)
					}
				}
			}
			rows, err = materializeRowPage(ctx, src.Harness, f, start, end, rows)
			if err != nil {
				return tl, err
			}
			if src.Harness == "claude" {
				rows = filterChildren(withClaudeSidechains(ctx, src.Path, rows), opts)
			}
			anchor, err := anchorAt(f, end)
			if err != nil {
				return tl, err
			}
			tl.Turns = rows
			tl.ThroughCursor = encodeRowsCursor(rowsCursor{P: f.Name(), O: end, A: anchor, S: p.st, D: drop})
			if len(rows) > 0 {
				tl.BeforeCursor = encodeRowsCursor(rowsCursor{P: f.Name(), O: end, A: anchor, B: rows[0].ID})
			}
			if opts.Filtered() {
				tl.NextCursor = tl.ThroughCursor
			}
			return tl, nil
		}
	}
}

// claudeLiveOnly removes pending tool rows from a Claude window: whether a
// call is still live is decided by liveDropped, not by the window.
func claudeLiveOnly(harness string, rows []Row) []Row {
	if harness != "claude" {
		return rows
	}
	return slices.DeleteFunc(slices.Clone(rows), pending)
}

// maxLiveLookback bounds how far back liveGroupStart looks for the last
// assistant message. Past it the group is assumed to start at the limit, so a
// transcript with no assistant message in its last 4 MiB may still miss an
// older open call (residual risk; a normal turn is far smaller).
const maxLiveLookback = 4 << 20

// liveGroupStart returns the start offset of the last Claude assistant
// message group before end (consecutive assistant lines sharing a message
// id). A tool call can only still get a result while it is in that group:
// any later assistant message means the call was abandoned.
func liveGroupStart(ctx context.Context, f io.ReaderAt, end int64) (int64, error) {
	for window := int64(1 << 20); ; window *= 4 {
		lo := tailStart(f, end, window)
		type line struct {
			off int64
			id  string
			ok  bool
		}
		var assistants []line
		if _, err := scanLines(ctx, f, lo, end, func(raw []byte, lineEnd int64) error {
			if !bytes.Contains(raw, []byte(`"assistant"`)) {
				return nil
			}
			var rec struct {
				Type    string `json:"type"`
				Message struct {
					ID string `json:"id"`
				} `json:"message"`
			}
			if json.Unmarshal(raw, &rec) == nil && rec.Type == "assistant" {
				assistants = append(assistants, line{off: lineEnd - int64(len(raw)) - 1, id: rec.Message.ID, ok: rec.Message.ID != ""})
			}
			return nil
		}); err != nil {
			return 0, err
		}
		if n := len(assistants); n > 0 {
			g := assistants[n-1]
			start := g.off
			for i := n - 2; i >= 0; i-- {
				if !g.ok || !assistants[i].ok || assistants[i].id != g.id {
					return max(start, lo), nil
				}
				start = assistants[i].off
			}
			if lo == 0 {
				return max(start, 0), nil
			}
		} else if lo == 0 {
			return 0, nil
		}
		if window >= maxLiveLookback {
			return lo, nil
		}
	}
}

// liveDropped lists the open Claude tool calls in the last assistant group
// that the filter drops, replaying only from that group's start.
func liveDropped(ctx context.Context, f io.ReaderAt, end int64, opts RowsOptions) ([]string, error) {
	g, err := liveGroupStart(ctx, f, end)
	if err != nil {
		return nil, err
	}
	p := newRowParser("claude", rowParserState{})
	set := newRowSet()
	if _, err := scanLines(ctx, f, g, end, func(line []byte, _ int64) error {
		// Only tool calls and their results matter here.
		if !bytes.Contains(line, []byte("tool_use")) && !bytes.Contains(line, []byte("tool_result")) {
			return nil
		}
		for _, frame := range p.line(line) {
			if frame.Row != nil {
				id := filterIdentity(*frame.Row, opts)
				frame.Row = &id
			}
			set.apply(frame)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return droppedOpen(nil, set.list(), opts), nil
}

// materializeRowPage retains bodies only for the selected page while replaying
// every native frame, so tool results and queue patches still merge correctly.
func materializeRowPage(ctx context.Context, harness string, f io.ReaderAt, start, end int64, identities []Row) ([]Row, error) {
	wanted := make(map[string]bool, len(identities))
	for _, row := range identities {
		wanted[row.ID] = true
	}
	set := newRowSet()
	p := newRowParser(harness, rowParserState{})
	_, err := scanLines(ctx, f, start, end, func(line []byte, _ int64) error {
		for _, frame := range p.line(line) {
			id := frame.ID
			if frame.Row != nil {
				id = frame.Row.ID
			}
			if wanted[id] {
				set.apply(frame)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(identities))
	for _, identity := range identities {
		if i, ok := set.idx[identity.ID]; ok {
			rows = append(rows, set.rows[i])
		}
	}
	return rows, nil
}

// ClaudeSidechainPath is where Claude Code writes a sub-agent's transcript:
// <project>/<session>/subagents/agent-<id>.jsonl next to <session>.jsonl.
func ClaudeSidechainPath(transcript, agentID string) string {
	dir := strings.TrimSuffix(transcript, filepath.Ext(transcript))
	return filepath.Join(dir, "subagents", "agent-"+filepath.Base(agentID)+".jsonl")
}

// claudeSidechainRows reads one sub-agent transcript. Child ids are
// prefixed with the agent id so they never collide with the parent's.
func claudeSidechainRows(ctx context.Context, transcript, agentID string) ([]Row, error) {
	// agentID can come from a client (the web timeline route's agent
	// parameter). ClaudeSidechainPath keeps only its base name; refusing
	// ".." is the traversal check CodeQL go/path-injection recognises.
	if strings.Contains(agentID, "..") {
		return nil, fmt.Errorf("recall rows: invalid agent id %q", agentID)
	}
	f, err := os.Open(ClaudeSidechainPath(transcript, agentID))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	p := newRowParser("claude", rowParserState{})
	set := newRowSet()
	if _, err := scanLines(ctx, f, 0, info.Size(), applyLines(p, set)); err != nil {
		return nil, err
	}
	rows := set.list()
	for i := range rows {
		rows[i].ID = "sub:" + agentID + ":" + rows[i].ID
	}
	return rows, nil
}

func subagentID(r Row) string {
	id, _ := r.Meta["agent_id"].(string)
	return id
}

// attachSidechain fills a finished sub-agent row's children from its
// sidechain transcript.
func attachSidechain(ctx context.Context, transcript string, r *Row) {
	// agent_id is only ever set on a subagent row (or its update).
	id := subagentID(*r)
	if id == "" || r.Meta["status"] == "async_launched" {
		return
	}
	if children, err := claudeSidechainRows(ctx, transcript, id); err == nil && len(children) > 0 {
		r.Children = children
	}
}

func withClaudeSidechains(ctx context.Context, transcript string, rows []Row) []Row {
	for i := range rows {
		attachSidechain(ctx, transcript, &rows[i])
	}
	return rows
}

// CheckFollowCursor runs the checks FollowRows makes on after before it
// sends a frame: nil when a follow can resume src there, a *ResyncError
// with the reason its resync_required frame would carry, or another error
// when the file cannot be read. A server calls it before it commits a
// stream slot, so a request it can only answer with resync_required does
// not take one.
func CheckFollowCursor(src RowsSource, after string) error {
	if src.Harness == DevinHarness {
		return checkDevinFollowCursor(src, after)
	}
	_, _, f, _, err := openFollow(src, after)
	if err != nil {
		return err
	}
	return f.Close()
}

// openFollow decodes after and opens the file it resumes, checked as
// openAtCursor checks it. A cursor that cannot be used is a *ResyncError.
func openFollow(src RowsSource, after string) (rowsCursor, string, *os.File, os.FileInfo, error) {
	c, err := decodeRowsCursor(after)
	if err != nil {
		return c, "", nil, nil, &ResyncError{"invalid_cursor"}
	}
	path, err := cursorPath(src, c)
	if err != nil {
		return c, "", nil, nil, err
	}
	f, info, err := openAtCursor(path, c)
	if err != nil {
		return c, "", nil, nil, err
	}
	return c, path, f, info, nil
}

// FollowRows streams frames after cursor `after`, polling the file every
// poll interval (200 ms when zero). status, when set, is sampled once a
// second: a status frame goes out every second while the session runs and
// once more when it stops running.
//
// extra, when set, is called on every poll and its frames are emitted as
// they are (delivery frames of queued sends).
func FollowRows(ctx context.Context, src RowsSource, after string, poll time.Duration, status func() *LiveStatus, extra func() []RowFrame, emit func(RowFrame) error) error {
	if poll <= 0 {
		poll = 200 * time.Millisecond
	}
	side := &followSide{status: status, extra: extra, emit: emit}
	if src.Harness == DevinHarness {
		return followDevinRows(ctx, src, after, poll, side)
	}
	resync := func(reason string) error { return emit(RowFrame{Frame: "resync_required", Reason: reason}) }
	c, path, f, opened, err := openFollow(src, after)
	if err != nil {
		var re *ResyncError
		if errors.As(err, &re) {
			return resync(re.Reason)
		}
		return err
	}
	defer f.Close()
	p := newRowParser(src.Harness, c.S)
	off := c.O
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	var lastResolveAt time.Time
	for {
		// path is c.P as cursorPath checked it. Use it, not c.P: the cursor
		// can come from a web client (GET /timeline/stream).
		if info, err := os.Stat(path); err != nil || !os.SameFile(info, opened) {
			return resync("source_replaced")
		}
		size := int64(0)
		if info, err := f.Stat(); err == nil {
			size = info.Size()
		}
		if size < off {
			return resync("source_shortened")
		}
		if size > off {
			off, err = scanLines(ctx, f, off, size, func(line []byte, end int64) error {
				frames := p.line(line)
				if len(frames) == 0 {
					return nil
				}
				anchor, err := anchorAt(f, end)
				if err != nil {
					return err
				}
				for i := range frames {
					fr := frames[i]
					if fr.Frame == "update" && src.Harness == "claude" {
						attachSidechain(ctx, path, fr.Row)
					}
					if i == len(frames)-1 {
						fr.Cursor = encodeRowsCursor(rowsCursor{P: c.P, O: end, A: anchor, S: cloneState(p.st)})
					}
					if err := emit(fr); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		now := time.Now()
		if err := side.tick(now); err != nil {
			return err
		}
		if src.Resolve != nil && now.Sub(lastResolveAt) >= 2*time.Second {
			lastResolveAt = now
			live, err := src.Resolve()
			if errors.Is(err, ErrSourceUnresolved) {
				return resync("source_unresolved")
			}
			if err == nil && live != "" && live != c.P {
				return resync("source_moved")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// followSide is what a follow emits on every poll besides transcript
// frames: the caller's extra frames, then a status frame every second while
// the session runs and once more when it stops running.
type followSide struct {
	status       func() *LiveStatus
	extra        func() []RowFrame
	emit         func(RowFrame) error
	lastStatus   []byte
	lastStatusAt time.Time
}

func (s *followSide) tick(now time.Time) error {
	if s.extra != nil {
		for _, fr := range s.extra() {
			if err := s.emit(fr); err != nil {
				return err
			}
		}
	}
	if s.status == nil || now.Sub(s.lastStatusAt) < time.Second {
		return nil
	}
	s.lastStatusAt = now
	st := s.status()
	if st == nil {
		return nil
	}
	b, _ := json.Marshal(st)
	if !st.Running && bytes.Equal(b, s.lastStatus) {
		return nil
	}
	s.lastStatus = b
	return s.emit(RowFrame{Frame: "status", LiveStatus: st})
}

func cloneState(s rowParserState) rowParserState {
	out := rowParserState{Model: s.Model, Recent: append([]string(nil), s.Recent...)}
	if len(s.Pending) > 0 {
		out.Pending = make(map[string]string, len(s.Pending))
		for k, v := range s.Pending {
			out.Pending[k] = v
		}
	}
	return out
}
