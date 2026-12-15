package tmux

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// Pane frame reuse across one-shot status passes.
//
// Every `list --json` / `status --json` is a fresh process, so it used to
// capture every live pane again even when nothing in it had changed since the
// previous listing a few seconds earlier. tmux answers the commands of one
// batched client one at a time and each command costs time proportional to
// the size of the server (it looks up a "current" pane and session among all of
// them before running), so on a 500-pane server the captures were the largest
// part of a listing (about 45 ms of 110).
//
// A frame can be reused when tmux proves the pane has not changed since it was
// captured. tmux stamps a window's activity time on every byte of pane output
// (input_parse_buffer -> window_update_activity). The capture sequence prints,
// in the same atomic command sequence as the capture, the identity of the
// captured pane: server pid and start time, pane id and pid, size, dead flag
// and that activity time (paneFrameKeyFormat). A later pass lists the same
// fields for every active pane with one list-panes client and reuses the frame
// only when every field is identical and the activity second is before the
// second the capture started in, so no output can have arrived after it.
// Anything else (a resize to another size, new process, respawned or dead
// pane, another window selected, a new server, any output at all) captures
// as before. A screen change with no pane output at all (`send-keys -R`, a
// resize away and back that the program does not redraw) is not visible in
// the key; paneFrameCacheMaxAge bounds how long such a frame can be reused.
//
// The frames are pane contents, so they are kept only in the per-user runtime
// directory ($XDG_RUNTIME_DIR, a tmpfs owned by the user with mode 0700 that
// is removed at logout), in a 0700 subdirectory, one 0600 file per tmux socket.
// Without a usable runtime directory nothing is stored or reused. The file of
// a socket whose server is gone is removed.

const (
	// paneFrameCacheMaxAge bounds how long a stored frame may be reused even
	// when its pane looks unchanged (a changed screen without output, such as
	// `send-keys -R`, is not visible in the key).
	paneFrameCacheMaxAge = 10 * time.Minute
	// paneFrameCacheVersion changes whenever the key or the stored frame
	// format changes; a file of another version is ignored.
	paneFrameCacheVersion = 1
	// paneFrameCacheMaxBytes bounds the file a pass will read.
	paneFrameCacheMaxBytes = 64 << 20
)

// paneFrameKeyFormat is the identity of the pane a `-t <session>` command
// resolves to, printed after each capture of a batch and by the pane listing.
// All fields are integers, ids or a size; none can contain tmuxFieldSep.
var paneFrameKeyFormat = tmuxFmt("#{pid}", "#{start_time}", "#{pane_id}", "#{pane_pid}",
	"#{pane_width}x#{pane_height}", "#{pane_dead}", "#{window_activity}")

// paneFrameKeyFields is the field count of paneFrameKeyFormat.
const paneFrameKeyFields = 7

// paneFramesReused counts frames a pass took from the cache instead of
// capturing (PaneFramesReused).
var paneFramesReused atomic.Int64

// PaneFramesReused is the running count of pane frames served from the frame
// cache instead of a capture.
func PaneFramesReused() int64 { return paneFramesReused.Load() }

// paneFrameCacheDir returns the directory frames are kept in, or "" when
// frames must not be stored. A package var so tests can point it elsewhere.
var paneFrameCacheDir = defaultPaneFrameCacheDir

func defaultPaneFrameCacheDir() string {
	// A test binary never keeps frames: XDG_RUNTIME_DIR is not part of the
	// test HOME isolation, and a stored frame would make tmux call counts
	// depend on an earlier test.
	if testing.Testing() {
		return ""
	}
	return paneFrameDirUnder(os.Getenv("XDG_RUNTIME_DIR"))
}

// paneFrameDirUnder is the frame directory below the runtime dir rt, or ""
// when rt is not this user's alone. rt must be an absolute directory (a
// symlink to one is fine) owned by the user with no group or other access:
// then nobody else can reach anything below it. agent-deck below rt must be a
// real directory owned by the user; its mode does not matter (identity
// injection creates it with the umask mode). The leaf is checked by
// privateDir.
func paneFrameDirUnder(rt string) string {
	if rt == "" || !filepath.IsAbs(rt) {
		return ""
	}
	if fi, err := os.Stat(rt); err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 || !ownedByMe(fi) {
		return ""
	}
	parent := filepath.Join(rt, "agent-deck")
	if err := os.Mkdir(parent, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return ""
	}
	if fi, err := os.Lstat(parent); err != nil || !fi.IsDir() || !ownedByMe(fi) {
		return ""
	}
	return filepath.Join(parent, paneFrameLeaf())
}

// paneFrameLeaf is the frame directory's name: pane-frames, or with
// AGENT_DECK_HOME set pane-frames-home-<home digest>. The runtime dir is
// per user, not per deck, and two decks can capture panes on sockets of the
// same name; scoping the directory keeps each deck's stored pane contents
// to itself.
func paneFrameLeaf() string {
	if home, ok := agentpaths.HomeOverride(); ok {
		return "pane-frames-home-" + agentpaths.HomeDigest(home)
	}
	return "pane-frames"
}

// paneListRun runs the pane listing client. A package var for tests.
var paneListRun = func(ctx context.Context, socketName string, args []string) ([]byte, error) {
	return commandOutput(tmuxExecContext(ctx, socketName, args...))
}

type paneFrameEntry struct {
	Key        string
	CapturedAt int64 // unix nanoseconds, taken before the capturing client started
	Frame      string
}

type paneFrameFile struct {
	Version int
	Entries map[string]paneFrameEntry // by tmux session name
}

// paneFrameStore is one socket's stored frames for one pass.
type paneFrameStore struct {
	path    string
	entries map[string]paneFrameEntry
	live    map[string]string // session name -> current key of its active pane

	mu    sync.Mutex // record runs on the chunk workers (primeSocketChunks)
	dirty bool
}

// openPaneFrameStore loads socket's stored frames and takes the current key
// of every active pane from the listing PrefetchPaneFrameKeys started. It
// returns nil (no reuse, nothing stored) when there is no usable private
// directory or no fresh, successful prefetched listing. It never starts a
// tmux client of its own: on a server too slow to answer the listing, the
// batched capture's probe stays the only client of the pass (#3089).
func openPaneFrameStore(socket string) *paneFrameStore {
	dir := paneFrameCacheDir()
	if dir == "" || !privateDir(dir) {
		return nil
	}
	live, ok := takePrefetchedPaneKeys(socket)
	if !ok {
		return nil
	}
	sum := sha256.Sum256([]byte(socket))
	st := &paneFrameStore{
		path:    filepath.Join(dir, hex.EncodeToString(sum[:8])+".frames"),
		entries: map[string]paneFrameEntry{},
		live:    live,
	}
	if data, err := readPrivateFile(st.path); err == nil {
		var f paneFrameFile
		if gob.NewDecoder(bytes.NewReader(data)).Decode(&f) == nil && f.Version == paneFrameCacheVersion && f.Entries != nil {
			st.entries = f.Entries
		}
	}
	return st
}

// listActivePaneKeys returns the paneFrameKeyFormat of the active pane of the
// active window of every session on socket: the pane `capture-pane -t
// <session>` captures.
func listActivePaneKeys(socket string) (map[string]string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxPollTimeout)
	defer cancel()
	out, err := paneListRun(ctx, socket, []string{"list-panes", "-a", "-F",
		tmuxFmt("#{window_active}#{pane_active}", paneFrameKeyFormat, "#{session_name}")})
	if err != nil {
		return nil, false
	}
	live := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.SplitN(line, tmuxFieldSep, paneFrameKeyFields+2)
		if len(parts) != paneFrameKeyFields+2 || parts[0] != "11" || parts[len(parts)-1] == "" {
			continue
		}
		live[parts[len(parts)-1]] = strings.Join(parts[1:paneFrameKeyFields+1], tmuxFieldSep)
	}
	return live, true
}

// reuse returns name's stored frame when its pane is provably unchanged since
// it was captured.
func (st *paneFrameStore) reuse(name string, now time.Time) (string, bool) {
	if st == nil {
		return "", false
	}
	key, ok := st.live[name]
	if !ok {
		return "", false
	}
	e, ok := st.entries[name]
	if !ok || e.Key != key {
		return "", false
	}
	captured := time.Unix(0, e.CapturedAt)
	if now.Before(captured) || now.Sub(captured) > paneFrameCacheMaxAge {
		return "", false
	}
	activity, ok := paneFrameKeyActivity(key)
	if !ok || activity >= captured.Unix() {
		return "", false
	}
	return e.Frame, true
}

// record stores a frame a batch captured, with the key printed after it.
func (st *paneFrameStore) record(name, key, frame string, capturedAt time.Time) {
	if st == nil || name == "" {
		return
	}
	if _, ok := paneFrameKeyActivity(key); !ok {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.entries[name] = paneFrameEntry{Key: key, CapturedAt: capturedAt.UnixNano(), Frame: frame}
	st.dirty = true
}

// save writes the frames back when the pass captured any, dropping those of
// sessions the listing no longer shows. Concurrent passes race benignly: the
// last rename wins and every entry is checked against its key before reuse.
func (st *paneFrameStore) save() {
	if st == nil {
		return
	}
	// Frames of sessions that are gone are dropped even when nothing was
	// captured, so a killed session's last screen does not linger.
	for name := range st.entries {
		if _, ok := st.live[name]; !ok {
			delete(st.entries, name)
			st.dirty = true
		}
	}
	if !st.dirty {
		return
	}
	dir := filepath.Dir(st.path)
	sweepPaneFrameTemps(dir, time.Now())
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(paneFrameFile{Version: paneFrameCacheVersion, Entries: st.entries}) != nil {
		return
	}
	if buf.Len() > paneFrameCacheMaxBytes {
		// Larger than a pass will read back: keep nothing rather than a
		// file that is rewritten every pass and never used.
		_ = os.Remove(st.path)
		return
	}
	tmp, err := os.CreateTemp(dir, ".frames-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(buf.Bytes())
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(name, st.path) != nil {
		_ = os.Remove(name)
	}
}

// paneFrameKeyActivity is the window activity second of a key.
func paneFrameKeyActivity(key string) (int64, bool) {
	parts := strings.Split(key, tmuxFieldSep)
	if len(parts) != paneFrameKeyFields {
		return 0, false
	}
	v, err := strconv.ParseInt(parts[paneFrameKeyFields-1], 10, 64)
	return v, err == nil && v > 0
}

// privateDir makes dir (mode 0700) if needed and reports whether it is a real
// directory owned by this user that no one else can read or write.
func privateDir(dir string) bool {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return false
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return false
	}
	return ownedByMe(fi)
}

// readPrivateFile reads path only when it is a regular file owned by this
// user, unreadable to others, and not larger than paneFrameCacheMaxBytes.
func readPrivateFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || !ownedByMe(fi) || fi.Size() > paneFrameCacheMaxBytes {
		return nil, errNotPrivate
	}
	data := make([]byte, fi.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	return data, nil
}

var errNotPrivate = errors.New("pane frame cache file is not private")

// ownedByMe reports whether fi belongs to this process's user.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// paneKeysPrefetchMaxAge bounds how old a prefetched listing may be when a
// prime uses it; with an older one the prime does not reuse frames.
const paneKeysPrefetchMaxAge = 2 * time.Second

type paneKeysPrefetch struct {
	done chan struct{}
	live map[string]string
	ok   bool
	at   time.Time
}

var (
	paneKeysPrefetchMu sync.Mutex
	paneKeysPrefetched = map[string]*paneKeysPrefetch{}
)

// PrefetchPaneFrameKeys starts, for every socket of sessions, the pane
// listing PrimePaneCaptures needs to reuse stored frames, so it runs while
// the caller warms its other tmux caches instead of after them. It does
// nothing when frames are not stored or fewer than two sessions are given
// (PrimePaneCaptures would not batch them). The returned func waits for the
// listings; the caller must call it before it returns. A prime that does not
// come within paneKeysPrefetchMaxAge reuses nothing and lists nothing.
func PrefetchPaneFrameKeys(sessions []*Session) (wait func()) {
	wait = func() {}
	if len(sessions) < 2 {
		return wait
	}
	dir := paneFrameCacheDir()
	if dir == "" || !privateDir(dir) {
		return wait
	}
	var sockets []string
	seen := map[string]bool{}
	for _, s := range sessions {
		if s == nil || s.TmuxName() == "" {
			continue
		}
		socket := strings.TrimSpace(s.SocketName)
		if seen[socket] || hasSessionProvenGone(socket) {
			continue
		}
		seen[socket] = true
		sockets = append(sockets, socket)
	}
	var wg sync.WaitGroup
	paneKeysPrefetchMu.Lock()
	for _, socket := range sockets {
		if p := paneKeysPrefetched[socket]; p != nil && p.pendingOrFresh() {
			// A listing pass started this socket's listing alongside its
			// inventory client (session.PrefetchListInventory) and no prime
			// has taken it yet: a second one would only replace it.
			continue
		}
		p := &paneKeysPrefetch{done: make(chan struct{})}
		paneKeysPrefetched[socket] = p
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(p.done)
			p.live, p.ok = listActivePaneKeys(socket)
			p.at = time.Now()
		}()
	}
	paneKeysPrefetchMu.Unlock()
	return wg.Wait
}

// pendingOrFresh reports whether p is still listing or listed recently
// enough (half paneKeysPrefetchMaxAge) for a prime that follows to use it.
func (p *paneKeysPrefetch) pendingOrFresh() bool {
	select {
	case <-p.done:
		return time.Since(p.at) < paneKeysPrefetchMaxAge/2
	default:
		return true
	}
}

// takePrefetchedPaneKeys consumes socket's prefetched listing, waiting for it
// if it is still running.
func takePrefetchedPaneKeys(socket string) (map[string]string, bool) {
	paneKeysPrefetchMu.Lock()
	p := paneKeysPrefetched[socket]
	delete(paneKeysPrefetched, socket)
	paneKeysPrefetchMu.Unlock()
	if p == nil {
		return nil, false
	}
	<-p.done
	if !p.ok || time.Since(p.at) > paneKeysPrefetchMaxAge {
		return nil, false
	}
	return p.live, true
}

// paneFrameTempMaxAge is how old a leftover temp file of save (its process
// was killed between create and rename) must be before a later save removes
// it. A live save renames its temp file within milliseconds.
const paneFrameTempMaxAge = time.Minute

// sweepPaneFrameTemps removes leftover temp files of save in dir.
func sweepPaneFrameTemps(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".frames-") || !e.Type().IsRegular() {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > paneFrameTempMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// forgetPaneFrames removes the stored frames of socket, whose server is gone.
func forgetPaneFrames(socket string) {
	dir := paneFrameCacheDir()
	if dir == "" {
		return
	}
	sum := sha256.Sum256([]byte(socket))
	_ = os.Remove(filepath.Join(dir, hex.EncodeToString(sum[:8])+".frames"))
}
