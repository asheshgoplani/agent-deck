// Package reader turns harness transcript files into a stream of decoded
// events. One interface, one file per harness, one registry line to add a
// new one. A reader never touches SQL and never sees the database: ingest
// (the only writer) owns the ledger, the cursors and the byte budget.
package reader

import (
	"context"
	"errors"
	"time"
)

// Root is one place a harness keeps transcripts: for Claude a config dir
// with a projects/ subtree. Profile is the agent-deck profile that owns it
// ("" when the dir is not mapped to one).
type Root struct {
	Harness       string
	Profile       string
	Dir           string
	RetentionDays int
	// Confine, when set, is a directory every file a reader opens for this
	// root must resolve inside (after symlinks): transcripts, databases
	// and index files alike. The recall index leaves it empty.
	Confine string
}

// SourceRef is one discovered transcript file. Path is symlink-resolved and
// (Dev, Ino) is its identity, so the same file reached through 189
// worker-scratch symlinks is one source.
type SourceRef struct {
	Harness       string
	Profile       string
	Path          string
	Dev           uint64
	Ino           uint64
	Size          int64
	MtimeNS       int64
	RetentionDays int
	// NativeID is the harness conversation id derived from the path; the
	// reader may refine it from the file's own records.
	NativeID string
	// IsSidechain marks a subagent transcript; ParentNativeID is the owning
	// session and feeds the subagent_of edge.
	IsSidechain    bool
	ParentNativeID string
	// Aux is reader-private context carried from Discover to Ingest: for
	// Codex the harness home whose projection database and title index
	// apply, for Hermes the state.db path.
	Aux string
	// Confine is the Root's Confine.
	Confine string
}

// Session carries what the reader learned about the conversation as a
// whole. Fields are zero when unknown; ingest merges non-zero values.
type Session struct {
	NativeID string
	CWD      string
	Branch   string
	Version  string
	Title    string
	TitleSrc string
	Model    string
	// ForkOf is the native id of the conversation this one was forked or
	// resumed from (pi's parentSession); ingest writes a fork_of edge.
	ForkOf string
}

// Msg is one indexable message: already-decoded text (text blocks only),
// never escaped JSON, so the phrase verifier and the snippet renderer see
// the same bytes.
type Msg struct {
	Role         int
	TS           int64
	RecOff       int64
	RecLen       int64
	Text         string
	UUID         string
	ToolNames    []string
	IsMeta       bool
	IsToolResult bool
	IsError      bool
	IsInterrupt  bool
	IsCompact    bool
	// SupersedesPrior marks a compaction summary that replaces every
	// message before it in the session (Codex `compacted`): ingest flags
	// the earlier rows superseded and records the boundary as an edge. The
	// replaced history is never re-emitted, so it is indexed once.
	SupersedesPrior bool
}

// ToolCall is one tool_use, joined to its tool_result when the result was
// seen in the same pass (DurationMS 0 otherwise).
type ToolCall struct {
	Name       string
	TS         int64
	DurationMS int64
	IsError    bool
	ArgDigest  string
	Touches    []FileTouch
}

// FileTouch is a path a tool call read, wrote or edited.
type FileTouch struct {
	Path string
	Op   string
}

// Usage is one assistant record's token usage; ingest sums it into the
// session and, for a linked deck session, hands it to the cost store, so
// the transcript is read once, not twice.
type Usage struct {
	UUID string
	// MessageID is the API message the usage belongs to, when the format
	// has one (Claude). Records of one message repeat its usage, so the
	// usage is counted once per message, not per record.
	MessageID string
	TS        time.Time
	Model     string
	In        int64
	Out       int64
	CacheR    int64
	CacheW    int64
	// SessionID is the harness's own conversation id and CWD the working
	// directory of the record (Claude), so usage can be grouped by project
	// without the deck knowing the session.
	SessionID string
	CWD       string
}

// Counter names the structural events that only bump a number.
type Counter int

const (
	CountCompact Counter = iota
	CountInterrupt
	CountAPIError
	CountUnknownType
	CountLineTooLong
	CountBadJSON
)

// Sink receives the decoded stream. Ingest implements it; tests use a
// recorder.
type Sink interface {
	Session(Session)
	Msg(Msg) error
	ToolCall(ToolCall) error
	Usage(Usage) error
	Count(Counter, int64)
}

// CursorKind says what a source's parsed_to cursor means and therefore how
// ingest resumes it. Readers that do not implement Cursored are CursorBytes.
type CursorKind int

const (
	// CursorBytes: an append-only file; parsed_to is a byte offset guarded
	// by the tail signature, and a pass resumes from it.
	CursorBytes CursorKind = iota
	// CursorNone: the file is rewritten wholesale on change (Gemini's one
	// JSON document, OpenCode's session tree); every change is a full
	// reparse from 0 and no tail signature is kept.
	CursorNone
	// CursorOpaque: parsed_to is a reader-defined cursor (Hermes: the last
	// mirrored message id) over a source that is not a file whose bytes can
	// be signed; no prefix or tail signature is taken.
	CursorOpaque
)

// Cursored is implemented by readers whose sources are not byte-tailable.
type Cursored interface {
	Cursor() CursorKind
}

// CursorOf returns rd's cursor kind (CursorBytes when it says nothing).
func CursorOf(rd Reader) CursorKind {
	if c, ok := rd.(Cursored); ok {
		return c.Cursor()
	}
	return CursorBytes
}

// RootChecker is implemented by readers that can report a configured root
// they could not read, distinct from Discover's own candidate emission: a
// permission-denied config dir on a shared box must show up in `recall
// status`, not vanish into a silently-empty walk.
type RootChecker interface {
	CheckRoots(roots []Root) []RootIssue
}

// CheckRootsOf returns rd's unreadable roots (nil when rd does not
// implement RootChecker).
func CheckRootsOf(rd Reader, roots []Root) []RootIssue {
	if rc, ok := rd.(RootChecker); ok {
		return rc.CheckRoots(roots)
	}
	return nil
}

// Reader is one harness.
type Reader interface {
	Harness() string
	// Discover walks the roots and emits every candidate source once.
	Discover(ctx context.Context, roots []Root, emit func(SourceRef) error) error
	// Ingest parses src from byte offset from and returns the offset of the
	// last complete record it handed to sink. It returns ErrBudget when the
	// budget ran out first; parsedTo is still valid then.
	Ingest(ctx context.Context, src SourceRef, from int64, sink Sink, b *Budget) (parsedTo int64, err error)
}

// ErrBudget means the pass stopped early because the Budget was exhausted.
var ErrBudget = errors.New("recall: budget exhausted")

// Budget bounds one pass in wall time and in bytes read. The zero Budget is
// unlimited.
type Budget struct {
	Deadline  time.Time
	BytesLeft int64
	limited   bool
	consumed  int64
	deferred  bool
	// withinRecord makes BytesLeft and Deadline hold inside one JSONL
	// record too (NewRecordBudget); otherwise a record is read whole.
	withinRecord bool
}

// NewBudget returns a budget of d wall time and maxBytes bytes (either may
// be zero for unlimited).
func NewBudget(d time.Duration, maxBytes int64) *Budget {
	b := &Budget{BytesLeft: maxBytes, limited: d > 0 || maxBytes > 0}
	if d > 0 {
		b.Deadline = time.Now().Add(d)
	}
	return b
}

// NewRecordBudget is NewBudget whose byte and time limits also stop a
// pass in the middle of one JSONL record, so a single huge line cannot
// outlast them. For one-shot partial reads (agent-deck discover), never for
// the index: a record larger than the budget would never be passed.
func NewRecordBudget(d time.Duration, maxBytes int64) *Budget {
	b := NewBudget(d, maxBytes)
	b.withinRecord = b.limited
	return b
}

// recordStop reports whether a record of n bytes read so far must stop
// the pass (NewRecordBudget only).
func (b *Budget) recordStop(n int) bool {
	if b == nil || !b.withinRecord {
		return false
	}
	if b.BytesLeft > 0 && int64(n) > b.BytesLeft {
		b.deferred = true
		return true
	}
	return b.Expired()
}

// Consume records n bytes read and reports whether the pass may continue.
func (b *Budget) Consume(n int64) bool {
	if b == nil {
		return true
	}
	b.consumed += n
	if !b.limited {
		return true
	}
	if b.BytesLeft > 0 {
		b.BytesLeft -= n
		if b.BytesLeft <= 0 {
			b.deferred = true
			return false
		}
	}
	return !b.Expired()
}

// Expired reports whether the wall deadline has passed.
func (b *Budget) Expired() bool {
	if b == nil || b.Deadline.IsZero() {
		return false
	}
	if time.Now().After(b.Deadline) {
		b.deferred = true
		return true
	}
	return false
}

// Exhausted reports whether Consume or Expired ever said stop.
func (b *Budget) Exhausted() bool { return b != nil && b.deferred }

// Consumed is the number of bytes charged so far.
func (b *Budget) Consumed() int64 {
	if b == nil {
		return 0
	}
	return b.consumed
}

// Registry lists the shipped readers, one per harness. Adding a harness is
// one file and one line here.
func Registry() []Reader {
	return []Reader{Claude{}, Codex{}, Pi{}, Gemini{}, OpenCode{}, Hermes{}}
}
