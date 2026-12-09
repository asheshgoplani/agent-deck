package remotechat

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// DefaultMaxRows is how many rows the cache keeps when WithMaxRows is not
// given. Older rows are dropped first; the remote still has them.
const DefaultMaxRows = 2000

// maxCursorBytes bounds a stored cursor (recall cursors are a few hundred
// bytes; the web route accepts up to 64 KiB).
const maxCursorBytes = 64 << 10

// cursorRE is the base64url alphabet `recall` cursors use. A stored cursor
// rides on the remote command line later, so nothing else is kept.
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
// FramesPage. Reset replaces the cache instead of extending it (a first
// read, or after resync_required).
type Page struct {
	Turns   []json.RawMessage
	Updates []json.RawMessage
	Removed []string
	Cursor  string
	Reset   bool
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
		case "row":
			p.Turns = append(p.Turns, f.Row)
		case "update":
			p.Updates = append(p.Updates, f.Row)
		case "remove":
			p.Removed = append(p.Removed, f.ID)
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
// complete through ("" when the cache is empty or was cleared).
func (s *Store) Rows() ([]json.RawMessage, string, error) {
	rows, err := s.readRows()
	if err != nil {
		return nil, "", err
	}
	c, err := readFile(filepath.Join(s.dir, "cursor"))
	if err != nil {
		return nil, "", err
	}
	out := make([]json.RawMessage, 0, len(rows))
	for _, r := range rows {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, "", fmt.Errorf("remotechat: encode a cached row: %w", err)
		}
		out = append(out, b)
	}
	cursor := strings.TrimSpace(string(c))
	if !validCursor(cursor) {
		cursor = ""
	}
	return out, cursor, nil
}

func (s *Store) readRows() ([]row, error) {
	b, err := readFile(filepath.Join(s.dir, "rows.jsonl"))
	if err != nil {
		return nil, err
	}
	var rows []row
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), maxFileBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var r row
		if json.Unmarshal(line, &r) != nil || r.id() == "" {
			continue // a torn or foreign line is dropped, not fatal
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("remotechat: read rows.jsonl: %w", err)
	}
	return rows, nil
}

// Apply merges p into the cache under the chat lock and saves it: rows are
// replaced or appended by id, updates merged into the row with their id
// (meta keys merged; `queued:false` with a `ts` moves the row to the end,
// as the follow contract says), removed ids dropped. The rows are written
// before the cursor, so a crash in between leaves a cursor that is older
// than the rows, and replaying from it is harmless (every change is by id).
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
	if !p.Reset {
		if rows, err = s.readRows(); err != nil {
			return err
		}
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
	var buf bytes.Buffer
	for _, r := range rows {
		b, err := json.Marshal(r)
		if err != nil {
			return fmt.Errorf("remotechat: encode a cached row: %w", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := writeFile(filepath.Join(s.dir, "rows.jsonl"), buf.Bytes()); err != nil {
		return err
	}
	switch {
	case p.Cursor != "":
		return writeFile(filepath.Join(s.dir, "cursor"), []byte(p.Cursor+"\n"))
	case p.Reset:
		return removeFile(filepath.Join(s.dir, "cursor"))
	}
	return nil
}

func mergeRows(rows []row, p Page) ([]row, error) {
	index := make(map[string]int, len(rows))
	for i, r := range rows {
		index[r.id()] = i
	}
	for _, raw := range p.Turns {
		var r row
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("remotechat: parse a row: %w", err)
		}
		id := r.id()
		if id == "" {
			continue
		}
		if i, ok := index[id]; ok {
			rows[i] = r
			continue
		}
		index[id] = len(rows)
		rows = append(rows, r)
	}
	for _, raw := range p.Updates {
		var u row
		if err := json.Unmarshal(raw, &u); err != nil {
			return nil, fmt.Errorf("remotechat: parse a row update: %w", err)
		}
		i, ok := index[u.id()]
		if !ok {
			continue // an update for a row the cache does not hold is ignored
		}
		merged, move := mergeRow(rows[i], u)
		rows[i] = merged
		if move {
			rows = append(append(rows[:i:i], rows[i+1:]...), merged)
			index = reindex(rows)
		}
	}
	if len(p.Removed) > 0 {
		drop := make(map[string]bool, len(p.Removed))
		for _, id := range p.Removed {
			drop[id] = true
		}
		kept := rows[:0]
		for _, r := range rows {
			if !drop[r.id()] {
				kept = append(kept, r)
			}
		}
		rows = kept
	}
	return rows, nil
}

func reindex(rows []row) map[string]int {
	index := make(map[string]int, len(rows))
	for i, r := range rows {
		index[r.id()] = i
	}
	return index
}

// mergeRow applies update u to r: fields present in u replace r's, meta
// keys are merged. move reports a queued message absorbed with a new ts.
func mergeRow(r, u row) (row, bool) {
	out := make(row, len(r)+len(u))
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

// ClearCache drops the cached rows and the cursor. Drafts and the outbox
// stay: they hold what the user wrote.
func (s *Store) ClearCache() error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := removeFile(filepath.Join(s.dir, "rows.jsonl")); err != nil {
		return err
	}
	return removeFile(filepath.Join(s.dir, "cursor"))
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
// intent and its landed row are therefore one message, never two.
func Merge(rows []json.RawMessage, intents []Intent) []Message {
	byRow := map[string]*Intent{}
	for i := range intents {
		if id := intents[i].LandedRowID; id != "" {
			byRow[id] = &intents[i]
		}
	}
	out := make([]Message, 0, len(rows)+len(intents))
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
	pending := append([]Intent(nil), intents...)
	sortIntents(pending)
	for i := range pending {
		if shown[pending[i].ID] {
			continue
		}
		in := pending[i]
		out = append(out, Message{Intent: &in})
	}
	return out
}
