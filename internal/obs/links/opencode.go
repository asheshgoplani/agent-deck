package links

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// OpenCode keeps a session as a tree of small JSON files in its storage
// dir (the read format of internal/recall/reader/opencode.go):
// session/<projectID>/<ses_id>.json, message/<ses_id>/<msg_id>.json and
// part/<msg_id>/<prt_id>.json. Session.TranscriptPath is the session file.
//
// The session file is resolved and opened under the containment rules of
// roots.go, inside the OpenCode root (the storage dir). The session id is
// its file name (session/<project>/<id>.json); a file whose "id" names
// another session is refused, so one session file cannot point the scan
// at another session's tree. The message and
// part files are then reached from the root's anchored directory fd one
// component at a time with openat(O_NOFOLLOW): a symlink anywhere below
// the root (in or out of it) is refused, and a FIFO or device is never
// opened. Nothing in the tree is written.
//
// Any change to the tree (a file added, removed, grown or touched) is a
// full reparse of that session, as recall does: the cursor stores a hash
// of every file's name, identity, size and mtime, links are added and the
// error counts are replaced by the tree's totals. A file above
// maxLineBytes or one that is not valid JSON is skipped. A tree whose
// files to read total above opencodeMaxTreeBytes, or with more than
// opencodeMaxTreeFiles entries, is not read (an error, before any file is
// read; the listing stops at the entry cap),
// and a file replaced between the listing and its read fails the pass,
// which the next pass repeats.
//
// Error kinds: a tool part with state.status "error" is a tool error; an
// assistant message's error object is classified by its name
// (ProviderAuthError is auth; APIError by its statusCode, else its
// message; UnknownError by its message). MessageAbortedError (the user
// stopped the turn) and MessageOutputLengthError are not counted.

// errNotOpenCodeSession: the transcript path is not session/<p>/<id>.json
// under the root.
var errNotOpenCodeSession = fmt.Errorf("not an OpenCode session file: %w", ErrOutsideRoots)

// errOpenCodeChanged: a file of the tree was replaced while it was read.
var errOpenCodeChanged = errors.New("the OpenCode session changed while it was read")

// opencodeMaxTreeBytes caps the bytes of one session's tree one pass reads
// (files the scan skips as too large do not count); opencodeMaxTreeFiles
// caps the directory entries one pass lists for a session. Variables for
// tests.
var (
	opencodeMaxTreeBytes int64 = 256 << 20
	opencodeMaxTreeFiles       = 100_000
)

// errOpenCodeTooMany: the session's tree has more entries than one pass
// lists.
var errOpenCodeTooMany = errors.New("the OpenCode session has too many files to scan")

// opencodeFile is one message or part file of the tree.
type opencodeFile struct {
	name          string
	dev, ino      uint64
	size, mtimeNS int64
	parts         []opencodeFile // a message's part files
}

// scanOpenCode is Scan for an OpenCode session (see the top of this file).
func scanOpenCode(ctx context.Context, db *sql.DB, roots []Root, s Session) (int, int, error) {
	realRoot, rel, err := resolveTranscript(roots, s.Tool, s.TranscriptPath)
	if err == nil {
		comps := strings.Split(rel, string(filepath.Separator))
		if len(comps) != 3 || comps[0] != "session" || filepath.Ext(comps[2]) != ".json" {
			err = errNotOpenCodeSession
		}
	}
	if err != nil {
		if errors.Is(err, errMissing) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("opening OpenCode session of session %q: %w", s.ID, err)
	}
	sessFile, contained, err := openUnder(realRoot, rel)
	if err != nil {
		if errors.Is(err, errMissing) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("opening OpenCode session of session %q: %w", s.ID, err)
	}
	defer sessFile.Close()
	if afterOpen != nil {
		afterOpen()
	}
	info, err := sessFile.Stat()
	if err != nil {
		return 0, 0, fmt.Errorf("reading OpenCode session info of session %q: %w", s.ID, pathless(err))
	}
	if info.Size() > maxLineBytes {
		return 0, 0, fmt.Errorf("OpenCode session file of session %q is too large", s.ID)
	}
	var sess struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(sessFile, maxLineBytes)).Decode(&sess); err != nil {
		return 0, 0, fmt.Errorf("reading OpenCode session of session %q: %w", s.ID, docError(err, "not a JSON object"))
	}
	native := strings.TrimSuffix(filepath.Base(rel), ".json")
	if !plainName(native) {
		return 0, 0, fmt.Errorf("OpenCode session of session %q has an unusable id", s.ID)
	}
	if sess.ID != "" && sess.ID != native {
		return 0, 0, fmt.Errorf("OpenCode session file of session %q names another session", s.ID)
	}

	rootFD, err := openDirAt(realRoot, ".")
	if err != nil {
		return 0, 0, fmt.Errorf("opening OpenCode storage of session %q: %w", s.ID, err)
	}
	root := os.NewFile(uintptr(rootFD), "transcript dir")
	defer root.Close()
	msgs, msgDir, partRoot, err := opencodeTree(root, native)
	if msgDir != nil {
		defer msgDir.Close()
	}
	if partRoot != nil {
		defer partRoot.Close()
	}
	if err != nil {
		return 0, 0, fmt.Errorf("listing OpenCode session of session %q: %w", s.ID, err)
	}

	dev, ino := fileIdentity(info)
	total, newest, fp := opencodeFingerprint(info.Size(), info.ModTime().UnixNano(), dev, ino, msgs)
	if total > opencodeMaxTreeBytes {
		return 0, 0, fmt.Errorf("OpenCode session of session %q is too large to scan", s.ID)
	}
	prev, had, err := loadCursor(db, s.ID)
	if err != nil {
		return 0, 0, err
	}
	if had && prev.path == s.TranscriptPath && prev.dev == dev && prev.ino == ino && prev.headHash == fp {
		if !contained() {
			return 0, 0, fmt.Errorf("OpenCode session of session %q: %w", s.ID, ErrOutsideRoots)
		}
		return 0, 0, touchCursor(db, s.ID, now().UTC()) // unchanged
	}

	res := newResult()
	if err := readOpenCodeTree(ctx, msgDir, partRoot, msgs, res); err != nil {
		return 0, 0, fmt.Errorf("reading OpenCode session of session %q: %w", s.ID, err)
	}
	if beforeCommit != nil {
		beforeCommit()
	}
	if !contained() {
		return 0, 0, fmt.Errorf("OpenCode session of session %q: %w", s.ID, ErrOutsideRoots)
	}
	cur := cursor{path: s.TranscriptPath, offset: total, dev: dev, ino: ino, size: total, mtimeNS: newest, headHash: fp}
	return commit(db, s.ID, res, prevOrNil(prev, had), cur, replaceErrors, now().UTC())
}

// opencodeTree lists the message files of session native and each one's
// part files, without opening any of them. It returns the open message
// dir and part root (nil when missing; the caller closes them). A symlink
// where a directory or file of the tree should be is ErrOutsideRoots.
func opencodeTree(root *os.File, native string) ([]opencodeFile, *os.File, *os.File, error) {
	msgRoot, err := childDir(root, "message")
	if errors.Is(err, errMissing) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	msgDir, err := childDir(msgRoot, native)
	_ = msgRoot.Close()
	if errors.Is(err, errMissing) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	left := opencodeMaxTreeFiles
	msgs, err := jsonEntries(msgDir, &left)
	if err != nil {
		return nil, msgDir, nil, err
	}
	partRoot, err := childDir(root, "part")
	if errors.Is(err, errMissing) {
		return msgs, msgDir, nil, nil
	}
	if err != nil {
		return nil, msgDir, nil, err
	}
	for i := range msgs {
		pd, err := childDir(partRoot, strings.TrimSuffix(msgs[i].name, ".json"))
		if errors.Is(err, errMissing) {
			continue
		}
		if err != nil {
			return nil, msgDir, partRoot, err
		}
		msgs[i].parts, err = jsonEntries(pd, &left)
		_ = pd.Close()
		if err != nil {
			return nil, msgDir, partRoot, err
		}
	}
	return msgs, msgDir, partRoot, nil
}

// childDir opens the directory name in dir (no symlink followed).
func childDir(dir *os.File, name string) (*os.File, error) {
	fd, err := openChildDir(int(dir.Fd()), name) //nolint:gosec // an fd fits an int
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "transcript dir"), nil
}

// jsonEntries lists the regular *.json files in dir, sorted by name, with
// their identity, size and mtime from fstatat (no symlink followed). A
// symlink is ErrOutsideRoots; a directory, FIFO or device is skipped. It
// reads at most *left+1 entries and takes what it read from *left; more
// than *left is errOpenCodeTooMany.
func jsonEntries(dir *os.File, left *int) ([]opencodeFile, error) {
	names, err := dir.Readdirnames(*left + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, pathless(err)
	}
	if len(names) > *left {
		return nil, errOpenCodeTooMany
	}
	*left -= len(names)
	sort.Strings(names)
	var out []opencodeFile
	for _, name := range names {
		if filepath.Ext(name) != ".json" || !plainName(name) {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil { //nolint:gosec // an fd fits an int
			if errors.Is(err, unix.ENOENT) {
				continue // removed since the listing
			}
			return nil, fmt.Errorf("reading OpenCode file info: %w", err)
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
		case unix.S_IFLNK:
			return nil, ErrOutsideRoots
		default:
			continue
		}
		out = append(out, opencodeFile{name: name, dev: uint64(st.Dev), ino: st.Ino, size: st.Size, //nolint:unconvert,gosec // Dev is int32 on darwin
			mtimeNS: st.Mtim.Nano()})
	}
	return out, nil
}

// opencodeFingerprint returns the byte total of the files the scan reads
// (those up to maxLineBytes), the newest mtime and a hash of every file's
// name, identity, size and mtime.
func opencodeFingerprint(size, mtime int64, dev, ino uint64, msgs []opencodeFile) (int64, int64, uint64) {
	h := fnv.New64a()
	var b [8]byte
	put := func(v uint64) {
		binary.LittleEndian.PutUint64(b[:], v)
		_, _ = h.Write(b[:])
	}
	total, newest := size, mtime
	add := func(f opencodeFile, kind byte) {
		_, _ = h.Write([]byte{kind})
		_, _ = h.Write([]byte(f.name))
		put(f.dev)
		put(f.ino)
		put(uint64(f.size))    //nolint:gosec // opaque bits
		put(uint64(f.mtimeNS)) //nolint:gosec // opaque bits
		if f.size <= maxLineBytes {
			total += f.size
		}
		newest = max(newest, f.mtimeNS)
	}
	add(opencodeFile{name: "session", dev: dev, ino: ino, size: size, mtimeNS: mtime}, 's')
	for _, m := range msgs {
		add(m, 'm')
		for _, p := range m.parts {
			add(p, 'p')
		}
	}
	return total, newest, h.Sum64()
}

// opencodeMessage is the part of a message file the scan reads.
type opencodeMessage struct {
	Role string `json:"role"`
	Time struct {
		Created int64 `json:"created"`
	} `json:"time"`
	Error *struct {
		Name string `json:"name"`
		Data struct {
			Message    string `json:"message"`
			StatusCode int    `json:"statusCode"`
		} `json:"data"`
	} `json:"error"`
}

// opencodePart is the part of a part file the scan reads.
type opencodePart struct {
	Type  string `json:"type"`
	State struct {
		Status string `json:"status"`
		Time   struct {
			End int64 `json:"end"`
		} `json:"time"`
	} `json:"state"`
}

// readOpenCodeTree reads every listed message and part file into res.
func readOpenCodeTree(ctx context.Context, msgDir, partRoot *os.File, msgs []opencodeFile, res *result) error {
	for _, m := range msgs {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := readChildJSON(msgDir, m)
		if err != nil {
			return err
		}
		var at time.Time
		if raw != nil {
			var msg opencodeMessage
			if json.Unmarshal(raw, &msg) == nil {
				at = unixMilli(msg.Time.Created)
				if msg.Role == "assistant" && msg.Error != nil {
					if kind := opencodeErrorKind(msg.Error.Name, msg.Error.Data.StatusCode, msg.Error.Data.Message); kind != "" {
						res.addError(errorEvent{kind: kind, at: at})
					}
				}
			}
			for _, l := range extractLinks(raw) {
				res.addLink(l, at)
			}
		}
		if len(m.parts) == 0 || partRoot == nil {
			continue
		}
		pd, err := childDir(partRoot, strings.TrimSuffix(m.name, ".json"))
		if errors.Is(err, errMissing) {
			continue
		}
		if err != nil {
			return err
		}
		for _, p := range m.parts {
			raw, err := readChildJSON(pd, p)
			if err != nil {
				_ = pd.Close()
				return err
			}
			if raw == nil {
				continue
			}
			for _, l := range extractLinks(raw) {
				res.addLink(l, at)
			}
			var part opencodePart
			if json.Unmarshal(raw, &part) == nil && part.Type == "tool" && part.State.Status == "error" {
				when := at
				if t := unixMilli(part.State.Time.End); !t.IsZero() {
					when = t
				}
				res.addError(errorEvent{kind: ErrTool, at: when})
			}
		}
		_ = pd.Close()
	}
	return nil
}

// readChildJSON reads one listed file of dir whole. A file gone since the
// listing or above maxLineBytes is nil (skipped); a symlink is refused
// (ErrOutsideRoots), and a file that is not the one listed (another
// device or inode) fails with errOpenCodeChanged.
func readChildJSON(dir *os.File, f opencodeFile) ([]byte, error) {
	if f.size > maxLineBytes {
		return nil, nil
	}
	file, err := openChildFile(int(dir.Fd()), f.name) //nolint:gosec // an fd fits an int
	if errors.Is(err, errMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, pathless(err)
	}
	if dev, ino := fileIdentity(info); dev != f.dev || ino != f.ino {
		return nil, errOpenCodeChanged
	}
	data, err := io.ReadAll(io.LimitReader(file, maxLineBytes+1))
	if err != nil {
		return nil, pathless(err)
	}
	if len(data) > maxLineBytes {
		return nil, nil
	}
	return data, nil
}

// opencodeErrorKind classifies an assistant message's error object; ""
// for one that is not an error the session hit (an abort, a length stop).
func opencodeErrorKind(name string, status int, message string) ErrorKind {
	switch name {
	case "ProviderAuthError":
		return ErrAuth
	case "APIError":
		if kind := classifyStatus(status); kind != "" {
			return kind
		}
		return classifyText(message, ErrAPI)
	case "UnknownError":
		return classifyText(message, ErrAPI)
	}
	return ""
}

// unixMilli converts OpenCode's unix milliseconds, zero for none.
func unixMilli(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// pathless drops the path an *fs.PathError or *os.LinkError carries, so
// an error never names a file.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}
