package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/devinstore"
)

// Devin CLI conversation rows.
//
// Devin keeps every session in one SQLite store (~/.local/share/devin/cli/
// sessions.db), not a JSONL file, so it gets its own reader next to the
// line-based one. The conversation is a forest in message_nodes (node_id,
// parent_node_id, chat_message JSON); sessions.main_chain_id names the head
// of the live branch, and walking parent_node_id from it to a root is the
// conversation the model sees now. Rewinds and Devin's own partial copies
// (it writes an assistant message, then a sibling with the same message_id
// once the tool call metadata is known) stay off that chain, and compaction
// starts a new chain under a summary node. tool_call_state adds Devin's
// title for each tool call ("Read file", "Searched for …") and the edit
// line counts.
//
// A row's id is the chat message's message_id (an assistant message's
// thinking is message_id#thinking) or the tool call id, as elsewhere. A
// cursor's offset is a position on the main chain and its anchor is the
// message_id at the position before it, so a resumed read notices a
// rewritten chain (compaction, a rewind) instead of splicing two histories,
// while Devin swapping its partial copy for the final one, which keeps the
// message_id, does not force a resync. One message can hold several rows
// (thinking, text, tool calls), so a page that fills up inside one sets the
// cursor's frame count and the next page starts with that message's
// remaining rows. The store is opened through devinstore.Open: read-only,
// never blocking the devin process.

// DevinHarness names the Devin rows source. Its RowsSource.Path is the
// session store and RowsSource.NativeID the Devin session id.
const DevinHarness = "devin"

const devinRawType = "message_node"

// devinMaxChain bounds the parent walk. A parent cycle stops on its own
// (the walk's UNION drops a repeated node), so this only caps a very long
// acyclic chain.
const devinMaxChain = 1 << 20

// devinOpenCallsPage is how many messages with open tool calls one
// snapshotDropped query returns, newest first.
const devinOpenCallsPage = 256

// devinBatch is how many chain nodes a read decodes at a time, so a short
// page does not decode the rest of a long history.
const devinBatch = 64

// devinChainWalked runs on every chain walk; tests count walks with it.
var devinChainWalked = func() {}

// devinChainSQL returns the nodes reachable from head by parent links, as
// (node_id, parent_node_id) pairs in no set order; walk orders them. UNION
// (not UNION ALL) drops a pair already produced, so a parent cycle ends
// after one lap instead of repeating up to the cap.
const devinChainSQL = `WITH RECURSIVE chain(node_id, parent_node_id) AS (
	SELECT node_id, parent_node_id FROM message_nodes WHERE session_id = ?1 AND node_id = ?2
	UNION
	SELECT m.node_id, m.parent_node_id FROM message_nodes m
	  JOIN chain c ON m.session_id = ?1 AND m.node_id = c.parent_node_id
)
SELECT node_id, parent_node_id FROM chain LIMIT ?3`

// devinNodesSQL extracts only what rows need: tool results' file snapshots
// and Devin's UI metadata can be megabytes per node and never leave SQLite.
const devinNodesSQL = `SELECT node_id, created_at,
	chat_message ->> '$.message_id',
	chat_message ->> '$.role',
	chat_message -> '$.content',
	chat_message ->> '$.thinking.thinking',
	chat_message -> '$.tool_calls',
	chat_message ->> '$.tool_call_id',
	chat_message ->> '$.metadata.created_at',
	chat_message ->> '$.metadata.is_user_input',
	chat_message ->> '$.metadata.telemetry.source',
	chat_message ->> '$.metadata.extensions."chisel/tool_result_meta".success',
	chat_message ->> '$.metadata.extensions."chisel/terminal_output".exit.exit_code'
  FROM message_nodes
 WHERE session_id = ?1 AND node_id IN (SELECT value FROM json_each(?2))`

const devinToolsSQL = `SELECT tool_call_id,
	tool_call_json ->> '$.title',
	tool_call_json ->> '$.kind',
	tool_call_update_json ->> '$.content[0]._meta."cognition.ai/linesAdded"',
	tool_call_update_json ->> '$.content[0]._meta."cognition.ai/linesRemoved"'
  FROM tool_call_state
 WHERE session_id = ?1 AND tool_call_id IN (SELECT value FROM json_each(?2))`

// devinOpenCallsSQL lists the tool calls on a chain snapshot (?2, node ids
// in chain order) that no tool result on the snapshot answers: the chain
// index of the message, the call's index in it and its id (NULL unless the
// call is an object), for one page (?3 messages after skipping ?4) of the
// messages holding such calls, newest first. Only an array
// is expanded (json_each over a JSON null yields one row with a NULL key),
// so a missing, null or empty tool_calls lists nothing. Only ids and roles
// leave SQLite.
const devinOpenCallsSQL = `WITH chain(pos, node_id) AS (SELECT key, value FROM json_each(?2)),
nodes AS (SELECT c.pos, m.chat_message AS msg FROM chain c
            JOIN message_nodes m ON m.session_id = ?1 AND m.node_id = c.node_id),
results AS (SELECT msg ->> '$.tool_call_id' AS id FROM nodes WHERE msg ->> '$.role' = 'tool'),
calls AS (SELECT n.pos, tc.key AS k, CASE WHEN tc.type = 'object' THEN tc.value ->> '$.id' END AS id
            FROM nodes n, json_each(n.msg, '$.tool_calls') tc
           WHERE n.msg ->> '$.role' = 'assistant' AND json_type(n.msg, '$.tool_calls') = 'array'),
open AS (SELECT pos, k, id FROM calls WHERE id IS NULL OR id NOT IN (SELECT id FROM results WHERE id IS NOT NULL)),
page AS (SELECT DISTINCT pos FROM open ORDER BY pos DESC LIMIT ?3 OFFSET ?4)
SELECT pos, k, id FROM open WHERE pos IN (SELECT pos FROM page) ORDER BY pos DESC, k`

// devinNode is one main-chain message, reduced to what rows read.
type devinNode struct {
	pos        int // 1-based position on the main chain
	msgID      string
	role       string
	content    json.RawMessage
	thinking   string
	toolCalls  json.RawMessage
	toolCallID string
	ts         string
	userInput  bool
	source     string // metadata.telemetry.source: what injected a system message
	success    *bool
	exitCode   *int
}

// devinTool is a tool call's tool_call_state entry.
type devinTool struct {
	title, kind    string
	added, removed *int
}

type devinReader struct {
	db  *sql.DB
	sid string
}

func openDevinReader(src RowsSource) (*devinReader, error) {
	if src.NativeID == "" {
		return nil, errors.New("recall rows: a devin source needs a session id")
	}
	db, err := devinstore.Open(src.Path)
	if err != nil {
		return nil, err
	}
	return &devinReader{db: db, sid: src.NativeID}, nil
}

func (r *devinReader) close() { _ = r.db.Close() }

// chain returns the main chain's node ids, root first. A session the store
// does not hold is fs.ErrNotExist; one with no messages yet is empty.
func (r *devinReader) chain(ctx context.Context) ([]int64, error) {
	head, err := r.head(ctx)
	if err != nil {
		return nil, err
	}
	return r.walk(ctx, head)
}

// head is the session's main_chain_id, invalid while it has no messages.
func (r *devinReader) head(ctx context.Context) (sql.NullInt64, error) {
	var head sql.NullInt64
	err := r.db.QueryRowContext(ctx, `SELECT main_chain_id FROM sessions WHERE id = ?`, r.sid).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return head, fmt.Errorf("devin session %s: %w", r.sid, fs.ErrNotExist)
	}
	return head, err
}

// walk returns the chain that ends at head, root first. It follows parent
// links from head and stops at a root, a missing parent or a node it has
// already visited, so a corrupt parent cycle yields each node once.
func (r *devinReader) walk(ctx context.Context, head sql.NullInt64) ([]int64, error) {
	if !head.Valid {
		return nil, nil
	}
	devinChainWalked()
	rows, err := r.db.QueryContext(ctx, devinChainSQL, r.sid, head.Int64, devinMaxChain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	parent := map[int64]sql.NullInt64{}
	for rows.Next() {
		var id int64
		var p sql.NullInt64
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		parent[id] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var ids []int64
	seen := make(map[int64]bool, len(parent))
	for at, ok := head.Int64, true; ok && !seen[at]; {
		p, found := parent[at]
		if !found {
			break
		}
		seen[at] = true
		ids = append(ids, at)
		at, ok = p.Int64, p.Valid
	}
	slices.Reverse(ids)
	return ids, nil
}

// nodes materializes chain[from:to] in chain order, with the tool state of
// every tool call they name.
func (r *devinReader) nodes(ctx context.Context, chain []int64, from, to int) ([]devinNode, map[string]devinTool, error) {
	idx := make([]int, 0, max(to-from, 0))
	for i := from; i < to; i++ {
		idx = append(idx, i)
	}
	return r.nodesAt(ctx, chain, idx)
}

// nodesAt materializes the chain nodes at the indexes idx, in idx order.
func (r *devinReader) nodesAt(ctx context.Context, chain []int64, idx []int) ([]devinNode, map[string]devinTool, error) {
	if len(idx) == 0 {
		return nil, map[string]devinTool{}, nil
	}
	sel := make([]int64, len(idx))
	out := make([]devinNode, len(idx))
	at := make(map[int64]int, len(idx))
	for k, i := range idx {
		sel[k] = chain[i]
		out[k].pos, at[chain[i]] = i+1, k
	}
	ids, _ := json.Marshal(sel)
	rows, err := r.db.QueryContext(ctx, devinNodesSQL, r.sid, string(ids))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, created int64
		var msgID, role, content, thinking, calls, callID, ts, source sql.NullString
		var userInput, success, exit sql.NullInt64
		if err := rows.Scan(&id, &created, &msgID, &role, &content, &thinking, &calls, &callID, &ts, &userInput, &source, &success, &exit); err != nil {
			return nil, nil, err
		}
		i, ok := at[id]
		if !ok {
			continue
		}
		n := &out[i]
		n.msgID = firstNonEmptyString(msgID.String, fmt.Sprintf("devin-node:%d", id))
		n.role, n.thinking, n.toolCallID, n.source = role.String, thinking.String, callID.String, source.String
		n.content, n.toolCalls = json.RawMessage(content.String), json.RawMessage(calls.String)
		n.ts = firstNonEmptyString(ts.String, time.Unix(created, 0).UTC().Format(time.RFC3339Nano))
		n.userInput = userInput.Valid && userInput.Int64 != 0
		if success.Valid {
			n.success = boolPtr(success.Int64 != 0)
		}
		if exit.Valid {
			code := int(exit.Int64)
			n.exitCode = &code
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	tools, err := r.tools(ctx, out)
	return out, tools, err
}

func (r *devinReader) tools(ctx context.Context, nodes []devinNode) (map[string]devinTool, error) {
	var ids []string
	for _, n := range nodes {
		if n.toolCallID != "" {
			ids = append(ids, n.toolCallID)
		}
		for _, call := range timelineArray(n.toolCalls) {
			if id := timelineString(timelineObject(call)["id"]); id != "" {
				ids = append(ids, id)
			}
		}
	}
	out := map[string]devinTool{}
	if len(ids) == 0 {
		return out, nil
	}
	b, _ := json.Marshal(ids)
	rows, err := r.db.QueryContext(ctx, devinToolsSQL, r.sid, string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var title, kind sql.NullString
		var added, removed sql.NullInt64
		if err := rows.Scan(&id, &title, &kind, &added, &removed); err != nil {
			return nil, err
		}
		t := devinTool{title: title.String, kind: kind.String}
		if added.Valid || removed.Valid {
			a, d := int(added.Int64), int(removed.Int64)
			t.added, t.removed = &a, &d
		}
		out[id] = t
	}
	return out, rows.Err()
}

// messageID is a chain node's message_id, as nodes reports it.
func (r *devinReader) messageID(ctx context.Context, node int64) (string, error) {
	var id sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT chat_message ->> '$.message_id' FROM message_nodes WHERE session_id = ? AND node_id = ?`, r.sid, node).Scan(&id)
	if err != nil {
		return "", err
	}
	return firstNonEmptyString(id.String, fmt.Sprintf("devin-node:%d", node)), nil
}

// devinCursor decodes a cursor and checks it names this store and session.
// Its failures are *ResyncError.
func devinCursor(src RowsSource, s string) (rowsCursor, error) {
	c, err := decodeRowsCursor(s)
	if err != nil {
		return c, &ResyncError{"invalid_cursor"}
	}
	if c.P != src.Path || c.N != src.NativeID {
		return c, &ResyncError{"source_moved"}
	}
	return c, nil
}

func devinCursorAt(src RowsSource, pos int, anchor string, dropped []string) rowsCursor {
	return rowsCursor{P: src.Path, N: src.NativeID, O: int64(pos), A: anchor, D: dropped}
}

// resumeAt is where a read after c starts: the chain index of the first
// node to read, and how many of that node's frames c already covers.
func (c rowsCursor) resumeAt() (from, skip int) {
	if c.F > 0 && c.O > 0 {
		return int(c.O) - 1, c.F
	}
	return int(c.O), 0
}

// eachDevinNode calls fn with the frames of chain[from:], in order, decoding
// devinBatch nodes at a time, and drops the first skip frames of the first
// node. fn returns false to stop.
func (r *devinReader) eachDevinNode(ctx context.Context, chain []int64, from, skip int, fn func(n devinNode, frames []RowFrame, skipped int) bool) error {
	for at := from; at < len(chain); at += devinBatch {
		nodes, tools, err := r.nodes(ctx, chain, at, min(at+devinBatch, len(chain)))
		if err != nil {
			return err
		}
		for _, n := range nodes {
			frames, skipped := devinNodeFrames(n, tools), 0
			if skip > 0 {
				skipped = min(skip, len(frames))
				frames, skip = frames[skipped:], 0
			}
			if !fn(n, frames, skipped) {
				return nil
			}
		}
	}
	return nil
}

// checkCursor reports whether c still resumes chain: the chain reaches c's
// position and the message there is the one c was issued after.
func (r *devinReader) checkCursor(ctx context.Context, chain []int64, c rowsCursor) error {
	if int(c.O) > len(chain) {
		return &ResyncError{"source_shortened"}
	}
	if c.O == 0 {
		return nil
	}
	id, err := r.messageID(ctx, chain[c.O-1])
	if err != nil {
		return err
	}
	if id != c.A {
		return &ResyncError{"source_rewritten"}
	}
	return nil
}

// readDevinRows is ReadRows for a Devin session.
func readDevinRows(ctx context.Context, src RowsSource, opts RowsOptions) (RowsTimeline, error) {
	var tl RowsTimeline
	if opts.AgentID != "" {
		return tl, fmt.Errorf("recall rows: --agent is supported for Claude Code sidechains only")
	}
	var c rowsCursor
	cursor := firstNonEmptyString(opts.Before, opts.Since)
	if cursor != "" {
		var err error
		if c, err = devinCursor(src, cursor); err != nil {
			return tl, err
		}
	}
	r, err := openDevinReader(src)
	if err != nil {
		return tl, err
	}
	defer r.close()
	chain, err := r.chain(ctx)
	if err != nil {
		return tl, err
	}
	if cursor != "" {
		if err := r.checkCursor(ctx, chain, c); err != nil {
			return tl, err
		}
	}
	switch {
	case opts.Before != "":
		return r.older(ctx, src, chain[:c.O], c.F, opts.Limit, c.B, opts)
	case opts.Tail > 0 && opts.Since == "":
		return r.older(ctx, src, chain, 0, opts.Tail, "", opts)
	}
	set := newRowSet()
	set.keepForeign = opts.Since != ""
	kept := newKeptCounter(opts)
	full := func() bool {
		return opts.Limit > 0 && ((!opts.Filtered() && set.len() >= opts.Limit) || (opts.Filtered() && kept.n >= opts.Limit))
	}
	// The limit is checked after every frame: a page that fills up inside a
	// message stops there, and the cursor counts the frames it read.
	end, anchor, part := int(c.O), c.A, c.F
	from, skip := c.resumeAt()
	err = r.eachDevinNode(ctx, chain, from, skip, func(n devinNode, frames []RowFrame, skipped int) bool {
		for i, fr := range frames {
			set.apply(fr)
			kept.touch(set, fr)
			if i < len(frames)-1 && full() {
				end, anchor, part = n.pos, n.msgID, skipped+i+1
				return false
			}
		}
		end, anchor, part = n.pos, n.msgID, 0
		return !full()
	})
	if err != nil {
		return tl, err
	}
	tl.Turns = FilterRows(set.list(), opts)
	tl.Updates, tl.Removed = filterUpdates(set.updates, opts, c.D), set.removed
	through := devinCursorAt(src, end, anchor, stillDropped(c.D, set, opts))
	through.F = part
	tl.ThroughCursor = encodeRowsCursor(through)
	if opts.Since == "" && len(tl.Turns) > 0 {
		b := devinCursorAt(src, end, anchor, nil)
		b.F = part
		b.B = tl.Turns[0].ID
		tl.BeforeCursor = encodeRowsCursor(b)
	}
	if opts.Filtered() {
		tl.NextCursor = tl.ThroughCursor
	}
	return tl, nil
}

// snapshotDropped is the dropped-open list for a cursor at the end of a
// chain snapshot (part frames of its last node when part > 0): the newest
// maxDroppedOpen tool calls the filter drops that no result on the
// snapshot answers, wherever they sit in it. A page read only a window of
// the snapshot, so its rows cannot tell which older calls are still open.
// It reads the messages holding open calls a page at a time, newest
// first, and stops once it has them, so a long history is never buffered.
func (r *devinReader) snapshotDropped(ctx context.Context, chain []int64, part int, opts RowsOptions) ([]string, error) {
	if !opts.Filtered() || len(chain) == 0 {
		return nil, nil
	}
	ids, _ := json.Marshal(chain)
	var newest []string // newest first
	for offset := 0; len(newest) < maxDroppedOpen; offset += devinOpenCallsPage {
		idx, calls, err := r.openCalls(ctx, string(ids), offset)
		if err != nil {
			return nil, err
		}
		nodes, tools, err := r.nodesAt(ctx, chain, idx)
		if err != nil {
			return nil, err
		}
		for _, n := range nodes { // newest first
			openIDs := map[string]bool{}
			for _, c := range calls[n.pos-1] {
				openIDs[firstNonEmptyString(c.id.String, fmt.Sprintf("%s#%d", n.msgID, c.k))] = true
			}
			frames := devinNodeFrames(n, tools)
			if part > 0 && n.pos == len(chain) {
				frames = frames[:min(part, len(frames))]
			}
			for j := len(frames) - 1; j >= 0 && len(newest) < maxDroppedOpen; j-- {
				if row := frames[j].Row; frames[j].Frame == "row" && openIDs[row.ID] && open(*row) && !opts.keeps(*row) {
					newest = append(newest, row.ID)
				}
			}
		}
		if len(idx) < devinOpenCallsPage {
			break
		}
	}
	slices.Reverse(newest)
	return newest, nil
}

type devinOpenCall struct {
	k  int
	id sql.NullString
}

// openCalls reads one page of devinOpenCallsSQL: the chain indexes of the
// messages, newest first, and each one's open calls.
func (r *devinReader) openCalls(ctx context.Context, chainJSON string, offset int) ([]int, map[int][]devinOpenCall, error) {
	rows, err := r.db.QueryContext(ctx, devinOpenCallsSQL, r.sid, chainJSON, devinOpenCallsPage, offset)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var idx []int
	calls := map[int][]devinOpenCall{}
	for rows.Next() {
		var pos int
		var c devinOpenCall
		if err := rows.Scan(&pos, &c.k, &c.id); err != nil {
			return nil, nil, err
		}
		if len(calls[pos]) == 0 {
			idx = append(idx, pos)
		}
		calls[pos] = append(calls[pos], c)
	}
	return idx, calls, rows.Err()
}

// older returns the last n rows of chain before the row boundary (all of
// chain when boundary is empty), materializing growing windows from the end
// as readOlderRows does for a file. chain ends at the cursor's snapshot;
// part is the cursor's frame count, how many frames of chain's last node
// that snapshot covers (0 for all of them), and the returned cursors keep it.
func (r *devinReader) older(ctx context.Context, src RowsSource, chain []int64, part, n int, boundary string, opts RowsOptions) (RowsTimeline, error) {
	var tl RowsTimeline
	drop, err := r.snapshotDropped(ctx, chain, part, opts)
	if err != nil {
		return tl, err
	}
	for window := 64; ; window *= 4 {
		start := max(len(chain)-window, 0)
		nodes, tools, err := r.nodes(ctx, chain, start, len(chain))
		if err != nil {
			return tl, err
		}
		set := newRowSet()
		for _, node := range nodes {
			frames := devinNodeFrames(node, tools)
			if part > 0 && node.pos == len(chain) {
				frames = frames[:min(part, len(frames))]
			}
			for _, fr := range frames {
				set.apply(fr)
			}
		}
		rows := set.list()
		found := boundary == ""
		if !found {
			for i, row := range rows {
				if row.ID == boundary {
					rows, found = rows[:i], true
					break
				}
			}
		}
		if start == 0 && !found {
			return tl, &ResyncError{"row_boundary_missing"}
		}
		rows = FilterRows(rows, opts)
		if !found || (len(rows) < n && start > 0) {
			continue
		}
		if len(rows) > n {
			rows = rows[len(rows)-n:]
		}
		anchor := ""
		if len(nodes) > 0 {
			anchor = nodes[len(nodes)-1].msgID
		}
		end := devinCursorAt(src, len(chain), anchor, drop)
		end.F = part
		tl.Turns = rows
		tl.ThroughCursor = encodeRowsCursor(end)
		if len(rows) > 0 {
			end.B, end.D = rows[0].ID, nil
			tl.BeforeCursor = encodeRowsCursor(end)
		}
		if opts.Filtered() {
			tl.NextCursor = tl.ThroughCursor
		}
		return tl, nil
	}
}

// since reads what joined the chain after c. Each node's last frame carries
// the cursor after that node; next is the cursor after everything read.
// checked is the chain node c's anchor was last verified against: while
// the same node still sits at c's position the prefix is unchanged (a
// node's ancestors are fixed), so the anchor query is skipped.
func (r *devinReader) since(ctx context.Context, chain []int64, c rowsCursor, checked *int64) (frames []RowFrame, next rowsCursor, err error) {
	if c.O == 0 || int(c.O) > len(chain) || chain[c.O-1] != *checked {
		if err := r.checkCursor(ctx, chain, c); err != nil {
			return nil, c, err
		}
	}
	// A batch that fails after earlier ones were read drops their frames,
	// so the error returns c unchanged and the next poll reads them again.
	from, skip := c.resumeAt()
	next = c
	err = r.eachDevinNode(ctx, chain, from, skip, func(n devinNode, nf []RowFrame, _ int) bool {
		next.O, next.A, next.F = int64(n.pos), n.msgID, 0
		if len(nf) > 0 {
			nf[len(nf)-1].Cursor = encodeRowsCursor(next)
		}
		frames = append(frames, nf...)
		return true
	})
	if err != nil {
		return nil, c, err
	}
	if next.O > 0 {
		*checked = chain[next.O-1]
	}
	return frames, next, nil
}

// followDevinRows is FollowRows for a Devin session: it polls the store's
// main chain. A store or session that disappears, or a chain that no longer
// holds the cursor, is resync_required; any other read error (the store
// busy past its timeout) is retried on the next poll. Every new message
// moves the chain head, so a poll that finds the head it last read skips
// the chain walk.
func followDevinRows(ctx context.Context, src RowsSource, after string, poll time.Duration, side *followSide) error {
	resync := func(reason string) error { return side.emit(RowFrame{Frame: "resync_required", Reason: reason}) }
	c, err := devinCursor(src, after)
	var re *ResyncError
	if errors.As(err, &re) {
		return resync(re.Reason)
	}
	r, err := openDevinReader(src)
	if errors.Is(err, fs.ErrNotExist) {
		return resync("source_missing")
	}
	if err != nil {
		return err
	}
	defer r.close()
	// The reader keeps one connection, which keeps reading a store that was
	// removed or replaced. Check the path still names the file it opened, as
	// the line-based follow does.
	opened, err := os.Stat(src.Path)
	if err != nil {
		return resync("source_missing")
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	checked := int64(-1)
	var read sql.NullInt64 // the head the last successful poll read through
	walked := false
	for {
		if info, err := os.Stat(src.Path); err != nil || !os.SameFile(info, opened) {
			return resync("source_replaced")
		}
		head, err := r.head(ctx)
		var frames []RowFrame
		if err == nil && (!walked || head != read) {
			var chain []int64
			if chain, err = r.walk(ctx, head); err == nil {
				frames, c, err = r.since(ctx, chain, c, &checked)
			}
			if err == nil {
				read, walked = head, true
			}
		}
		switch {
		case errors.As(err, &re):
			return resync(re.Reason)
		case errors.Is(err, fs.ErrNotExist):
			return resync("source_missing")
		}
		for _, fr := range frames {
			if err := side.emit(fr); err != nil {
				return err
			}
		}
		if err := side.tick(time.Now()); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// checkDevinFollowCursor is CheckFollowCursor for a Devin session.
func checkDevinFollowCursor(src RowsSource, after string) error {
	c, err := devinCursor(src, after)
	if err != nil {
		return err
	}
	r, err := openDevinReader(src)
	if errors.Is(err, fs.ErrNotExist) {
		return &ResyncError{"source_missing"}
	}
	if err != nil {
		return err
	}
	defer r.close()
	ctx := context.Background()
	chain, err := r.chain(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		return &ResyncError{"source_missing"}
	}
	if err != nil {
		return err
	}
	return r.checkCursor(ctx, chain, c)
}

// devinNodeFrames maps one main-chain message onto row frames.
func devinNodeFrames(n devinNode, tools map[string]devinTool) []RowFrame {
	text := timelineText(n.content)
	row := Row{ID: n.msgID, TS: n.ts, RawType: devinRawType}
	switch n.role {
	case "user":
		if strings.TrimSpace(text) == "" {
			return nil
		}
		row.Kind, row.Body = "user", text
		if !n.userInput {
			// Harness injections arrive as user messages too; the person
			// did not type them.
			row.Kind, row.Title = "system", firstLine(text, 120)
		}
		return []RowFrame{rowFrame(row)}
	case "assistant":
		return devinAssistantFrames(n, text, tools)
	case "tool":
		if n.toolCallID == "" {
			return nil
		}
		return []RowFrame{updateFrame(devinResultRow(n, text, tools[n.toolCallID]))}
	case "system":
		switch n.source {
		case "compaction":
			row.Kind, row.Title, row.Body = "compaction", "Context compacted", text
		case "response_interrupted":
			row.Kind, row.Title = "system", firstLine(text, 120)
		default:
			// The system prompt, rules, skill lists and context-usage
			// footers Devin injects are never conversation rows.
			return nil
		}
		return []RowFrame{rowFrame(row)}
	}
	return nil
}

// devinAssistantFrames keeps an assistant message's thinking, text and tool
// calls as separate rows, in the order Devin shows them.
func devinAssistantFrames(n devinNode, text string, tools map[string]devinTool) []RowFrame {
	var out []RowFrame
	if strings.TrimSpace(n.thinking) != "" {
		out = append(out, rowFrame(Row{ID: n.msgID + "#thinking", Kind: "thinking", TS: n.ts, Title: "Thinking", Body: n.thinking, RawType: devinRawType}))
	}
	if strings.TrimSpace(text) != "" {
		out = append(out, rowFrame(Row{ID: n.msgID, Kind: "assistant", TS: n.ts, Body: text, RawType: devinRawType}))
	}
	for i, call := range timelineArray(n.toolCalls) {
		b := timelineObject(call)
		name := timelineString(b["name"])
		id := firstNonEmptyString(timelineString(b["id"]), fmt.Sprintf("%s#%d", n.msgID, i))
		st := tools[id]
		row := toolCallRow(devinToolKind(name, st.kind), name, id, n.ts, b["arguments"])
		row.RawType = devinRawType
		// Devin's own title ("Read file", "Searched for …") reads better
		// than the tool name; a command keeps its first line as the title.
		if st.title != "" && row.Kind != "bash" {
			row.Title = st.title
		}
		out = append(out, rowFrame(row))
	}
	return out
}

// devinResultRow is the update a tool result message merges into its call.
func devinResultRow(n devinNode, text string, st devinTool) Row {
	failed := (n.success != nil && !*n.success) || (n.exitCode != nil && *n.exitCode != 0)
	row := resultRow(n.toolCallID, text, failed)
	if n.exitCode != nil {
		row.Meta["exit_code"] = *n.exitCode
		if *n.exitCode != 0 {
			row.Summary = fmt.Sprintf("Exit code %d", *n.exitCode)
		}
	}
	if st.added != nil {
		row.Meta["added"], row.Meta["removed"] = *st.added, *st.removed
		row.Summary = "Added " + plural(*st.added, "line") + ", removed " + plural(*st.removed, "line")
	}
	if lines, _ := row.Meta["lines"].(int); row.Summary == "" && lines > 3 {
		row.Summary = fmt.Sprintf("… +%d lines", lines-3)
	}
	return row
}

// devinToolKind maps a Devin tool name to its row kind, falling back to the
// ACP kind tool_call_state records for tools it does not name.
func devinToolKind(name, stateKind string) string {
	switch strings.ToLower(name) {
	case "exec", "get_output":
		return "bash"
	case "read", "grep", "find_file_by_name", "glob":
		return "read"
	case "edit", "write", "multi_edit", "notebook_edit":
		return "edit"
	case "todo_write":
		return "todo"
	case "run_subagent", "read_subagent":
		return "subagent"
	case "ask_user_question":
		return "question"
	case "skill":
		return "skill"
	}
	switch stateKind {
	case "execute":
		return "bash"
	case "read", "search":
		return "read"
	case "edit", "delete", "move":
		return "edit"
	}
	return "tool"
}
