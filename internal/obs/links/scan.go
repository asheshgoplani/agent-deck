package links

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// maxLineBytes caps one JSONL record (recall/reader's MaxLineBytes): a
// longer line is consumed whole and skipped, so one pathological record
// cannot grow the resident set.
const maxLineBytes = 4 << 20

// headSigBytes is how much of the file's start the cursor signs to notice
// a file rewritten in place under the same inode.
const headSigBytes = 256

// readBufBytes is the read buffer of one pass.
const readBufBytes = 1 << 20

// now is the clock for rows whose record has no usable time and for the
// cursor's scanned_at.
var now = time.Now

// format is how a harness's transcript is read.
type format int

const (
	// formatJSONL: an append-only JSONL file, tailed from a byte offset.
	formatJSONL format = iota
	// formatDocument: one JSON document rewritten on every turn (Gemini),
	// reparsed whole whenever it changes; error counts are totals.
	formatDocument
)

type harness struct {
	format format
	errors lineHandler // JSONL formats only
}

// harnesses maps a tool name to its reader. Hermes (rows in its own
// SQLite store) and OpenCode (a tree of JSON files per session) are not
// single transcript files and are not read yet.
var harnesses = map[string]harness{
	"claude": {format: formatJSONL, errors: claudeErrors},
	"codex":  {format: formatJSONL, errors: codexErrors},
	"pi":     {format: formatJSONL, errors: piErrors},
	"gemini": {format: formatDocument},
}

// Supported reports whether Scan reads tool's transcripts.
func Supported(tool string) bool {
	_, ok := harnesses[tool]
	return ok
}

// Scan reads the part of s's transcript not seen by an earlier Scan and
// records the GitHub links and error kinds it finds. It returns how many
// links were new to the session and how many error events it counted. The
// transcript is opened read-only and never written. A missing transcript is
// not an error (0, 0, nil); an unsupported tool returns ErrUnsupportedTool.
// The tables must exist (EnsureSchema).
func Scan(ctx context.Context, db *sql.DB, s Session) (newLinks, newErrors int, err error) {
	if s.ID == "" {
		return 0, 0, errors.New("scanning session links: empty session id")
	}
	h, ok := harnesses[s.Tool]
	if !ok {
		return 0, 0, fmt.Errorf("scanning session %q links: tool %q: %w", s.ID, s.Tool, ErrUnsupportedTool)
	}
	f, err := os.Open(s.TranscriptPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("opening transcript of session %q: %w", s.ID, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, 0, fmt.Errorf("reading transcript info of session %q: %w", s.ID, err)
	}
	prev, had, err := loadCursor(db, s.ID)
	if err != nil {
		return 0, 0, err
	}
	cur := cursor{path: s.TranscriptPath, size: info.Size(), mtimeNS: info.ModTime().UnixNano()}
	cur.dev, cur.ino = fileIdentity(info)
	cur.headLen, cur.headHash, err = headSignature(f, info.Size())
	if err != nil {
		return 0, 0, fmt.Errorf("reading transcript head of session %q: %w", s.ID, err)
	}

	from := int64(0)
	if had && sameFile(prev, cur, f) {
		from = prev.offset
	}
	res := newResult()
	switch h.format {
	case formatDocument:
		if had && from > 0 && prev.size == cur.size && prev.mtimeNS == cur.mtimeNS {
			return 0, 0, touchCursor(db, s.ID, now().UTC()) // unchanged
		}
		if err := scanDocument(ctx, f, res); err != nil {
			return 0, 0, fmt.Errorf("scanning transcript of session %q: %w", s.ID, err)
		}
		cur.offset = cur.size
	default:
		if had && from == cur.size {
			return 0, 0, touchCursor(db, s.ID, now().UTC()) // nothing appended
		}
		end, err := scanJSONL(ctx, f, from, h.errors, res)
		if err != nil {
			return 0, 0, fmt.Errorf("scanning transcript of session %q: %w", s.ID, err)
		}
		cur.offset = end
	}
	return commit(db, s.ID, res, cur, h.format == formatDocument, now().UTC())
}

// sameFile reports whether the cursor still describes the file: same path
// and identity, not shorter than what was read, and the same leading bytes
// (a file truncated and rewritten in place keeps its inode but not its
// head).
func sameFile(prev, cur cursor, f *os.File) bool {
	if prev.path != cur.path || prev.dev != cur.dev || prev.ino != cur.ino || cur.size < prev.offset {
		return false
	}
	if prev.headLen == cur.headLen {
		return prev.headHash == cur.headHash
	}
	// The file was shorter than headSigBytes last time: compare the prefix
	// that was signed then.
	if cur.headLen < prev.headLen {
		return false
	}
	_, h, err := headSignature(f, prev.headLen)
	return err == nil && h == prev.headHash
}

// headSignature hashes the first min(size, headSigBytes) bytes. Only the
// 64-bit hash is stored, never the bytes.
func headSignature(f *os.File, size int64) (int64, uint64, error) {
	n := min(size, headSigBytes)
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, err
	}
	h := fnv.New64a()
	_, _ = h.Write(buf)
	return n, h.Sum64(), nil
}

func fileIdentity(info os.FileInfo) (uint64, uint64) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return uint64(st.Dev), uint64(st.Ino) //nolint:gosec,unconvert // Dev is int32 on darwin; opaque identifier bits
	}
	return 0, 0
}

// scanJSONL reads complete records from byte offset from and returns the
// offset just past the last complete one. A torn trailing line (no newline
// yet) is left for the next pass.
func scanJSONL(ctx context.Context, f *os.File, from int64, errs lineHandler, res *result) (int64, error) {
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return from, err
	}
	r := bufio.NewReaderSize(f, readBufBytes)
	lineStart := from // offset of the line being assembled
	var lineLen int64 // bytes of it read so far
	var long []byte   // a line longer than the buffer, kept while under the cap
	over := false     // the line passed maxLineBytes: consumed, never decoded
	for n := 0; ; n++ {
		if n%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return lineStart, err
			}
		}
		chunk, err := r.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			lineLen += int64(len(chunk))
			if !over && len(long)+len(chunk) <= maxLineBytes {
				long = append(long, chunk...)
			} else {
				over, long = true, nil
			}
			continue
		case errors.Is(err, io.EOF):
			// Torn tail (or clean end): the cursor stops at the start of
			// the incomplete line, which the next pass reads again.
			return lineStart, nil
		case err != nil:
			return lineStart, err
		}
		lineLen += int64(len(chunk))
		if !over {
			line := chunk
			if long != nil {
				long = append(long, chunk...)
				line = long
			}
			handleLine(line, errs, res)
		}
		lineStart += lineLen
		lineLen, long, over = 0, nil, false
	}
}

func handleLine(line []byte, errs lineHandler, res *result) {
	var at time.Time
	if hasGitHubMarker(line) {
		ls := extractLinks(line)
		if len(ls) > 0 {
			at = lineTime(line)
			for _, l := range ls {
				res.addLink(l, at)
			}
		}
	}
	errs(line, res.addError)
}

// scanDocument streams a Gemini chat document ({..., "messages": [...]})
// one message at a time. Its counts replace the stored totals, so anything
// short of a complete document (no messages array, or one cut off while
// Gemini rewrites the file) is an error and nothing is written.
func scanDocument(ctx context.Context, f *os.File, res *result) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dec := json.NewDecoder(bufio.NewReaderSize(f, readBufBytes))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("not a JSON object")
	}
	sawMessages := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		if key != "messages" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return err
			}
			continue
		}
		if sawMessages {
			return errors.New("duplicate messages field")
		}
		sawMessages = true
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return errors.New("messages is not an array")
		}
		for dec.More() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return err
			}
			var m geminiMessage
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			at := parseTime(m.Timestamp)
			for _, l := range extractLinks(raw) {
				res.addLink(l, at)
			}
			geminiErrors(&m, res.addError)
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
			return errors.New("messages array is incomplete")
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return errors.New("document is incomplete")
	}
	if !sawMessages {
		return errors.New("no messages array")
	}
	return nil
}
