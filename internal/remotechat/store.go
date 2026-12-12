// Package remotechat is the local side of Chat mode for remote sessions
// (#3404): per remote/profile/session drafts, an outbox of message intents
// that survives restarts, and a cache of the remote's conversation rows.
// It makes no remote calls; the sync engine reads and writes it.
//
// Layout, under the local profile directory:
//
//	remotechat/<remote>/<remote profile>/<session id>/
//	  .lock          flock taken by every write
//	  draft.txt      the composer text not sent yet
//	  outbox/<id>.json one intent per message (see Intent)
//	  cache.jsonl    the `recall` cursor, then the cached rows, one per line
//
// Directories are 0700 and files 0600: a chat holds conversation text.
// A symlink or a non-regular file (a FIFO) anywhere below remotechat/ is
// refused: Open checks every directory, each write re-checks the chain
// under the lock, and files are opened without following a link. The tree
// is private to the user, so these checks guard against mistakes and
// leftovers, not against another account.
package remotechat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// DirName is the store's directory under the local profile directory.
const DirName = "remotechat"

// maxFileBytes bounds every file the store reads, so a corrupt or planted
// file cannot make a reader allocate without limit.
const maxFileBytes = 64 << 20

// maxDraftBytes bounds a draft and an intent's text.
const maxDraftBytes = 1 << 20

// Key names one chat: a session on a remote, under the remote's profile.
type Key struct {
	Remote  string
	Profile string
	Session string
}

// componentRE is what each Key part may look like. It keeps every part a
// single plain path element that cannot read as an option.
var componentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Validate refuses a Key part that is empty, too long, a dot path or not a
// plain name.
func (k Key) Validate() error {
	for _, p := range []struct{ name, v string }{{"remote", k.Remote}, {"profile", k.Profile}, {"session", k.Session}} {
		if !componentRE.MatchString(p.v) || p.v == "." || p.v == ".." {
			return fmt.Errorf("remotechat: invalid %s name %q", p.name, p.v)
		}
	}
	return nil
}

// Store is one chat's directory. Its methods are safe for concurrent use by
// several processes: each write holds the chat's flock.
type Store struct {
	key  Key
	root string // profileDir: the chain below it is checked on each write
	dir  string
	now  func() time.Time
	rows int // MaxRows; 0 means DefaultMaxRows

	// memo is the last decoded cache file, reused by Cache while the
	// file is the same (same file, size and modification time).
	memoMu sync.Mutex
	memo   *cacheMemo
}

type cacheMemo struct {
	fi      os.FileInfo
	rows    []json.RawMessage
	cursor  string
	updated time.Time
}

// Option changes how Open sets up a Store.
type Option func(*Store)

// WithClock sets the store's clock (tests).
func WithClock(now func() time.Time) Option { return func(s *Store) { s.now = now } }

// WithMaxRows sets how many rows the cache keeps (oldest dropped first).
func WithMaxRows(n int) Option { return func(s *Store) { s.rows = n } }

// Open opens, creating when needed, the chat k under profileDir, the
// already resolved local profile directory (session.GetProfileDir of the
// effective profile).
func Open(profileDir string, k Key, opts ...Option) (*Store, error) {
	if err := k.Validate(); err != nil {
		return nil, err
	}
	if profileDir == "" {
		return nil, errors.New("remotechat: empty profile directory")
	}
	dir := profileDir
	for _, part := range []string{DirName, k.Remote, k.Profile, k.Session, "outbox"} {
		dir = filepath.Join(dir, part)
		if err := ensurePrivateDir(dir); err != nil {
			return nil, err
		}
	}
	s := &Store{key: k, root: profileDir, dir: filepath.Dir(dir), now: time.Now}
	for _, o := range opts {
		o(s)
	}
	return s, nil
}

// Key is the chat this store holds.
func (s *Store) Key() Key { return s.key }

// Dir is the chat's directory.
func (s *Store) Dir() string { return s.dir }

// ensurePrivateDir creates dir with mode 0700, or checks that an existing
// one is a real directory (not a symlink) and narrows it to 0700.
func ensurePrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
			return fmt.Errorf("remotechat: create %s: %w", dir, err)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return fmt.Errorf("remotechat: inspect %s: %w", dir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("remotechat: %s is not a plain directory", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		// Through a descriptor opened without following a link, so a link
		// that replaced dir after the Lstat is never chmod'ed.
		f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return fmt.Errorf("remotechat: open %s: %w", dir, err)
		}
		defer f.Close()
		if err := f.Chmod(0o700); err != nil {
			return fmt.Errorf("remotechat: narrow %s to 0700: %w", dir, err)
		}
	}
	return nil
}

// checkTree verifies that every directory from remotechat/ down to the
// chat's outbox is still a plain directory, not a symlink that replaced it
// after Open.
func (s *Store) checkTree() error {
	dir := s.root
	for _, part := range []string{DirName, s.key.Remote, s.key.Profile, s.key.Session, "outbox"} {
		dir = filepath.Join(dir, part)
		fi, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("remotechat: inspect %s: %w", dir, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("remotechat: %s is not a plain directory", dir)
		}
	}
	return nil
}

// lock takes the chat's exclusive flock. Every write and every
// read-modify-write holds it, so two TUIs never interleave.
func (s *Store) lock() (func(), error) {
	// Checked before the lock file is created and again once the lock is
	// held, so neither the lock nor a write lands in a swapped directory.
	if err := s.checkTree(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("remotechat: open the chat lock: %w", err)
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("remotechat: the chat lock is not a regular file")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("remotechat: lock the chat: %w", err)
	}
	unlock := func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	if err := s.checkTree(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// readFile reads a regular store file without following a symlink, bounded
// by maxFileBytes. A missing file is (nil, nil). O_NONBLOCK keeps the open
// of a FIFO from waiting for a writer; the file is then refused.
func readFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("remotechat: open %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("remotechat: %s is not a regular file: %w", filepath.Base(path), errCorrupt)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("remotechat: read %s: %w", filepath.Base(path), err)
	}
	if len(b) > maxFileBytes {
		return nil, fmt.Errorf("remotechat: %s is larger than %d bytes: %w", filepath.Base(path), maxFileBytes, errCorrupt)
	}
	return b, nil
}

// writeFile replaces path atomically with mode 0600, never through a
// symlink.
func writeFile(path string, b []byte) error {
	if err := atomicfile.ReplacePrivate(path, b); err != nil {
		return fmt.Errorf("remotechat: write %s: %w", filepath.Base(path), err)
	}
	return nil
}

// removeFile removes path; a missing file is not an error.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remotechat: remove %s: %w", filepath.Base(path), err)
	}
	return nil
}

// Draft returns the saved composer text ("" when there is none).
func (s *Store) Draft() (string, error) {
	if err := s.checkTree(); err != nil {
		return "", err
	}
	b, err := readFile(filepath.Join(s.dir, "draft.txt"))
	return string(b), err
}

// SaveDraft saves the composer text; an empty text removes the draft.
func (s *Store) SaveDraft(text string) error {
	if len(text) > maxDraftBytes {
		return fmt.Errorf("remotechat: draft is larger than %d bytes", maxDraftBytes)
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(s.dir, "draft.txt")
	if text == "" {
		return removeFile(path)
	}
	return writeFile(path, []byte(text))
}

// errCorrupt marks a store file that will never read back: not a regular
// file, too large, or not parseable. Unlike an I/O error it does not pass.
var errCorrupt = errors.New("corrupt")

// cutText bounds s to max bytes without splitting a rune.
func cutText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// maxRemoteText bounds each text field the outbox mirrors from the remote
// (reason, verdict), so an intent file stays small and readable.
const maxRemoteText = 4 << 10

// maxRowBytes bounds one cached row; a larger row keeps its id, kind and
// ts but loses its body (truncated: true).
const maxRowBytes = 1 << 20
