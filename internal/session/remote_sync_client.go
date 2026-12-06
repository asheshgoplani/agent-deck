package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// The client half of `list --json --sync` (wire contract v1, list_sync.go).
// SSHRunner keeps one sync state per remote identity (host, profile, binary
// path) and scope: the epoch and cursor of the last reply and every row it
// holds. A poll sends the cursor and applies the delta; a full reply (first
// contact, a lost journal, a cursor the remote cannot use) replaces the state
// once its last page is in. The state is shared by every runner of this
// process and saved under the cache dir (remote-sync/<name>-<scope>.json), so
// a one-shot CLI call (`remote sessions --json`, the Mac app) also sends a
// delta. A remote that predates --sync rejects the flag; that is remembered
// against its version like --stats and the call falls back to a plain
// `list --json` in the same poll, with the scope applied here.

const (
	// remoteSyncPageLimit is the --limit of every sync request: the most
	// rows plus removed ids one reply carries. Every page reruns the
	// remote's status pass for its live rows (a cold 5,000-session sync in
	// pages of 2,000 cost three passes and 1.5 s more than one reply), so
	// it only bounds a reply instead of shaping ordinary profiles.
	remoteSyncPageLimit = 10000
	// remoteSyncMaxPages bounds one sync call. A full resync that needs more
	// pages fails the call and keeps the old state; a delta that needs more
	// keeps what it applied (its cursor matches) and goes on next poll.
	remoteSyncMaxPages = 64
	// remoteSyncStateDir is the cache subdirectory of the saved states.
	remoteSyncStateDir = "remote-sync"
	// remoteSyncStateVersion is the saved state's "v".
	remoteSyncStateVersion = 1
	// remoteSyncReprobeAfter is how long a "no --sync" verdict stands while
	// the remote's version is not known to have changed. A one-shot CLI
	// caller never learns the version, so an upgraded remote would stay on
	// full listings forever without it; one rejected probe an hour is cheap.
	remoteSyncReprobeAfter = time.Hour
)

// RemoteSyncWire is what one sync call cost on the wire.
type RemoteSyncWire struct {
	// Bytes is the stdout received, every page included.
	Bytes int
	// Pages is how many listing requests answered (a request retried
	// without a rejected flag is not counted twice).
	Pages int
	// Full is set when the state was replaced: a full resync, or a legacy
	// listing.
	Full bool
	// Legacy is set when the remote does not speak --sync and a plain
	// `list --json` answered.
	Legacy bool
	// Upserts and Removed count the rows a delta or focus reply changed.
	Upserts int
	Removed int
}

// RemoteSyncResult is a sync or focus call's answer.
type RemoteSyncResult struct {
	// Sessions is every row held for the scope after the call, in the
	// remote's legacy `list --json` order: by (order, rank, created_at, id)
	// for a sync remote, as listed for a legacy one. RemoteName is not set.
	Sessions []RemoteSessionInfo
	// Counts is how many sessions the remote's profile has per scope,
	// whatever scope was asked for (counted here for a legacy remote).
	Counts RemoteSyncCounts
	Wire   RemoteSyncWire
	// Stats is the remote's status-pass timing of the last page (nil when
	// the remote did not send it).
	Stats *ListStats
	// Refreshed names the rows in Sessions that the remote sent in this
	// call, as opposed to rows held from earlier calls or saved state. For
	// FocusSessions it is the focused ids plus the hot set; a legacy reply
	// is a whole listing, so it names every row.
	Refreshed []string
}

// remoteSyncState is one remote identity and scope: the saved file and the
// in-memory state are the same struct.
type remoteSyncState struct {
	V       int              `json:"v"`
	Name    string           `json:"name"`
	Host    string           `json:"host"`
	Profile string           `json:"profile"`
	Path    string           `json:"path"`
	Scope   string           `json:"scope"`
	Epoch   string           `json:"epoch"`
	Cursor  string           `json:"cursor"`
	Counts  RemoteSyncCounts `json:"counts"`
	Rows    []RemoteSyncRow  `json:"rows"`
}

// remoteSyncSlot holds one remote identity and scope for this process. sem
// serialises the sync calls on it (a poll and a push-triggered fetch of the
// same remote share one cursor); the rest is only touched while holding it.
type remoteSyncSlot struct {
	sem    chan struct{}
	file   string // "" when the state is not saved (unnamed runner, no cache dir)
	loaded bool
	ident  remoteSyncIdentity
	epoch  string
	cursor string
	counts RemoteSyncCounts
	rows   map[string]RemoteSyncRow
	dirty  bool
}

type remoteSyncIdentity struct {
	name, host, profile, path, scope string
}

var remoteSyncSlots = struct {
	sync.Mutex
	m map[string]*remoteSyncSlot
}{m: map[string]*remoteSyncSlot{}}

// resetRemoteSyncMemory forgets every in-memory state (tests: a second
// process starting from the saved files).
func resetRemoteSyncMemory() {
	remoteSyncSlots.Lock()
	remoteSyncSlots.m = map[string]*remoteSyncSlot{}
	remoteSyncSlots.Unlock()
}

// remoteSyncFileName maps a remote name to a file name: anything but
// letters, digits, '.', '_' and '-' becomes '_' (the file also records the
// name, so two names that map to the same file never share a state).
func remoteSyncFileName(name, scope string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String() + "-" + scope + ".json"
}

func (r *SSHRunner) syncIdentity(scope string) remoteSyncIdentity {
	return remoteSyncIdentity{name: r.name, host: r.Host, profile: r.Profile, path: r.AgentDeckPath, scope: scope}
}

// syncSlot returns the shared slot for scope. An unnamed runner gets a
// private slot that is never saved, so it always starts with a full sync.
func (r *SSHRunner) syncSlot(scope string) *remoteSyncSlot {
	if r.name == "" {
		return &remoteSyncSlot{sem: make(chan struct{}, 1)}
	}
	file, err := agentpaths.CachePath(filepath.Join(remoteSyncStateDir, remoteSyncFileName(r.name, scope)))
	key := file
	if err != nil {
		file, key = "", "mem\x00"+r.name+"\x00"+scope
	}
	remoteSyncSlots.Lock()
	defer remoteSyncSlots.Unlock()
	slot, ok := remoteSyncSlots.m[key]
	if !ok {
		slot = &remoteSyncSlot{sem: make(chan struct{}, 1), file: file}
		remoteSyncSlots.m[key] = slot
	}
	return slot
}

// acquire takes the slot for one call and makes sure it holds ident's state:
// loaded from the saved file on first use, reset when the remote was
// re-pointed (another host, profile or binary under the same name).
func (s *remoteSyncSlot) acquire(ctx context.Context, ident remoteSyncIdentity) error {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("waiting for the remote sync state: %w", ctx.Err())
	}
	if s.loaded && s.ident == ident {
		return nil
	}
	s.reset(ident)
	s.loaded = true
	if s.file == "" {
		return nil
	}
	data, err := os.ReadFile(s.file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			sessionLog.Warn("remote_sync_state_unreadable", slog.String("remote", ident.name), slog.String("error", err.Error()))
		}
		return nil
	}
	var st remoteSyncState
	if err := json.Unmarshal(data, &st); err != nil || st.V != remoteSyncStateVersion {
		sessionLog.Warn("remote_sync_state_discarded", slog.String("remote", ident.name), slog.String("reason", "unreadable"))
		return nil
	}
	if (remoteSyncIdentity{name: st.Name, host: st.Host, profile: st.Profile, path: st.Path, scope: st.Scope}) != ident {
		// Another remote under this name: its rows and cursor mean nothing
		// to this one. The next save replaces the file.
		sessionLog.Info("remote_sync_state_discarded", slog.String("remote", ident.name), slog.String("reason", "identity changed"))
		return nil
	}
	s.epoch, s.cursor, s.counts = st.Epoch, st.Cursor, st.Counts
	for _, row := range st.Rows {
		// A file saved by an older build holds rows as received: they pass
		// the same gate as a fresh reply.
		if SanitizeRemoteSession(ident.name, &row.RemoteSessionInfo) {
			s.rows[row.ID] = row
		}
	}
	return nil
}

func (s *remoteSyncSlot) release() { <-s.sem }

func (s *remoteSyncSlot) reset(ident remoteSyncIdentity) {
	s.ident = ident
	s.epoch, s.cursor = "", ""
	s.counts = RemoteSyncCounts{}
	s.rows = map[string]RemoteSyncRow{}
	s.dirty = false
}

// sorted is the slot's rows in output order.
func (s *remoteSyncSlot) sorted() []RemoteSyncRow {
	rows := make([]RemoteSyncRow, 0, len(s.rows))
	for _, row := range s.rows {
		rows = append(rows, row)
	}
	sortRemoteSyncRows(rows)
	return rows
}

// save writes the slot through a temp file and a rename, when it changed.
func (s *remoteSyncSlot) save() {
	if s.file == "" || !s.dirty {
		return
	}
	st := remoteSyncState{
		V: remoteSyncStateVersion, Name: s.ident.name, Host: s.ident.host, Profile: s.ident.profile, Path: s.ident.path, Scope: s.ident.scope,
		Epoch: s.epoch, Cursor: s.cursor, Counts: s.counts, Rows: s.sorted(),
	}
	data, err := json.Marshal(st)
	if err == nil {
		if err = os.MkdirAll(filepath.Dir(s.file), 0o700); err == nil {
			err = atomicWriteFile(s.file, data, 0o600)
		}
	}
	if err != nil {
		// The in-memory state is still right; the next process does one
		// full sync.
		sessionLog.Warn("remote_sync_state_save_failed", slog.String("remote", s.ident.name), slog.String("error", err.Error()))
		return
	}
	s.dirty = false
}

// upsert stores a received row through the same gate as a legacy listing
// (SanitizeRemoteSession): a row with a missing or malformed ID is dropped,
// any row the slot held under that ID stays as it was.
func (s *remoteSyncSlot) upsert(row RemoteSyncRow) bool {
	if !SanitizeRemoteSession(s.ident.name, &row.RemoteSessionInfo) {
		return false
	}
	row.RemoteName = ""
	s.rows[row.ID] = row
	s.dirty = true
	return true
}

func (s *remoteSyncSlot) remove(id string) bool {
	if _, ok := s.rows[id]; !ok {
		return false
	}
	delete(s.rows, id)
	s.dirty = true
	return true
}

// sortRemoteSyncRows orders rows by (order, rank, created_at, id): the
// remote's legacy `list --json` order (RemoteSyncRow), which a delta can
// change, then a stable tie-break for a remote that sends no rank.
func sortRemoteSyncRows(rows []RemoteSyncRow) {
	sort.SliceStable(rows, func(a, b int) bool {
		ra, rb := &rows[a], &rows[b]
		if ra.Order != rb.Order {
			return ra.Order < rb.Order
		}
		if ra.Rank != rb.Rank {
			return ra.Rank < rb.Rank
		}
		if ra.CreatedAt != rb.CreatedAt {
			ta, ea := time.Parse(time.RFC3339Nano, ra.CreatedAt)
			tb, eb := time.Parse(time.RFC3339Nano, rb.CreatedAt)
			if ea == nil && eb == nil && !ta.Equal(tb) {
				return ta.Before(tb)
			}
			if ea != nil || eb != nil {
				return ra.CreatedAt < rb.CreatedAt
			}
		}
		return ra.ID < rb.ID
	})
}

func remoteSyncInfos(rows []RemoteSyncRow) []RemoteSessionInfo {
	out := make([]RemoteSessionInfo, len(rows))
	for i := range rows {
		out[i] = rows[i].RemoteSessionInfo
	}
	return out
}

// remoteSyncTokenBase is the base of a full-resync reply: B of its next
// token "E.B.A", or S of its final cursor "E.S".
func remoteSyncTokenBase(env *RemoteSyncEnvelope) (uint64, bool) {
	tok, parts := env.Cursor, 1
	if env.Next != "" {
		tok, parts = env.Next, 2
	}
	_, nums, ok := parseRemoteSyncToken(tok, parts)
	if !ok {
		return 0, false
	}
	return nums[0], true
}

// isRemoteSyncFlagRejected reports whether err is Go's flag package refusing
// one of the sync flags: a remote built before --sync. It is checked before
// isStatsFlagRejected, whose test would match the usage text such a binary
// prints after the error (it lists -stats).
func isRemoteSyncFlagRejected(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, name := range []string{RemoteSyncFlag, "--scope", "--cursor", "--page", "--limit", "--focus"} {
		if strings.Contains(msg, "flag provided but not defined: -"+strings.TrimLeft(name, "-")) {
			return true
		}
	}
	return false
}

// SyncCapability reports what this remote is known to answer to --sync:
// known is false until a call has learned it against the remote's current
// version (calls then try --sync optimistically).
func (r *SSHRunner) SyncCapability() (supported, known bool) {
	state, ok := LoadRemoteVersions()[r.name]
	if r.name == "" || !ok || state.SyncSupported == nil {
		return false, false
	}
	return *state.SyncSupported, true
}

// remoteSupportsSync decides whether a call should send --sync: yes unless
// this remote's current version rejected it within remoteSyncReprobeAfter.
func (r *SSHRunner) remoteSupportsSync() bool {
	if r.name == "" {
		return true
	}
	state, ok := LoadRemoteVersions()[r.name]
	if !ok || state.SyncSupported == nil || *state.SyncSupported {
		return true
	}
	return time.Since(state.SyncCheckedAt) >= remoteSyncReprobeAfter
}

// recordSyncSupport persists this call's --sync verdict against the remote's
// currently known version, once per change of verdict.
func (r *SSHRunner) recordSyncSupport(supported bool) {
	if r.name == "" {
		return
	}
	state := LoadRemoteVersions()[r.name]
	if state.SyncSupported != nil && *state.SyncSupported == supported && (supported || time.Since(state.SyncCheckedAt) < remoteSyncReprobeAfter) {
		return
	}
	_ = RecordRemoteSyncSupport(r.name, state.Version, supported)
}

// syncRequest runs one `list --json --sync ...` request with --stats while
// the remote takes it. legacy is set when the remote turned out not to speak
// --sync (the flag was rejected, or the reply is not a v1 envelope): the
// caller then answers from a plain listing, which is in stdout already when
// the reply was one.
type syncReply struct {
	env    RemoteSyncEnvelope
	stdout []byte
	stderr []byte
	stats  bool
	legacy bool
}

func (r *SSHRunner) syncRequest(ctx context.Context, args []string, withStats *bool) (syncReply, error) {
	for {
		full := append([]string{"list", "--json", RemoteSyncFlag}, args...)
		if *withStats {
			full = append(full, ListStatsFlag)
		}
		stdout, stderr, err := r.fetchListOnce(ctx, full)
		switch {
		case err != nil && isRemoteSyncFlagRejected(err):
			r.recordSyncSupport(false)
			return syncReply{legacy: true}, nil
		case err != nil && *withStats && isStatsFlagRejected(err):
			r.recordStatsSupport(false)
			*withStats = false
			continue
		case err != nil:
			return syncReply{}, err
		}
		if *withStats {
			r.recordStatsSupport(true)
		}
		reply := syncReply{stdout: stdout, stderr: stderr, stats: *withStats}
		trimmed := bytes.TrimSpace(stdout)
		if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &reply.env) != nil || reply.env.Sync != RemoteSyncVersion {
			// Not an envelope this client reads: an unknown version, or a
			// remote that ignored the flag and printed its plain listing.
			sessionLog.Info("remote_sync_unsupported_reply", slog.String("remote", r.name), slog.Int("bytes", len(stdout)))
			r.recordSyncSupport(false)
			reply.legacy = true
			return reply, nil
		}
		r.recordSyncSupport(true)
		return reply, nil
	}
}

// fetchListOnce runs one listing request through whichever transport this
// runner uses (test stub or SSH), returning its stdout and stderr.
func (r *SSHRunner) fetchListOnce(ctx context.Context, args []string) (stdout, stderr []byte, err error) {
	if r.fetchSessionsFn != nil {
		return r.fetchSessionsFn(ctx, args...)
	}
	out, runErr := r.Run(ctx, args...)
	if runErr != nil {
		return out, nil, runErr
	}
	return out, r.consumeLastStderr(), nil
}

// legacySyncResult answers a sync call from a plain `list --json`: stdout
// when the remote already printed one (it ignored --sync), else a fresh call.
func (r *SSHRunner) legacySyncResult(ctx context.Context, scope string, reply syncReply, wire RemoteSyncWire) (RemoteSyncResult, error) {
	var (
		sessions []RemoteSessionInfo
		stats    *ListStats
		err      error
	)
	trimmed := bytes.TrimSpace(reply.stdout)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		sessions, err = parseRemoteSessions(trimmed)
		wire.Bytes += len(reply.stdout)
		if reply.stats {
			stats = parseListStats(reply.stderr)
		}
	} else {
		var n int
		sessions, stats, n, err = r.fetchLegacySessions(ctx)
		wire.Bytes += n
	}
	if err != nil {
		return RemoteSyncResult{}, err
	}
	wire.Pages++
	wire.Legacy, wire.Full = true, true
	res := RemoteSyncResult{Sessions: make([]RemoteSessionInfo, 0, len(sessions)), Wire: wire, Stats: stats}
	for _, s := range sessions {
		if s.Archived {
			res.Counts.Archived++
		} else {
			res.Counts.Active++
		}
		if RemoteSyncScopeHas(scope, s.Archived) {
			res.Sessions = append(res.Sessions, s)
			res.Refreshed = append(res.Refreshed, s.ID)
		}
	}
	return res, nil
}

// SyncSessions returns every session of scope (RemoteSyncScopeActive,
// RemoteSyncScopeArchived or RemoteSyncScopeAll) on the remote, fetching
// only what changed since this remote's last sync: the first call, and any
// call after the remote lost its journal, gets a full listing (in pages of
// remoteSyncPageLimit), later ones a delta. Against a remote that predates
// --sync it is one plain `list --json`, filtered here. On error the state is
// kept as it was before the failed page.
func (r *SSHRunner) SyncSessions(ctx context.Context, scope string) (RemoteSyncResult, error) {
	scope, err := ParseRemoteSyncScope(scope)
	if err != nil {
		return RemoteSyncResult{}, err
	}
	if !r.remoteSupportsSync() {
		return r.legacySyncResult(ctx, scope, syncReply{}, RemoteSyncWire{})
	}
	slot := r.syncSlot(scope)
	if err := slot.acquire(ctx, r.syncIdentity(scope)); err != nil {
		return RemoteSyncResult{}, err
	}
	defer slot.release()
	defer slot.save()

	withStats := r.remoteSupportsStats()
	limit, maxPages := r.syncPageLimit, r.syncMaxPages
	if limit <= 0 {
		limit = remoteSyncPageLimit
	}
	if maxPages <= 0 {
		maxPages = remoteSyncMaxPages
	}
	var (
		wire  RemoteSyncWire
		stats *ListStats
		// full collects a full resync's pages until the last is in;
		// fullEpoch and fullBase say which resync they belong to.
		full      map[string]RemoteSyncRow
		fullEpoch string
		fullBase  uint64
		next      string
	)
	for page := 0; ; page++ {
		if page == maxPages {
			if full != nil {
				return RemoteSyncResult{}, fmt.Errorf("syncing remote sessions: full listing not done after %d pages", maxPages)
			}
			// A delta's pages each end at a cursor that matches the rows
			// applied so far: the rest comes next poll.
			sessionLog.Info("remote_sync_page_cap", slog.String("remote", r.name), slog.Int("pages", maxPages))
			break
		}
		args := []string{"--scope", scope, "--limit", strconv.Itoa(limit)}
		switch {
		case next != "":
			args = append(args, "--page", next)
		case slot.cursor != "":
			args = append(args, "--cursor", slot.cursor)
		}
		reply, err := r.syncRequest(ctx, args, &withStats)
		if err != nil {
			return RemoteSyncResult{}, err
		}
		if reply.legacy {
			return r.legacySyncResult(ctx, scope, reply, wire)
		}
		env := &reply.env
		wire.Bytes += len(reply.stdout)
		wire.Pages++
		if reply.stats {
			stats = parseListStats(reply.stderr)
		}
		if env.Counts != slot.counts {
			slot.counts = env.Counts
			slot.dirty = true
		}
		if env.Full {
			base, ok := remoteSyncTokenBase(env)
			if !ok {
				return RemoteSyncResult{}, fmt.Errorf("syncing remote sessions: unusable full-listing token %q/%q", env.Next, env.Cursor)
			}
			if full == nil || env.Epoch != fullEpoch || base != fullBase {
				// First page of a resync, or the remote restarted it (the
				// page token no longer fit its journal): what came before
				// belongs to another listing.
				full, fullEpoch, fullBase = map[string]RemoteSyncRow{}, env.Epoch, base
			}
			for _, row := range env.Sessions {
				full[row.ID] = row
			}
			if env.Next != "" {
				next = env.Next
				continue
			}
			slot.rows = map[string]RemoteSyncRow{}
			for _, row := range full {
				slot.upsert(row)
			}
			slot.epoch, slot.cursor, slot.dirty = env.Epoch, env.Cursor, true
			wire.Full = true
			break
		}
		full, next = nil, ""
		for _, row := range env.Sessions {
			if slot.upsert(row) {
				wire.Upserts++
			}
		}
		for _, id := range env.Removed {
			if slot.remove(id) {
				wire.Removed++
			}
		}
		if env.Cursor != slot.cursor || env.Epoch != slot.epoch {
			slot.epoch, slot.cursor, slot.dirty = env.Epoch, env.Cursor, true
		}
		if !env.More {
			break
		}
	}
	return RemoteSyncResult{Sessions: remoteSyncInfos(slot.sorted()), Counts: slot.counts, Wire: wire, Stats: stats}, nil
}

// FocusSessions refreshes the sessions named by ids plus the remote's hot
// set (stored status running, waiting or starting, conductors, favourites)
// in one request that skips the status pass of every other row, merges them
// into scope's state and returns all of it. The cursor is kept, so the next
// SyncSessions still brings everything else that changed. Before the first
// SyncSessions the result holds only the focused rows. Against a remote that
// predates --sync it is SyncSessions' plain listing.
func (r *SSHRunner) FocusSessions(ctx context.Context, scope string, ids []string) (RemoteSyncResult, error) {
	scope, err := ParseRemoteSyncScope(scope)
	if err != nil {
		return RemoteSyncResult{}, err
	}
	if !r.remoteSupportsSync() {
		return r.legacySyncResult(ctx, scope, syncReply{}, RemoteSyncWire{})
	}
	slot := r.syncSlot(scope)
	if err := slot.acquire(ctx, r.syncIdentity(scope)); err != nil {
		return RemoteSyncResult{}, err
	}
	defer slot.release()
	defer slot.save()

	withStats := r.remoteSupportsStats()
	args := []string{"--scope", scope, "--focus", strings.Join(ids, ",")}
	if slot.cursor != "" {
		args = append(args, "--cursor", slot.cursor)
	}
	reply, err := r.syncRequest(ctx, args, &withStats)
	if err != nil {
		return RemoteSyncResult{}, err
	}
	if reply.legacy {
		return r.legacySyncResult(ctx, scope, reply, RemoteSyncWire{})
	}
	env := &reply.env
	wire := RemoteSyncWire{Bytes: len(reply.stdout), Pages: 1}
	var stats *ListStats
	if reply.stats {
		stats = parseListStats(reply.stderr)
	}
	if env.Counts != slot.counts {
		slot.counts = env.Counts
		slot.dirty = true
	}
	var refreshed []string
	for _, row := range env.Sessions {
		if RemoteSyncScopeHas(scope, row.Archived) && slot.upsert(row) {
			wire.Upserts++
			refreshed = append(refreshed, row.ID)
		}
	}
	for _, id := range env.Removed {
		if slot.remove(id) {
			wire.Removed++
		}
	}
	return RemoteSyncResult{Sessions: remoteSyncInfos(slot.sorted()), Counts: slot.counts, Wire: wire, Stats: stats, Refreshed: refreshed}, nil
}

// CachedSyncSessions returns what this process (or the saved state of an
// earlier one) holds for scope without asking the remote: rows to paint
// before the first poll answers. ok is false when nothing is held.
func (r *SSHRunner) CachedSyncSessions(scope string) (res RemoteSyncResult, ok bool) {
	scope, err := ParseRemoteSyncScope(scope)
	if err != nil || r.name == "" {
		return RemoteSyncResult{}, false
	}
	slot := r.syncSlot(scope)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if slot.acquire(ctx, r.syncIdentity(scope)) != nil {
		return RemoteSyncResult{}, false
	}
	defer slot.release()
	if slot.cursor == "" && len(slot.rows) == 0 {
		return RemoteSyncResult{}, false
	}
	return RemoteSyncResult{Sessions: remoteSyncInfos(slot.sorted()), Counts: slot.counts}, true
}
