package remotechat

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"
)

// DefaultMaxRows is how many rows the cache keeps when WithMaxRows is not
// given. Older rows are dropped first; the remote still has them.
const DefaultMaxRows = 2000

// maxCacheBytes bounds the cache file: past it the oldest rows are
// dropped, so the store never writes a file readFile would refuse.
const maxCacheBytes = 32 << 20

// cacheFile holds the cursor (first line) and the rows, so both always
// change together in one atomic rename.
const cacheFile = "cache.jsonl"

// maxCursorBytes bounds a stored cursor (recall cursors are a few hundred
// bytes; the web route accepts up to 64 KiB).
const maxCursorBytes = 64 << 10

// validCursor accepts the base64url alphabet `recall` cursors use. A
// stored cursor rides on the remote command line later, so nothing else is
// kept. base64url allows a leading '-': pass a cursor only inline in its
// flag (--after=<cursor>, --since=<cursor>), never as its own argument.
func validCursor(c string) bool {
	if c == "" || len(c) > maxCursorBytes {
		return false
	}
	for _, r := range c {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// row is one cached row: its fields as raw JSON, so fields this build does
// not know survive a round trip.
type row map[string]json.RawMessage

func (r row) id() string {
	var id string
	if json.Unmarshal(r["id"], &id) != nil {
		return ""
	}
	return id
}

// Page is one answer to apply: a `recall timeline` read (Turns, Updates,
// Removed, through the cursor) or a batch of follow frames converted by
// FramesPage (Ops). Reset replaces the cache instead of extending it (a
// first read, or after resync_required).
//
// A timeline page applies its Turns, then Updates, then Removed (as the web
// client does); Ops then apply one by one in stream order. A row an update
// moves (`queued:false` with a ts) goes to its ts position, so the result
// does not depend on that order and replaying a batch is harmless.
type Page struct {
	Turns   []json.RawMessage
	Updates []json.RawMessage
	Removed []string
	Ops     []Op
	Cursor  string
	Reset   bool
	// After is the cursor this page continues from ("" for a page that
	// does not continue one). Apply refuses such a page with errCacheGone
	// when the cache has no cursor any more (it was cleared meanwhile): it
	// would rebuild the cache from the changes alone.
	After string
}

// errCacheGone: the cache was cleared under a page that continues it; the
// caller reads from scratch.
var errCacheGone = errors.New("remotechat: the chat cache was cleared meanwhile")

// Op is one follow frame: "row" (append or replace Row), "update" (merge
// Row into the row with its id) or "remove" (drop ID).
type Op struct {
	Frame string
	Row   json.RawMessage
	ID    string
}

// FramesPage turns `recall follow` frames into a Page: row frames append,
// update frames merge, remove frames drop. Status and delivery frames carry
// no rows and are skipped. A resync_required frame returns resync true and
// stops: the caller must read the timeline again (with Reset).
func FramesPage(frames []json.RawMessage) (p Page, resync bool, err error) {
	for _, raw := range frames {
		var f struct {
			Frame  string          `json:"frame"`
			Row    json.RawMessage `json:"row"`
			ID     string          `json:"id"`
			Cursor string          `json:"cursor"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return Page{}, false, fmt.Errorf("remotechat: parse a follow frame: %w", err)
		}
		switch f.Frame {
		case "row", "update":
			p.Ops = append(p.Ops, Op{Frame: f.Frame, Row: f.Row})
		case "remove":
			p.Ops = append(p.Ops, Op{Frame: f.Frame, ID: f.ID})
		case "resync_required":
			return Page{}, true, nil
		}
		if f.Cursor != "" {
			p.Cursor = f.Cursor
		}
	}
	return p, false, nil
}

// Rows returns the cached rows, oldest first, and the cursor they are
// complete through ("" when the cache is empty or was cleared). Both come
// from one file, so they always match.
func (s *Store) Rows() ([]json.RawMessage, string, error) {
	rows, cursor, _, err := s.Cache()
	return rows, cursor, err
}

// Cache is Rows plus when the cache was last written (zero when never),
// which Merge needs.
func (s *Store) Cache() ([]json.RawMessage, string, time.Time, error) {
	if err := s.checkTree(); err != nil {
		return nil, "", time.Time{}, err
	}
	// An unchanged file is not decoded again. This process's own writes
	// drop the memo; another process's write is an atomic rename, told
	// apart by file identity, size and modification time. A file system
	// can reuse an inode, so a write by another TUI that keeps the size
	// within the same time tick can be missed until the next change.
	fi, statErr := os.Lstat(filepath.Join(s.dir, cacheFile))
	s.memoMu.Lock()
	defer s.memoMu.Unlock()
	if m := s.memo; statErr == nil && m != nil && os.SameFile(m.fi, fi) && m.fi.Size() == fi.Size() && m.fi.ModTime().Equal(fi.ModTime()) {
		return append([]json.RawMessage(nil), m.rows...), m.cursor, m.updated, nil
	}
	rows, cursor, updated, err := s.readCache()
	if err != nil {
		return nil, "", time.Time{}, err
	}
	out := make([]json.RawMessage, 0, len(rows))
	for _, r := range rows {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, "", time.Time{}, fmt.Errorf("remotechat: encode a cached row: %w", err)
		}
		out = append(out, b)
	}
	s.memo = nil
	if statErr == nil && fi.Mode().IsRegular() {
		s.memo = &cacheMemo{fi: fi, rows: out, cursor: cursor, updated: updated}
	}
	return append([]json.RawMessage(nil), out...), cursor, updated, nil
}

// cacheHeader is the first line of cache.jsonl.
type cacheHeader struct {
	Cursor string `json:"cursor"`
	// Updated is when the cache was last written (local clock).
	Updated string `json:"updated,omitempty"`
}

// cacheDecodes counts cache file decodes (tests).
var cacheDecodes atomic.Int64

func (s *Store) readCache() ([]row, string, time.Time, error) {
	cacheDecodes.Add(1)
	b, err := readFile(filepath.Join(s.dir, cacheFile))
	if err != nil {
		return nil, "", time.Time{}, err
	}
	var updated time.Time
	var rows []row
	cursor := ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), maxFileBytes)
	first := true
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if first {
			first = false
			var h cacheHeader
			if json.Unmarshal(line, &h) == nil {
				if validCursor(h.Cursor) {
					cursor = h.Cursor
				}
				updated = parseStamp(h.Updated)
			}
			continue
		}
		if len(line) == 0 {
			continue
		}
		var r row
		if json.Unmarshal(line, &r) != nil || r.id() == "" {
			continue // a foreign line is dropped, not fatal
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		return nil, "", time.Time{}, fmt.Errorf("remotechat: read %s: %w", cacheFile, err)
	}
	return rows, cursor, updated, nil
}

// Apply merges p into the cache under the chat lock and saves it in one
// atomic write: rows are replaced or appended by id, updates merged into
// the row with their id (meta keys merged; `queued:false` with a `ts`
// moves the row to the end, as the follow contract says), removed ids
// dropped. The cursor and the rows are one file, so a crash leaves either
// the old cache or the new one. The oldest rows are dropped past MaxRows
// or maxCacheBytes.
func (s *Store) Apply(p Page) error {
	if p.Cursor != "" && !validCursor(p.Cursor) {
		return errors.New("remotechat: invalid cursor")
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	var rows []row
	cursor := ""
	if !p.Reset {
		if rows, cursor, _, err = s.readCache(); err != nil {
			return err
		}
		if p.After != "" && cursor == "" {
			return errCacheGone
		}
	}
	if p.Cursor != "" {
		cursor = p.Cursor
	}
	rows, err = mergeRows(rows, p)
	if err != nil {
		return err
	}
	max := s.rows
	if max <= 0 {
		max = DefaultMaxRows
	}
	if len(rows) > max {
		rows = rows[len(rows)-max:]
	}
	encoded := make([][]byte, len(rows))
	total := 0
	for i, r := range rows {
		b, err := json.Marshal(r)
		if err != nil {
			return fmt.Errorf("remotechat: encode a cached row: %w", err)
		}
		encoded[i] = b
		total += len(b) + 1
	}
	for len(encoded) > 0 && total > maxCacheBytes {
		total -= len(encoded[0]) + 1
		encoded = encoded[1:]
	}
	head, err := json.Marshal(cacheHeader{Cursor: cursor, Updated: s.stamp()})
	if err != nil {
		return fmt.Errorf("remotechat: encode the cache header: %w", err)
	}
	var buf bytes.Buffer
	buf.Grow(len(head) + 1 + total)
	buf.Write(head)
	buf.WriteByte('\n')
	for _, b := range encoded {
		buf.Write(b)
		buf.WriteByte('\n')
	}
	s.dropMemo() // this process wrote: never trust the file stat alone
	return writeFile(filepath.Join(s.dir, cacheFile), buf.Bytes())
}

func mergeRows(rows []row, p Page) ([]row, error) {
	c := &rowSet{rows: rows}
	c.reindex()
	for _, raw := range p.Turns {
		if err := c.put(raw); err != nil {
			return nil, err
		}
	}
	for _, raw := range p.Updates {
		if err := c.update(raw); err != nil {
			return nil, err
		}
	}
	for _, id := range p.Removed {
		c.remove(id)
	}
	for _, op := range p.Ops {
		var err error
		switch op.Frame {
		case "row":
			err = c.put(op.Row)
		case "update":
			err = c.update(op.Row)
		case "remove":
			c.remove(op.ID)
		}
		if err != nil {
			return nil, err
		}
	}
	return c.rows, nil
}

// rowSet is the cache's rows with an index by id.
type rowSet struct {
	rows  []row
	index map[string]int
}

func (c *rowSet) reindex() {
	c.index = make(map[string]int, len(c.rows))
	for i, r := range c.rows {
		c.index[r.id()] = i
	}
}

// put appends a row, or replaces the row with its id.
func (c *rowSet) put(raw json.RawMessage) error {
	var r row
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("remotechat: parse a row: %w", err)
	}
	id := r.id()
	if id == "" {
		return nil
	}
	if b, err := json.Marshal(r); err == nil {
		r = boundRow(r, len(b)) // measured as stored: Marshal escapes <, > and &
	}
	if i, ok := c.index[id]; ok {
		c.rows[i] = r
		return nil
	}
	c.index[id] = len(c.rows)
	c.rows = append(c.rows, r)
	return nil
}

// update merges an update into the row with its id; an unknown id is
// ignored.
func (c *rowSet) update(raw json.RawMessage) error {
	var u row
	if err := json.Unmarshal(raw, &u); err != nil {
		return fmt.Errorf("remotechat: parse a row update: %w", err)
	}
	i, ok := c.index[u.id()]
	if !ok {
		return nil
	}
	merged, move := mergeRow(c.rows[i], u)
	if b, err := json.Marshal(merged); err == nil {
		merged = boundRow(merged, len(b))
	}
	c.rows[i] = merged
	if move {
		// Moving a row never grows the set. Reuse its original slot.
		rest := slices.Delete(c.rows, i, i+1)
		at := insertAt(rest, rowTime(merged))
		c.rows = slices.Insert(rest, at, merged)
		c.reindex()
	}
	return nil
}

// rowTime is a row's ts, zero when it has none.
func rowTime(r row) time.Time {
	var ts string
	if json.Unmarshal(r["ts"], &ts) != nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}
	}
	return t
}

// insertAt is where a moved row with time t goes: after the last row whose
// ts is not after t, or at the end when t is zero or no row qualifies.
func insertAt(rows []row, t time.Time) int {
	if t.IsZero() {
		return len(rows)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if rt := rowTime(rows[i]); !rt.IsZero() && !rt.After(t) {
			return i + 1
		}
	}
	return len(rows)
}

// boundRow keeps a row of size bytes within maxRowBytes: a larger row keeps
// its id, kind, ts and flags, loses its text and children, and is marked
// truncated, so one huge row never pushes the whole history out.
func boundRow(r row, size int) row {
	if size <= maxRowBytes {
		return r
	}
	out := row{"truncated": json.RawMessage("true"), "id": r["id"]}
	for _, k := range []string{"kind", "ts", "queued", "finished", "is_error", "tool_id", "raw_type"} {
		if v, ok := r[k]; ok && len(v) <= 1024 {
			out[k] = v
		}
	}
	return out
}

func (c *rowSet) remove(id string) {
	i, ok := c.index[id]
	if !ok {
		return
	}
	c.rows = append(c.rows[:i:i], c.rows[i+1:]...)
	c.reindex()
}

// mergeRow applies update u to r: fields present in u replace r's, meta
// keys are merged. move reports a queued message absorbed with a new ts.
func mergeRow(r, u row) (row, bool) {
	// Updates often replace existing fields. Reserve only a small initial
	// map and let it grow for additional fields.
	out := make(row, min(len(r), 32))
	for k, v := range r {
		out[k] = v
	}
	for k, v := range u {
		if k == "meta" {
			var base, add map[string]json.RawMessage
			_ = json.Unmarshal(r["meta"], &base)
			if json.Unmarshal(v, &add) == nil && base != nil {
				for mk, mv := range add {
					base[mk] = mv
				}
				if b, err := json.Marshal(base); err == nil {
					out[k] = b
					continue
				}
			}
		}
		out[k] = v
	}
	_, hasTS := u["ts"]
	return out, hasTS && string(bytes.TrimSpace(u["queued"])) == "false"
}

// landedGrace is how long after a landing was seen the cache may still lack
// its row (a follow that lags or reconnects) before the row counts as
// trimmed.
const landedGrace = time.Minute

// trimmedSkew allows for the remote's clock running ahead of this one
// (its row ts later than the local time the intent was written).
const trimmedSkew = 10 * time.Minute

// trimmed reports a landed intent whose row was trimmed from the cache:
// the cache was written well after the landing was seen and still lacks
// it (updated and LandedSeenAt are both on the local clock), and the
// intent is older than the oldest cached row. The second test keeps a
// landing whose row is never cached (a slash command lands as a
// "command" row) in the chat.
func trimmed(updated, oldest time.Time, in Intent) bool {
	seen := parseStamp(in.LandedSeenAt)
	created := parseStamp(in.CreatedAt)
	return !updated.IsZero() && !seen.IsZero() && updated.After(seen.Add(landedGrace)) &&
		!oldest.IsZero() && !created.IsZero() && created.Before(oldest.Add(-trimmedSkew))
}

// ClearCache drops the cached rows and the cursor. Drafts and the outbox
// stay: they hold what the user wrote.
func (s *Store) ClearCache() error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	s.dropMemo() // this process wrote: never trust the file stat alone
	return removeFile(filepath.Join(s.dir, cacheFile))
}

// Message is one entry of the merged chat: a cached row, a pending intent,
// or a row together with the intent that produced it.
type Message struct {
	// Row is the cached row; nil for an intent the remote has not shown yet.
	Row json.RawMessage
	// Intent is the outbox entry behind the message, when there is one.
	Intent *Intent
}

// Merge joins rows and intents into the chat the view shows: every row in
// order, with an intent attached to the row it landed as (LandedRowID), and
// the intents not shown as a row yet after them, oldest first. A pending
// intent and its landed row are therefore one message, never two. A landed
// intent whose row was trimmed from the cache (see trimmed) is left out:
// it is history, not something still on its way.
// updated is when the cache was last written (Store.Cache).
func Merge(rows []json.RawMessage, intents []Intent, updated time.Time) []Message {
	byRow := map[string]*Intent{}
	for i := range intents {
		if id := intents[i].LandedRowID; id != "" {
			byRow[id] = &intents[i]
		}
	}
	// Rows can be skipped and landed intents share a slot with their row.
	// Size for the larger input, up to one default cache. Let append
	// grow the result when there are more distinct messages.
	hint := min(max(len(rows), len(intents)), DefaultMaxRows)
	out := make([]Message, 0, hint)
	shown := map[string]bool{}
	for _, raw := range rows {
		var r row
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		m := Message{Row: raw}
		if in := byRow[r.id()]; in != nil {
			m.Intent = in
			shown[in.ID] = true
		}
		out = append(out, m)
	}
	var oldest time.Time
	if len(rows) > 0 {
		var r row
		if json.Unmarshal(rows[0], &r) == nil {
			oldest = rowTime(r)
		}
	}
	pending := append([]Intent(nil), intents...)
	sortIntents(pending)
	for i := range pending {
		if shown[pending[i].ID] {
			continue
		}
		in := pending[i]
		landed := in.LandedRowID != "" && in.State == StateHandedOff && in.RemoteState == "landed"
		if landed && trimmed(updated, oldest, in) {
			continue
		}
		if landed {
			// Landed, but its row is not cached (a slash command lands as
			// a command row): place it at its time among the rows, not
			// after all of them.
			out = insertByTime(out, Message{Intent: &in}, parseStamp(in.CreatedAt))
			continue
		}
		out = append(out, Message{Intent: &in})
	}
	return out
}

// insertByTime puts m before the first row message later than t (the
// remote's row ts against a local time: a skew only moves it a little).
func insertByTime(out []Message, m Message, t time.Time) []Message {
	if t.IsZero() {
		return append(out, m)
	}
	for i := range out {
		if out[i].Row == nil {
			continue
		}
		var r row
		if json.Unmarshal(out[i].Row, &r) != nil {
			continue
		}
		if rt := rowTime(r); !rt.IsZero() && rt.After(t) {
			return append(out[:i], append([]Message{m}, out[i:]...)...)
		}
	}
	return append(out, m)
}

// dropMemo forgets the last decoded cache (see Cache).
func (s *Store) dropMemo() {
	s.memoMu.Lock()
	s.memo = nil
	s.memoMu.Unlock()
}

// hasCache reports whether the cache file is there (cheap: no read).
func (s *Store) hasCache() bool {
	_, err := os.Lstat(filepath.Join(s.dir, cacheFile))
	return err == nil
}
