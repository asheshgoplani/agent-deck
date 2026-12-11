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

// beforeCommit, when set by a test, runs between reading a pass and
// writing it, to interleave a second Scan.
var beforeCommit func()

// afterResolve, when set by a test, runs between resolving the transcript
// path and opening it, to swap the file or a parent directory meanwhile.
var afterResolve func()

// afterWalk, when set by a test, runs after the file is opened through the
// anchored walk and before it is checked to still be at its resolved path,
// to move a directory meanwhile.
var afterWalk func()

// afterOpen, when set by a test, runs right after Scan opened the
// transcript, to move it before any of Scan's later paths run.
var afterOpen func()

// format is how a harness's transcript is read.
type format int

const (
	// formatJSONL: an append-only JSONL file, tailed from a byte offset.
	formatJSONL format = iota
	// formatDocument: one JSON document rewritten on every turn (Gemini),
	// reparsed whole whenever it changes; error counts are totals.
	formatDocument
	// formatOpenCodeTree: OpenCode's per-session tree of JSON files,
	// reparsed whole whenever it changes (opencode.go).
	formatOpenCodeTree
)

type harness struct {
	format format
	errors lineHandler // JSONL formats only
}

// harnesses maps a tool name to its reader. Hermes (rows in its own
// SQLite store) is not a transcript file and is not read.
var harnesses = map[string]harness{
	"claude":   {format: formatJSONL, errors: claudeErrors},
	"codex":    {format: formatJSONL, errors: codexErrors},
	"pi":       {format: formatJSONL, errors: piErrors},
	"gemini":   {format: formatDocument},
	"opencode": {format: formatOpenCodeTree},
}

// Supported reports whether Scan reads tool's transcripts.
func Supported(tool string) bool {
	_, ok := harnesses[tool]
	return ok
}

// Scan reads the part of s's transcript not seen by an earlier Scan and
// records the GitHub links and error kinds it finds. It returns how many
// links were new to the session and how many error events it counted. The
// transcript is opened read-only and never written, and only when its
// symlink-resolved path is inside one of roots for s.Tool (see
// openTranscript): any other path returns ErrOutsideRoots, and a directory,
// FIFO or device ErrNotRegular, before anything is read or stored. A
// missing transcript inside a root is not an error (0, 0, nil); an
// unsupported tool returns ErrUnsupportedTool. An OpenCode session is read
// from its tree of JSON files (opencode.go), under the same containment
// rules.
// The tables must exist (EnsureSchema). Scans of one session may run at
// once: the first to commit wins and the other writes nothing (0, 0, nil).
func Scan(ctx context.Context, db *sql.DB, roots []Root, s Session) (newLinks, newErrors int, err error) {
	if s.ID == "" {
		return 0, 0, errors.New("scanning session links: empty session id")
	}
	h, ok := harnesses[s.Tool]
	if !ok {
		return 0, 0, fmt.Errorf("scanning session %q links: tool %q: %w", s.ID, s.Tool, ErrUnsupportedTool)
	}
	if h.format == formatOpenCodeTree {
		return scanOpenCode(ctx, db, roots, s)
	}
	return scanFile(ctx, db, roots, s, h)
}

// scanFile is Scan for a harness whose session is one transcript file.
func scanFile(ctx context.Context, db *sql.DB, roots []Root, s Session, h harness) (newLinks, newErrors int, err error) {
	f, contained, err := openTranscript(roots, s.Tool, s.TranscriptPath)
	if err != nil {
		if errors.Is(err, errMissing) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("opening transcript of session %q: %w", s.ID, err)
	}
	defer f.Close()
	if afterOpen != nil {
		afterOpen()
	}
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
	reset := had // the cursor no longer describes the file
	if had && sameFile(prev, cur, f) {
		from, reset = prev.offset, false
	}
	res := newResult()
	switch h.format {
	case formatDocument:
		if had && from > 0 && prev.size == cur.size && prev.mtimeNS == cur.mtimeNS {
			if !contained() {
				return 0, 0, fmt.Errorf("transcript of session %q: %w", s.ID, ErrOutsideRoots)
			}
			return 0, 0, touchCursor(db, s.ID, now().UTC()) // unchanged
		}
		if err := scanDocument(ctx, f, res); err != nil {
			return 0, 0, fmt.Errorf("scanning transcript of session %q: %w", s.ID, err)
		}
		cur.offset = cur.size
	default:
		if had && from == cur.size {
			if !contained() {
				return 0, 0, fmt.Errorf("transcript of session %q: %w", s.ID, ErrOutsideRoots)
			}
			return 0, 0, touchCursor(db, s.ID, now().UTC()) // nothing appended
		}
		end, err := scanJSONL(ctx, f, from, h.errors, res)
		if err != nil {
			return 0, 0, fmt.Errorf("scanning transcript of session %q: %w", s.ID, err)
		}
		cur.offset = end
	}
	if beforeCommit != nil {
		beforeCommit()
	}
	if !contained() {
		// Moved out of the roots while it was read: keep nothing from it.
		return 0, 0, fmt.Errorf("transcript of session %q: %w", s.ID, ErrOutsideRoots)
	}
	mode := addErrors
	switch {
	case h.format == formatDocument:
		mode = replaceErrors
	case reset:
		mode = maxErrors
	}
	return commit(db, s.ID, res, prevOrNil(prev, had), cur, mode, now().UTC())
}

func prevOrNil(prev cursor, had bool) *cursor {
	if !had {
		return nil
	}
	return &prev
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
// one message at a time; other fields are skipped token by token, never
// held whole. Its counts replace the stored totals, so anything short of
// exactly one complete document (no messages array, one cut off while
// Gemini rewrites the file, or data after it) is an error and nothing is
// written. Errors never quote the document.
func scanDocument(ctx context.Context, f *os.File, res *result) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dec := json.NewDecoder(bufio.NewReaderSize(f, readBufBytes))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return docError(err, "not a JSON object")
	}
	sawMessages := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return docError(err, "")
		}
		if key != "messages" {
			if err := skipValue(dec); err != nil {
				return docError(err, "")
			}
			continue
		}
		if sawMessages {
			return errors.New("duplicate messages field")
		}
		sawMessages = true
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return docError(err, "messages is not an array")
		}
		for dec.More() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return docError(err, "")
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
			return docError(err, "messages array is incomplete")
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return docError(err, "document is incomplete")
	}
	if !sawMessages {
		return errors.New("no messages array")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the document")
	}
	return nil
}

// skipValue consumes the next JSON value one token at a time.
func skipValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

// docError describes a failed document read without quoting it: a JSON
// syntax error is reported by byte offset only (its message can echo a
// character of the document). A nil err means the token was valid but not
// the expected one, described by want.
func docError(err error, want string) error {
	var syn *json.SyntaxError
	switch {
	case err == nil:
		return errors.New(want)
	case errors.As(err, &syn):
		return fmt.Errorf("malformed JSON at byte %d", syn.Offset)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("document is incomplete")
	default:
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			return fmt.Errorf("unexpected JSON value at byte %d", ute.Offset)
		}
		return err // I/O errors carry no document bytes
	}
}
