// Package voicestate reads the voice daemon's state file so the TUI can mark
// the session row that holds the voice mic.
//
// The voice daemon (claude-code-voice, on the owner's Mac) writes
// ~/.claude/voice/current.json atomically (tmp + rename) on every change and
// at least every heartbeatMs; schema "claude-code-voice.state/v1", documented
// in that repo's docs/STATE-CONTRACT.md. On a box the mic talks to, the daemon
// may push a smaller copy, ~/.claude/voice/mirror.json (schema
// "claude-code-voice.mirror/v1", no heard/spoken text, "from" = the Mac's
// hostname).
//
// Everything here fails open: a missing, unreadable, malformed or stale file
// means "no voice", never an error the caller has to handle.
package voicestate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Source names the file a State came from.
const (
	SourceCurrent = "current.json"
	SourceMirror  = "mirror.json"
)

const (
	schemaStatePrefix  = "claude-code-voice.state/"
	schemaMirrorPrefix = "claude-code-voice.mirror/"

	// fallbackWindow is the stale window for a mirror.json that carries no
	// heartbeatMs (the design's original 45 s rule).
	fallbackWindow = 45 * time.Second
	// maxFileSize caps the read: the state file is a few KB.
	maxFileSize = 1 << 20
)

// Tone is how a badge is drawn.
type Tone int

const (
	// ToneNormal is the plain badge.
	ToneNormal Tone = iota
	// ToneDim: muted, resting, mic released, on a call or in a meeting.
	ToneDim
	// ToneWarn: an engine is falling back (yellow).
	ToneWarn
)

// Target is the session the mic talks to.
type Target struct {
	Title     string `json:"title"`
	SessionID string `json:"sessionId"`
	Profile   string `json:"profile"`
	Remote    string `json:"remote"` // box name for a remote target; "" (null) for local
	Pane      string `json:"pane"`
}

// Daemon is the running voice daemon.
type Daemon struct {
	PID int `json:"pid"`
}

// State is the part of current.json / mirror.json the TUI uses. JSON names
// are runtime.ts contractState()'s; null strings decode to "".
type State struct {
	Schema       string  `json:"schema"`
	On           bool    `json:"on"`
	Mode         string  `json:"mode"`
	Phase        string  `json:"phase"`
	PhaseSince   int64   `json:"phaseSince"`
	WakePhrase   *string `json:"wakePhrase"`
	HeartbeatMs  int64   `json:"heartbeatMs"`
	Muted        bool    `json:"muted"`
	Hibernating  bool    `json:"hibernating"`
	MicReleased  bool    `json:"micReleased"`
	FallingBack  bool    `json:"fallingBack"`
	Doing        string  `json:"doing"`
	TTS          string  `json:"tts"`
	STT          string  `json:"stt"`
	TTSEffective string  `json:"ttsEffective"`
	STTEffective string  `json:"sttEffective"`
	Target       Target  `json:"target"`
	// Switching is the session the mic is moving to during a spoken switch
	// (daemon contract v1.3, written before its first ssh call); Target
	// stays the old session until the switch is done. A hint only: never
	// draw the new session as holding the mic from it. nil = absent.
	Switching *Target `json:"switching"`
	Daemon    Daemon  `json:"daemon"`
	From      string  `json:"from"`
	UpdatedAt int64   `json:"updatedAt"`
	// ClientSource is which client holds the mic (mac, glasses, phone),
	// when the daemon says so (plan 2.3: an added field, may be absent).
	ClientSource string `json:"source"`
	// Relative marks a mirror.json written by `agent-deck voice relay`:
	// target.remote is already named from this host ("" = this host).
	Relative bool `json:"relative"`

	// Source is the file this state was read from (SourceCurrent or
	// SourceMirror). Not part of the file.
	Source string `json:"-"`
}

// DefaultDir is where the daemon writes: $CLAUDE_VOICE_STATE_DIR, else
// ~/.claude/voice. Empty when neither can be resolved.
func DefaultDir() string {
	if d := strings.TrimSpace(os.Getenv("CLAUDE_VOICE_STATE_DIR")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "voice")
}

// fileCache is what the reader remembers about one file between polls.
type fileCache struct {
	present   bool
	mtime     time.Time
	size      int64
	ino       uint64 // tmp + rename gives every write a new inode
	raw       []byte
	changedAt time.Time // reader's clock: when it first saw this content
	state     *State    // nil when unparseable
}

// Reader polls the voice state files. It stats them on every Poll and
// reads one only when its mtime or size changed. Not safe for concurrent
// use; the TUI calls it from its Update loop.
type Reader struct {
	Dir string
	// Now is the reader's clock (default time.Now).
	Now func() time.Time
	// PIDAlive reports whether a pid runs on this machine (default kill -0).
	PIDAlive func(int) bool

	current fileCache
	mirror  fileCache
}

// NewReader returns a reader for dir (see DefaultDir).
func NewReader(dir string) *Reader {
	return &Reader{Dir: dir, Now: time.Now, PIDAlive: pidAlive}
}

// Poll returns the live voice state, or nil when there is none: no file,
// "on": false, a dead daemon pid, or content older than the heartbeat
// window. A live current.json wins over mirror.json.
func (r *Reader) Poll() *State {
	if r == nil || r.Dir == "" {
		return nil
	}
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	r.refresh(&r.current, filepath.Join(r.Dir, SourceCurrent), now)
	if s := r.liveCurrent(now); s != nil {
		return s
	}
	r.refresh(&r.mirror, filepath.Join(r.Dir, SourceMirror), now)
	return r.liveMirror(now)
}

// refresh stats path and re-reads it only when the stat changed.
func (r *Reader) refresh(c *fileCache, path string, now time.Time) {
	fi, err := os.Lstat(path)
	if err != nil || !acceptable(fi) {
		*c = fileCache{}
		return
	}
	// An identical stat (mtime, size, inode) does not prove identical
	// content: a same-size rewrite inside one coarse mtime tick (a switch to
	// a session whose title has the same length) can match all three, even
	// across tmp + rename when the filesystem hands the freed inode back. So
	// a file written within freshReread is re-read and compared byte for
	// byte (it is a few KB); a settled file costs one stat per poll.
	ino := statInode(fi)
	if c.present && fi.ModTime().Equal(c.mtime) && fi.Size() == c.size && ino == c.ino && now.Sub(fi.ModTime()) >= freshReread {
		return
	}
	fi, raw, err := readStateFile(path)
	if err != nil {
		*c = fileCache{}
		return
	}
	first := !c.present
	c.present, c.mtime, c.size = true, fi.ModTime(), fi.Size()
	c.ino = statInode(fi)
	if !first && bytes.Equal(raw, c.raw) {
		return // touched, not changed: the content's age keeps running
	}
	c.raw = raw
	c.changedAt = now
	if first && fi.ModTime().Before(now) {
		// Seen for the first time: it has been unchanged at least since its
		// mtime (the file is on this machine, so mtime is this clock).
		c.changedAt = fi.ModTime()
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		c.state = nil
		return
	}
	s.sanitize()
	c.state = &s
}

// maxLabelRunes caps a free-text field drawn on a row (wake phrase, engine
// name, host name): the file is the daemon's, but a row must stay one line.
const maxLabelRunes = 32

// sanitize drops control characters (newlines, ESC) from the free-text
// fields the TUI draws and caps their length, so a bad value can neither
// break the row onto two lines nor send escape sequences to the terminal.
func (s *State) sanitize() {
	if s.WakePhrase != nil {
		w := cleanLabel(*s.WakePhrase)
		s.WakePhrase = &w
	}
	s.TTS, s.STT = cleanLabel(s.TTS), cleanLabel(s.STT)
	s.TTSEffective, s.STTEffective = cleanLabel(s.TTSEffective), cleanLabel(s.STTEffective)
	s.From = cleanLabel(s.From)
	s.ClientSource = cleanLabel(s.ClientSource)
	// An unknown phase or older-daemon mode is drawn as-is (Words).
	s.Phase, s.Mode = cleanLabel(s.Phase), cleanLabel(s.Mode)
}

func cleanLabel(v string) string {
	var b strings.Builder
	n := 0
	for _, r := range v {
		if unicode.IsControl(r) || r == utf8.RuneError {
			continue
		}
		if n == maxLabelRunes {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// statInode is the inode of fi (0 when unknown).
func statInode(fi os.FileInfo) uint64 {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return uint64(st.Ino) //nolint:unconvert // Ino is uint32 on some platforms
}

// acceptable is a state file the reader may read: a regular file (not a
// symlink, FIFO or device), within the size cap, owned by this user. The
// daemon writes it with tmp + rename as the owner, so anything else is not
// its file.
func acceptable(fi os.FileInfo) bool {
	if !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// readStateFile reads path without following a symlink and without
// blocking: the file can be swapped between the Lstat and the open, and the
// TUI's Update loop must never hang on a FIFO or read a huge file. The
// checks are repeated on the open descriptor.
func readStateFile(path string) (os.FileInfo, []byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- fixed name under the voice state dir
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !acceptable(fi) {
		return nil, nil, errors.New("not a voice state file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > maxFileSize {
		return nil, nil, errors.New("voice state file over the size cap")
	}
	return fi, raw, nil
}

func (r *Reader) liveCurrent(now time.Time) *State {
	s := r.current.state
	if s == nil || !s.On || !strings.HasPrefix(s.Schema, schemaStatePrefix) {
		return nil
	}
	// current.json is written by the daemon on this machine, so its pid is
	// checkable here: a crash leaves "on": true behind with a dead pid.
	alive := r.PIDAlive
	if alive == nil {
		alive = pidAlive
	}
	if s.Daemon.PID > 0 && !alive(s.Daemon.PID) {
		return nil
	}
	switch {
	case s.HeartbeatMs > 0:
		if now.Sub(r.current.changedAt) > heartbeatWindow(s.HeartbeatMs) {
			return nil // a hung daemon: alive pid, no beats
		}
	case s.Daemon.PID <= 0:
		// Neither a heartbeat nor a pid to check: the plain 45 s rule.
		if now.Sub(r.current.changedAt) > fallbackWindow {
			return nil
		}
	}
	// An older daemon without heartbeatMs: the pid rule only.
	out := *s
	out.Source = SourceCurrent
	return &out
}

func (r *Reader) liveMirror(now time.Time) *State {
	s := r.mirror.state
	if s == nil || !s.On || !strings.HasPrefix(s.Schema, schemaMirrorPrefix) {
		return nil
	}
	// No pid to check (the daemon is on the Mac): stale by the file's own
	// mtime, which the box stamps with its own clock.
	window := fallbackWindow
	switch {
	case s.Relative:
		window = RelayMirrorWindow
	case s.HeartbeatMs > 0:
		window = heartbeatWindow(s.HeartbeatMs)
	}
	if now.Sub(r.mirror.mtime) > window {
		return nil
	}
	out := *s
	out.Source = SourceMirror
	if !s.Relative {
		// An older mirror sits on the box the target lives on.
		out.Target.Remote = ""
	}
	return &out
}

// freshReread: a file whose mtime is younger than this is re-read even
// when its stat looks unchanged (see refresh).
const freshReread = 2 * time.Second

// RelayRefresh is how often `voice relay` re-sends an unchanged live state.
const RelayRefresh = 2 * time.Second

// RelayMirrorWindow is how long a relay-written mirror ("relative": true)
// stays live without a new write: three missed refreshes plus 5 s. A
// stopped relay, a sleeping laptop or a dead link reads as no voice after
// this, whatever heartbeatMs the mirror carries (it comes over the wire).
const RelayMirrorWindow = 3*RelayRefresh + 5*time.Second

// PollCurrent is Poll for this machine's own current.json only, never a
// mirror: what `voice relay` forwards must be its own daemon's state, or two
// hosts relaying to each other would keep each other's mirror alive.
func (r *Reader) PollCurrent() *State {
	if r == nil || r.Dir == "" {
		return nil
	}
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	r.refresh(&r.current, filepath.Join(r.Dir, SourceCurrent), now)
	return r.liveCurrent(now)
}

// heartbeatWindow is three missed beats plus 5 s (35 s at the 10 s beat).
func heartbeatWindow(heartbeatMs int64) time.Duration {
	return 3*time.Duration(heartbeatMs)*time.Millisecond + 5*time.Second
}

// pidAlive is the kill -0 check; EPERM means the process exists.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Badge is the row badge: Full when the row has room, Narrow (glyphs only)
// when it does not. Both empty: draw nothing.
type Badge struct {
	Full, Narrow string
	Tone         Tone
}

// phase returns the state to show: the v1.2 phase, or one derived from mode
// for an older daemon (the mapping in STATE-CONTRACT.md).
func (s *State) phase() string {
	if s.Phase != "" {
		return s.Phase
	}
	switch s.Mode {
	case "hibernate":
		if s.Muted {
			return "muted"
		}
		return "resting"
	case "muted":
		return "muted"
	case "call":
		return "paused"
	case "pending", "compacting":
		return "thinking"
	case "listening", "asking", "enrolling":
		if s.Muted {
			return "muted"
		}
		if s.Doing != "" {
			return "thinking"
		}
		return "listening"
	case "":
		if s.Muted {
			return "muted"
		}
		if s.Hibernating {
			return "resting"
		}
	}
	return s.Mode
}

// fallbackEngine is the engine really in use while falling back.
func (s *State) fallbackEngine() string {
	if s.TTSEffective != "" && s.TTSEffective != s.TTS {
		return s.TTSEffective
	}
	if s.STTEffective != "" && s.STTEffective != s.STT {
		return s.STTEffective
	}
	return s.TTSEffective
}

// thinkingFor is " 4s" / " 2m" since phaseSince, or "" when unknown or
// implausible (the writer's clock may differ from this one).
func (s *State) thinkingFor(now time.Time) string {
	if s.PhaseSince <= 0 {
		return ""
	}
	d := now.Sub(time.UnixMilli(s.PhaseSince))
	switch {
	case d < 0 || d > 24*time.Hour:
		return ""
	case d < time.Minute:
		return fmt.Sprintf(" %ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf(" %dm", int(d/time.Minute))
	default:
		return fmt.Sprintf(" %dh", int(d/time.Hour))
	}
}

// Badge is the row badge for this state (DESIGN-voice-badge.md, Addendum).
func (s *State) Badge(now time.Time) Badge {
	if s == nil || !s.On {
		return Badge{}
	}
	var b Badge
	switch s.phase() {
	case "off":
		return Badge{}
	case "resting":
		b = Badge{Full: "☾ resting", Narrow: "☾", Tone: ToneDim}
		if s.WakePhrase != nil && *s.WakePhrase != "" {
			b.Full = `☾ say "` + *s.WakePhrase + `"`
		}
	case "listening":
		b = Badge{Full: "🎙 listening", Narrow: "🎙"}
	case "hearing", "transcribing":
		b = Badge{Full: "🎙 hearing", Narrow: "🎙"}
	case "thinking":
		b = Badge{Full: "🎙 … thinking" + s.thinkingFor(now), Narrow: "🎙 …"}
	case "speaking":
		b = Badge{Full: "🎙 ▶ speaking", Narrow: "🎙 ▶"}
	case "muted":
		b = Badge{Full: "🎙 ⏸ muted", Narrow: "🎙 ⏸", Tone: ToneDim}
		if s.MicReleased {
			b.Full += " mic off"
		}
	case "paused":
		b = Badge{Full: "🎙 ○ call", Narrow: "🎙 ○", Tone: ToneDim}
	case "meeting":
		b = Badge{Full: "🎙 ○ meeting", Narrow: "🎙 ○", Tone: ToneDim}
	default:
		b = Badge{Full: "🎙", Narrow: "🎙"}
	}
	if s.Muted || s.MicReleased || s.Hibernating {
		b.Tone = ToneDim
	}
	if s.FallingBack {
		b.Tone = ToneWarn
		if e := s.fallbackEngine(); e != "" {
			b.Full += " ⚠ " + e
		} else {
			b.Full += " ⚠"
		}
		if b.Narrow == "🎙" {
			b.Narrow += " ⚠"
		} else {
			b.Narrow += "⚠"
		}
	}
	return b
}

// Words is the state in words, without glyphs, for the preview pane:
// "listening", "thinking 4s", `resting, say "jarvis"`, "speaking · falling
// back to qwen".
func (s *State) Words(now time.Time) string {
	if s == nil || !s.On {
		return ""
	}
	var w string
	switch p := s.phase(); p {
	case "off":
		return ""
	case "resting":
		w = "resting"
		if s.WakePhrase != nil && *s.WakePhrase != "" {
			w += `, say "` + *s.WakePhrase + `"`
		}
	case "hearing", "transcribing":
		w = "hearing"
	case "thinking":
		w = "thinking" + s.thinkingFor(now)
	case "muted":
		w = "muted"
		if s.MicReleased {
			w += ", mic off"
		}
	case "paused":
		w = "on a call"
	case "":
		w = "on"
	default:
		w = p
	}
	if s.FallingBack {
		if e := s.fallbackEngine(); e != "" {
			w += " · falling back to " + e
		} else {
			w += " · falling back"
		}
	}
	return w
}
