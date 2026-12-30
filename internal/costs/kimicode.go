package costs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Kimi Code CLI (github.com/MoonshotAI/kimi-code, the `kimi` agent-deck
// runs) keeps each agent's journal at
// $KIMI_CODE_HOME/sessions/<workspaceId>/<sessionId>/agents/<agentId>/wire.jsonl
// (main agent "main", sub-agents "agent-N"; docs/en/configuration/
// data-locations.md). A journal opens with a metadata line, then holds one
// {"type", ...payload, "time"} record per line (wire/record.ts,
// app/event/event2.ts). Every LLM request appends a 'usage.record'
// {agentId, model, usage: TokenUsage, usageScope?} with that request's
// tokens (features/usage/session/usageAgentModel.ts); TokenUsage is
// {inputOther, output, inputCacheRead?, inputCacheCreation}, inputOther
// excluding the cache (packages/core/src/llm/usage.ts).
//
// Only usage.record lines are decoded, and only their counts, model,
// agent id and time: never message text. A sub-agent's requests are
// recorded in its own journal, which is read like the main one; the
// 'subagent.completed' total in the main journal is not counted again.

// KimiCodeSession is a deck session bound to a Kimi Code session
// (instances.tool_data.kimi_session_id).
type KimiCodeSession struct {
	InstanceID  string
	SessionID   string
	ProjectPath string
}

// KimiCodeSyncOptions tunes SyncKimiCode.
type KimiCodeSyncOptions struct {
	// BudgetBytes bounds the journal bytes one sync reads across all
	// sessions (0: DefaultKimiCodeBudgetBytes). A sync that runs out stops
	// at a record boundary and the next one resumes there.
	BudgetBytes int64
}

// DefaultKimiCodeBudgetBytes is the read budget of one sync.
const DefaultKimiCodeBudgetBytes = 64 << 20

// kimiCodeMaxLineBytes caps one journal record; a longer line is consumed
// whole and never decoded.
const kimiCodeMaxLineBytes = 4 << 20

// kimiCodeMaxTokens is the largest token count one request record may
// carry; a larger, negative or fractional count is rejected.
const kimiCodeMaxTokens = 1 << 31

// kimiCodeHeadSigBytes is how much of a journal's start its cursor signs,
// to notice a journal rewritten in place (kimi-code repairs a corrupted
// tail and migrates old protocol versions by rewriting).
const kimiCodeHeadSigBytes = 256

// kimiCodeSegmentRE is one safe path segment: a session id, an agent id or
// a workspace bucket. Never "." or "..", never a separator.
var kimiCodeSegmentRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)

// KimiCodeSessions lists the deck sessions bound to a Kimi Code session.
func (s *Store) KimiCodeSessions() ([]KimiCodeSession, error) {
	rows, err := s.db.Query(`SELECT id, project_path,
			COALESCE(json_extract(tool_data, '$.kimi_session_id'), '')
		FROM instances WHERE tool = 'kimi' AND json_valid(tool_data)`)
	if err != nil {
		return nil, fmt.Errorf("listing kimi sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []KimiCodeSession
	for rows.Next() {
		var ks KimiCodeSession
		var sid any
		if err := rows.Scan(&ks.InstanceID, &ks.ProjectPath, &sid); err != nil {
			return nil, fmt.Errorf("listing kimi sessions: %w", err)
		}
		id, _ := sid.(string)
		if ks.SessionID = strings.TrimSpace(id); ks.SessionID != "" {
			out = append(out, ks)
		}
	}
	return out, rows.Err()
}

// SyncKimiCodeOwned runs SyncKimiCode over every deck session bound to a
// Kimi Code session, in home (the Kimi Code data dir).
func SyncKimiCodeOwned(ctx context.Context, store *Store, pricer *Pricer, home string, opts KimiCodeSyncOptions) SyncResult {
	sessions, err := store.KimiCodeSessions()
	if err != nil {
		return SyncResult{Errors: []string{err.Error()}}
	}
	if len(sessions) == 0 {
		return SyncResult{}
	}
	return SyncKimiCode(ctx, store, pricer, home, sessions, opts)
}

// KimiCodeWorkspaceKey is the workspace bucket kimi-code derives from a
// project root (encodeWorkDirKey in packages/agent-core-v2/src/_base/utils/
// workdir-slug.ts): wd_<slug of the last path segment>_<first 12 hex of
// sha256(normalized path)>. A worktree or subdirectory of a Git repository
// shares its main checkout's bucket, and a managed workspace is wm_<uuid>,
// so SyncKimiCode only tries this bucket first.
func KimiCodeWorkspaceKey(workDir string) string {
	normalized := strings.TrimRight(strings.ReplaceAll(workDir, `\`, "/"), "/")
	base := normalized[strings.LastIndex(normalized, "/")+1:]
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 40 {
		slug = slug[:40]
	}
	slug = strings.Trim(slug, "-")
	if slug == "" || slug == "." || slug == ".." {
		slug = "workspace"
	}
	sum := sha256.Sum256([]byte(normalized))
	return "wd_" + slug + "_" + hex.EncodeToString(sum[:])[:12]
}

// SyncKimiCode records the token use of each session's agent journals under
// home as cost_events of its deck instance. It opens home and walks down
// one directory at a time with O_NOFOLLOW, so no symlink below home is
// followed, and opens each journal O_NONBLOCK and checks the open handle is
// a regular file. Each journal keeps a cursor (offset, size, mtime, inode
// and a head signature) in the metadata table, written in the transaction
// that stores its rows, so a sync reads only the bytes appended since the
// last one, and a journal rewritten in place is read again from 0. Each
// request is stored once, keyed by a digest of its agent, time, model and
// counts, so a re-read or a forked session's copy of the record adds
// nothing. A model missing from the price table stores no cost, and stats
// shows its tokens with cost n/a.
func SyncKimiCode(ctx context.Context, store *Store, pricer *Pricer, home string, sessions []KimiCodeSession, opts KimiCodeSyncOptions) SyncResult {
	var result SyncResult
	if home == "" || !filepath.IsAbs(home) {
		result.Errors = append(result.Errors, fmt.Sprintf("kimi code home %q is not absolute: not read", home))
		return result
	}
	budget := opts.BudgetBytes
	if budget <= 0 {
		budget = DefaultKimiCodeBudgetBytes
	}
	homeFd, err := unix.Open(filepath.Clean(home), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return result
		}
		result.Errors = append(result.Errors, fmt.Sprintf("opening kimi code home: %v", err))
		return result
	}
	defer func() { _ = unix.Close(homeFd) }()
	sessionsFd, err := openDirAt(homeFd, "sessions")
	if err != nil {
		if !errors.Is(err, unix.ENOENT) {
			result.Errors = append(result.Errors, fmt.Sprintf("opening kimi code sessions dir: %v", err))
		}
		return result
	}
	defer func() { _ = unix.Close(sessionsFd) }()

	for _, ks := range sessions {
		if err := ctx.Err(); err != nil {
			result.Errors = append(result.Errors, err.Error())
			return result
		}
		if budget <= 0 {
			return result
		}
		if !kimiCodeSegmentRE.MatchString(ks.SessionID) {
			continue
		}
		sessFd, err := findKimiCodeSession(sessionsFd, ks)
		if err != nil {
			continue
		}
		agentsFd, err := openDirAt(sessFd, "agents")
		_ = unix.Close(sessFd)
		if err != nil {
			continue
		}
		agents, err := readDirNames(agentsFd)
		if err != nil {
			_ = unix.Close(agentsFd)
			result.Errors = append(result.Errors, fmt.Sprintf("listing agents of kimi session %s: %v", ks.SessionID, err))
			continue
		}
		result.SessionsScanned++
		for _, agent := range agents {
			if budget <= 0 || ctx.Err() != nil {
				break
			}
			if !kimiCodeSegmentRE.MatchString(agent) {
				continue
			}
			used, imp, skip, rej, err := syncKimiCodeJournal(ctx, store, pricer, agentsFd, ks, agent, budget)
			budget -= used
			result.EventsImported += imp
			result.EventsSkipped += skip
			result.EventsRejected += rej
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("kimi session %s agent %s: %v", ks.SessionID, agent, err))
			}
		}
		_ = unix.Close(agentsFd)
	}
	return result
}

// findKimiCodeSession opens <sessions>/<bucket>/<session id>: the bucket
// of the project path first, then every bucket.
func findKimiCodeSession(sessionsFd int, ks KimiCodeSession) (int, error) {
	tryBucket := func(bucket string) (int, error) {
		if !kimiCodeSegmentRE.MatchString(bucket) {
			return -1, unix.ENOENT
		}
		bfd, err := openDirAt(sessionsFd, bucket)
		if err != nil {
			return -1, err
		}
		defer func() { _ = unix.Close(bfd) }()
		return openDirAt(bfd, ks.SessionID)
	}
	first := ""
	if filepath.IsAbs(ks.ProjectPath) {
		first = KimiCodeWorkspaceKey(ks.ProjectPath)
		if fd, err := tryBucket(first); err == nil {
			return fd, nil
		}
	}
	buckets, err := readDirNames(sessionsFd)
	if err != nil {
		return -1, err
	}
	for _, b := range buckets {
		if b == first {
			continue
		}
		if fd, err := tryBucket(b); err == nil {
			return fd, nil
		}
	}
	return -1, unix.ENOENT
}

// openDirAt opens name under dirFd as a directory, refusing a symlink.
func openDirAt(dirFd int, name string) (int, error) {
	return unix.Openat(dirFd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// readDirNames lists the entries of an open directory. It reads through a
// fresh open of "." under it, so the directory can be listed again (a dup
// would share, and exhaust, the read offset).
func readDirNames(dirFd int) ([]string, error) {
	fd, err := unix.Openat(dirFd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(fd), "kimi-dir")
	defer func() { _ = d.Close() }()
	return d.Readdirnames(-1)
}

// kimiCodeCursor is where the last sync stopped in one journal.
type kimiCodeCursor struct {
	Dev      uint64 `json:"dev"`
	Ino      uint64 `json:"ino"`
	Size     int64  `json:"size"`
	MtimeNS  int64  `json:"mtime_ns"`
	Offset   int64  `json:"offset"`
	HeadLen  int64  `json:"head_len"`
	HeadHash uint64 `json:"head_hash"`
}

func kimiCodeCursorKey(ks KimiCodeSession, agent string) string {
	return "costs_kimi_code_cursor:" + ks.InstanceID + ":" + ks.SessionID + ":" + agent
}

func loadKimiCodeCursor(db *sql.DB, key string) (kimiCodeCursor, bool) {
	var raw string
	if err := db.QueryRow(`SELECT value FROM metadata WHERE key = ?`, key).Scan(&raw); err != nil {
		return kimiCodeCursor{}, false
	}
	var c kimiCodeCursor
	if json.Unmarshal([]byte(raw), &c) != nil {
		return kimiCodeCursor{}, false
	}
	return c, true
}

// syncKimiCodeJournal reads one agent's journal from its cursor, at most
// budget bytes, and stores its usage records and the new cursor in one
// transaction. It returns the bytes read.
func syncKimiCodeJournal(ctx context.Context, store *Store, pricer *Pricer, agentsFd int, ks KimiCodeSession, agent string, budget int64) (used int64, imported, skipped, rejected int, err error) {
	agentFd, err := openDirAt(agentsFd, agent)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return 0, 0, 0, 0, nil
		}
		return 0, 0, 0, 0, fmt.Errorf("opening agent dir: %w", err)
	}
	fd, err := unix.Openat(agentFd, "wire.jsonl", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	_ = unix.Close(agentFd)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return 0, 0, 0, 0, nil
		}
		return 0, 0, 0, 0, fmt.Errorf("opening wire.jsonl: %w", err)
	}
	f := os.NewFile(uintptr(fd), "wire.jsonl")
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("reading wire.jsonl info: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return 0, 0, 0, 0, errors.New("wire.jsonl is not a regular file")
	}
	info, err := f.Stat()
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("reading wire.jsonl info: %w", err)
	}
	cur := kimiCodeCursor{
		Dev:  uint64(st.Dev), //nolint:gosec,unconvert // Dev is int32 on darwin; opaque identifier bits
		Ino:  uint64(st.Ino), //nolint:unconvert // uint64 on every supported platform
		Size: info.Size(), MtimeNS: info.ModTime().UnixNano(),
	}
	cur.HeadLen, cur.HeadHash, err = kimiCodeHeadSignature(f, cur.Size)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("reading wire.jsonl head: %w", err)
	}
	key := kimiCodeCursorKey(ks, agent)
	from := int64(0)
	if prev, ok := loadKimiCodeCursor(store.db, key); ok && kimiCodeSameFile(prev, cur, f) {
		if prev.Offset == cur.Size {
			return 0, 0, 0, 0, nil // nothing appended
		}
		from = prev.Offset
	}
	recs, end, rej, err := scanKimiCodeJournal(ctx, f, from, budget)
	if err != nil {
		return end - from, 0, 0, rej, fmt.Errorf("reading wire.jsonl: %w", err)
	}
	cur.Offset = end
	imported, skipped, err = storeKimiCodeUsage(store, pricer, ks, recs, key, cur)
	return end - from, imported, skipped, rej, err
}

// kimiCodeSameFile reports whether the cursor still describes the file:
// same inode, not shorter than where it stopped, same head.
func kimiCodeSameFile(prev, cur kimiCodeCursor, f *os.File) bool {
	if prev.Dev != cur.Dev || prev.Ino != cur.Ino || cur.Size < prev.Offset {
		return false
	}
	if prev.HeadLen == cur.HeadLen {
		return prev.HeadHash == cur.HeadHash
	}
	if cur.HeadLen < prev.HeadLen {
		return false
	}
	_, h, err := kimiCodeHeadSignature(f, prev.HeadLen)
	return err == nil && h == prev.HeadHash
}

// kimiCodeHeadSignature hashes the first min(size, kimiCodeHeadSigBytes)
// bytes; only the hash is kept.
func kimiCodeHeadSignature(f *os.File, size int64) (int64, uint64, error) {
	n := min(size, kimiCodeHeadSigBytes)
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, err
	}
	h := fnv.New64a()
	_, _ = h.Write(buf)
	return n, h.Sum64(), nil
}

// kimiCodeUsage is one decoded usage.record.
type kimiCodeUsage struct {
	key                     string
	ts                      time.Time
	model                   string
	in, out, cacheR, cacheW int64
}

// kimiCodeRecord decodes the fields of a usage.record that costs need.
// Counts are json.Number so a fractional or out-of-range value is seen and
// rejected rather than silently truncated.
type kimiCodeRecord struct {
	Type    string      `json:"type"`
	AgentID string      `json:"agentId"`
	Model   string      `json:"model"`
	Scope   string      `json:"usageScope"`
	Time    json.Number `json:"time"`
	Usage   *struct {
		InputOther         json.Number `json:"inputOther"`
		Output             json.Number `json:"output"`
		InputCacheRead     json.Number `json:"inputCacheRead"`
		InputCacheCreation json.Number `json:"inputCacheCreation"`
	} `json:"usage"`
}

var kimiCodeUsageMarker = []byte(`"usage.record"`)

// scanKimiCodeJournal reads complete records from byte offset from until
// the end of the file or budget bytes, and returns the usage records, the
// offset just past the last complete record read, and how many usage
// records were rejected. A torn trailing record is left for the next pass.
func scanKimiCodeJournal(ctx context.Context, f *os.File, from, budget int64) ([]kimiCodeUsage, int64, int, error) {
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, from, 0, err
	}
	r := bufio.NewReaderSize(f, 256<<10)
	var out []kimiCodeUsage
	rejected := 0
	lineStart := from
	var lineLen int64
	var long []byte
	over := false
	for n := 0; ; n++ {
		if n%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return out, lineStart, rejected, err
			}
		}
		if lineLen == 0 && lineStart-from >= budget {
			return out, lineStart, rejected, nil
		}
		chunk, err := r.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			lineLen += int64(len(chunk))
			if !over && len(long)+len(chunk) <= kimiCodeMaxLineBytes {
				long = append(long, chunk...)
			} else {
				over, long = true, nil
			}
			continue
		case errors.Is(err, io.EOF):
			return out, lineStart, rejected, nil
		case err != nil:
			return out, lineStart, rejected, err
		}
		lineLen += int64(len(chunk))
		if !over {
			line := chunk
			if long != nil {
				line = append(long, chunk...)
			}
			if u, ok, bad := decodeKimiCodeUsage(line); ok {
				out = append(out, u)
			} else if bad {
				rejected++
			}
		}
		lineStart += lineLen
		lineLen, long, over = 0, nil, false
	}
}

// decodeKimiCodeUsage decodes one usage.record line. ok is false for any
// other record and for a request that used no tokens; bad marks a
// usage.record with an invalid count.
func decodeKimiCodeUsage(line []byte) (u kimiCodeUsage, ok, bad bool) {
	if !bytes.Contains(line, kimiCodeUsageMarker) {
		return u, false, false
	}
	var rec kimiCodeRecord
	if json.Unmarshal(line, &rec) != nil || rec.Type != "usage.record" {
		return u, false, false
	}
	if rec.Usage == nil {
		return u, false, true
	}
	counts := []json.Number{rec.Usage.InputOther, rec.Usage.Output, rec.Usage.InputCacheRead, rec.Usage.InputCacheCreation}
	vals := make([]int64, len(counts))
	for i, c := range counts {
		if c == "" {
			continue // optional (inputCacheRead) or absent: 0
		}
		v, err := strconv.ParseInt(string(c), 10, 64)
		if err != nil || v < 0 || v > kimiCodeMaxTokens {
			return u, false, true
		}
		vals[i] = v
	}
	u.in, u.out, u.cacheR, u.cacheW = vals[0], vals[1], vals[2], vals[3]
	if u.in+u.out+u.cacheR+u.cacheW == 0 {
		return u, false, false // usage the provider did not report
	}
	u.model = rec.Model
	ms, err := strconv.ParseInt(string(rec.Time), 10, 64)
	if err == nil && ms > 0 && ms < 1e14 {
		u.ts = time.UnixMilli(ms)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{rec.AgentID, string(rec.Time), rec.Model, rec.Scope,
		strconv.FormatInt(u.in, 10), strconv.FormatInt(u.out, 10), strconv.FormatInt(u.cacheR, 10), strconv.FormatInt(u.cacheW, 10)}, "\x00")))
	u.key = "kimi-code:" + hex.EncodeToString(sum[:16])
	return u, true, false
}

// storeKimiCodeUsage writes one journal pass's records and its cursor in
// one transaction.
func storeKimiCodeUsage(store *Store, pricer *Pricer, ks KimiCodeSession, recs []kimiCodeUsage, cursorKey string, cur kimiCodeCursor) (imported, skipped int, err error) {
	tx, err := store.db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Write lock before the first read, as in importTranscriptUsage.
	if _, err := tx.Exec(`UPDATE cost_events SET id = id WHERE 0`); err != nil {
		return 0, 0, fmt.Errorf("begin: %w", err)
	}
	now := time.Now()
	for _, u := range recs {
		ts := u.ts
		if ts.IsZero() {
			ts = now
		}
		ok, err := store.UpsertUsageTx(tx, CostEvent{
			ID:               UsageEventID(ks.InstanceID, u.key, ""),
			SessionID:        ks.InstanceID,
			Timestamp:        ts,
			Model:            u.model,
			InputTokens:      u.in,
			OutputTokens:     u.out,
			CacheReadTokens:  u.cacheR,
			CacheWriteTokens: u.cacheW,
			CostMicrodollars: pricer.ComputeCost(u.model, u.in, u.out, u.cacheR, u.cacheW),
			MessageID:        u.key,
			HarnessSessionID: ks.SessionID,
			ProjectPath:      ks.ProjectPath,
			Source:           "transcript",
		})
		if err != nil {
			return 0, 0, fmt.Errorf("write event: %w", err)
		}
		if ok {
			imported++
		} else {
			skipped++
		}
	}
	raw, _ := json.Marshal(cur)
	if _, err := tx.Exec(`INSERT INTO metadata (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, cursorKey, string(raw)); err != nil {
		return 0, 0, fmt.Errorf("write cursor: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit: %w", err)
	}
	return imported, skipped, nil
}
