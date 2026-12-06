package costs

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
)

// ClaudeRoot is one Claude config dir whose projects/ holds transcripts,
// and the account slot it stands for.
type ClaudeRoot struct {
	Dir     string
	Account string
}

// AccountForConfigDir names the account slot of a Claude config dir:
// ~/.claude is "default", ~/.claude-<slot> is "<slot>", anything else its
// base name.
func AccountForConfigDir(dir string) string {
	base := filepath.Base(filepath.Clean(dir))
	switch {
	case base == ".claude":
		return "default"
	case strings.HasPrefix(base, ".claude-"):
		return strings.TrimPrefix(base, ".claude-")
	}
	return strings.TrimPrefix(base, ".")
}

// AccountForConfigDirIn names the account of a Claude config dir like
// AccountForConfigDir, except that a dir a configured account slot owns
// (slots maps the cleaned dir to the slot name) is named after the slot:
// [profiles.team.claude] config_dir = "~/teamdir" is "team", as stats and
// sessions call it, not "teamdir".
func AccountForConfigDirIn(dir string, slots map[string]string) string {
	if name := slots[filepath.Clean(dir)]; name != "" {
		return name
	}
	return AccountForConfigDir(dir)
}

// AccountForTranscript names the account of a transcript at
// <configdir>/projects/<slug>/<id>.jsonl (or deeper, for subagents), or ""
// when the path has no projects/ segment.
func AccountForTranscript(path string) string {
	return AccountForTranscriptIn(path, nil)
}

// AccountForTranscriptIn is AccountForTranscript with the configured slot
// names of AccountForConfigDirIn.
func AccountForTranscriptIn(path string, slots map[string]string) string {
	clean := filepath.Clean(path)
	for dir := filepath.Dir(clean); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "projects" {
			return AccountForConfigDirIn(filepath.Dir(dir), slots)
		}
	}
	return ""
}

// NameClaudeRoots renames each root after the configured slot that owns
// its dir (see AccountForConfigDirIn).
func NameClaudeRoots(roots []ClaudeRoot, slots map[string]string) []ClaudeRoot {
	for i := range roots {
		roots[i].Account = AccountForConfigDirIn(roots[i].Dir, slots)
	}
	return roots
}

// LegacyAccountAliases maps the account name an older version stored for
// a configured slot's dir (its base name, see AccountForConfigDir) to the
// slot name, where the two differ. A legacy name that is itself a slot
// name, or that two slots share, is left alone: its rows cannot be told
// apart.
func LegacyAccountAliases(slots map[string]string) map[string]string {
	names := map[string]bool{}
	for _, name := range slots {
		names[name] = true
	}
	out := map[string]string{}
	ambiguous := map[string]bool{}
	for dir, name := range slots {
		legacy := AccountForConfigDir(dir)
		if legacy == name || names[legacy] || ambiguous[legacy] {
			continue
		}
		if prev, ok := out[legacy]; ok && prev != name {
			delete(out, legacy)
			ambiguous[legacy] = true
			continue
		}
		out[legacy] = name
	}
	return out
}

// MergeAccountAliases folds rows keyed by a legacy account name into the
// row of the name it maps to, in UsageBy's order. Session counts are
// added, so a conversation with rows under both names counts twice.
func MergeAccountAliases(rows []UsageTotal, aliases map[string]string) []UsageTotal {
	if len(aliases) == 0 {
		return rows
	}
	byKey := map[string]*UsageTotal{}
	var keys []string
	for _, r := range rows {
		if to, ok := aliases[r.Key]; ok {
			r.Key = to
		}
		t := byKey[r.Key]
		if t == nil {
			c := r
			byKey[r.Key] = &c
			keys = append(keys, r.Key)
			continue
		}
		t.InputTokens += r.InputTokens
		t.OutputTokens += r.OutputTokens
		t.CacheReadTokens += r.CacheReadTokens
		t.CacheWriteTokens += r.CacheWriteTokens
		t.Messages += r.Messages
		t.CostMicrodollars += r.CostMicrodollars
		t.UnpricedTokens += r.UnpricedTokens
		t.Sessions += r.Sessions
	}
	out := make([]UsageTotal, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	sortUsage(out)
	return out
}

// DiscoverClaudeRoots returns the Claude config dirs to scan: the
// configured ones plus every ~/.claude and ~/.claude-* under home that has
// a projects/ dir. Account slots usually live in ~/.claude-<slot> without
// being named in config.toml (a login made with CLAUDE_CONFIG_DIR alone),
// and their usage is real spend. Dirs whose projects/ resolves to one
// already listed (a worker home that links back) are skipped.
func DiscoverClaudeRoots(home string, configured []string) []ClaudeRoot {
	var candidates []string
	candidates = append(candidates, configured...)
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".claude"))
		if matches, err := filepath.Glob(filepath.Join(home, ".claude-*")); err == nil {
			sort.Strings(matches)
			candidates = append(candidates, matches...)
		}
	}
	seen := map[string]int{} // real projects path -> index in roots
	linked := map[int]bool{} // roots whose projects/ is a symlink
	var roots []ClaudeRoot
	for _, dir := range candidates {
		dir = strings.TrimSpace(dir)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		dir = filepath.Clean(dir)
		projects := filepath.Join(dir, "projects")
		fi, err := os.Stat(projects)
		if err != nil || !fi.IsDir() {
			continue
		}
		real, err := filepath.EvalSymlinks(projects)
		if err != nil {
			real = projects
		}
		isLink := false
		if lfi, err := os.Lstat(projects); err == nil && lfi.Mode()&os.ModeSymlink != 0 {
			isLink = true
		}
		root := ClaudeRoot{Dir: dir, Account: AccountForConfigDir(dir)}
		if i, ok := seen[real]; ok {
			// The dir that owns projects/ names the account, not a
			// worker home that links to it.
			if linked[i] && !isLink {
				roots[i] = root
				linked[i] = false
			}
			continue
		}
		seen[real] = len(roots)
		linked[len(roots)] = isLink
		roots = append(roots, root)
	}
	return roots
}

// SyncAllOptions tunes SyncAllTranscripts.
type SyncAllOptions struct {
	// Since skips transcript files not modified at or after it (zero: all).
	Since time.Time
	// Instances maps a Claude session id to the deck instance that owns
	// it, so a deck session's turns keep its id. Unmapped conversations are
	// stored under "claude:<session id>".
	Instances map[string]string
}

// SyncAllTranscripts records the token use of every Claude transcript
// under roots (main chain and subagents), deck session or not. It reads
// transcripts only. Each API message is stored once (message_id), so a
// re-run, a forked transcript or a hook row of the same turn adds nothing.
func SyncAllTranscripts(ctx context.Context, store *Store, pricer *Pricer, roots []ClaudeRoot, opts SyncAllOptions) SyncResult {
	var result SyncResult
	for _, root := range roots {
		projects := filepath.Join(root.Dir, "projects")
		dirs, err := os.ReadDir(projects)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("read %s: %v", projects, err))
			continue
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(projects, d.Name()))
			if err != nil {
				continue
			}
			for _, f := range files {
				if err := ctx.Err(); err != nil {
					result.Errors = append(result.Errors, err.Error())
					return result
				}
				name := f.Name()
				path := filepath.Join(projects, d.Name(), name)
				var scan func() ([]reader.Usage, error)
				switch {
				case f.Type()&fs.ModeSymlink != 0:
					continue // never follow a link out of the config dir
				case f.Type().IsRegular() && filepath.Ext(name) == ".jsonl":
					if !opts.Since.IsZero() && !touchedSince(path, opts.Since) {
						continue
					}
					scan = func() ([]reader.Usage, error) { return reader.ScanClaudeUsage(ctx, path) }
				case f.IsDir():
					// Subagents of a session whose main transcript is gone.
					if _, err := os.Stat(path + ".jsonl"); err == nil {
						continue // read with its main transcript
					}
					if _, err := os.Stat(filepath.Join(path, "subagents")); err != nil {
						continue
					}
					if !opts.Since.IsZero() && !touchedSince(path+".jsonl", opts.Since) {
						continue
					}
					scan = func() ([]reader.Usage, error) { return reader.ScanClaudeSubagentUsage(ctx, path) }
				default:
					continue
				}
				result.SessionsScanned++
				events, err := scan()
				if err != nil {
					result.Errors = append(result.Errors, fmt.Sprintf("scan %s: %v", path, err))
				}
				imported, skipped, errs := importTranscriptUsage(store, pricer, root.Account, opts.Instances, events)
				result.EventsImported += imported
				result.EventsSkipped += skipped
				result.Errors = append(result.Errors, errs...)
			}
		}
	}
	return result
}

// touchedSince reports whether the transcript or anything under its
// subagents/ dir (nested workflow agents included) changed at or after since.
func touchedSince(path string, since time.Time) bool {
	if fi, err := os.Stat(path); err == nil && !fi.ModTime().Before(since) {
		return true
	}
	found := false
	sub := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	_ = filepath.WalkDir(sub, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipDir
		}
		if fi, ierr := d.Info(); ierr == nil && !fi.ModTime().Before(since) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// importTranscriptUsage writes one transcript's usage in one transaction.
func importTranscriptUsage(store *Store, pricer *Pricer, account string, instances map[string]string, events []reader.Usage) (imported, skipped int, errs []string) {
	if len(events) == 0 {
		return 0, 0, nil
	}
	tx, err := store.db.Begin()
	if err != nil {
		return 0, 0, []string{fmt.Sprintf("begin: %v", err)}
	}
	defer func() { _ = tx.Rollback() }()
	seen := map[string]bool{}
	for _, ev := range events {
		if ev.In == 0 && ev.Out == 0 {
			continue
		}
		if ev.MessageID == "" && ev.UUID == "" {
			continue // no stable key: a re-run would count it again
		}
		dedup := ev.MessageID
		if dedup == "" {
			dedup = ev.UUID
		}
		if seen[dedup] {
			continue // later content blocks repeat the message's usage
		}
		seen[dedup] = true
		sessionKey := instances[ev.SessionID]
		if sessionKey == "" {
			sessionKey = "claude:" + ev.SessionID
		}
		ts := ev.TS
		if ts.IsZero() {
			ts = time.Now()
		}
		ok, err := store.UpsertUsageTx(tx, CostEvent{
			ID:               UsageEventID(sessionKey, ev.MessageID, ev.UUID),
			SessionID:        sessionKey,
			Timestamp:        ts,
			Model:            ev.Model,
			InputTokens:      ev.In,
			OutputTokens:     ev.Out,
			CacheReadTokens:  ev.CacheR,
			CacheWriteTokens: ev.CacheW,
			CostMicrodollars: pricer.ComputeCost(ev.Model, ev.In, ev.Out, ev.CacheR, ev.CacheW),
			MessageID:        ev.MessageID,
			HarnessSessionID: ev.SessionID,
			ProjectPath:      ev.CWD,
			Account:          account,
			Source:           "transcript",
		})
		switch {
		case err != nil:
			errs = append(errs, fmt.Sprintf("write event: %v", err))
		case ok:
			imported++
		default:
			skipped++
		}
	}
	if err := tx.Commit(); err != nil && err != sql.ErrTxDone {
		return 0, 0, append(errs, fmt.Sprintf("commit: %v", err))
	}
	return imported, skipped, errs
}

// ClaudeSessionOwners maps each Claude session id recorded on a deck
// instance (instances.tool_data.claude_session_id) to the instance id.
func (s *Store) ClaudeSessionOwners() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT id, COALESCE(json_extract(tool_data, '$.claude_session_id'), '')
		FROM instances WHERE tool = 'claude' AND json_valid(tool_data)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id, sid string
		if err := rows.Scan(&id, &sid); err != nil {
			return nil, err
		}
		if sid != "" {
			out[sid] = id
		}
	}
	return out, rows.Err()
}

// lastSyncKey is the metadata key of the last completed background sync.
const lastSyncKey = "costs_transcript_sync_at"

// LastSync returns when a background sync last completed (any process
// sharing this database), or zero.
func (s *Store) LastSync() time.Time {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM metadata WHERE key = ?`, lastSyncKey).Scan(&v); err != nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

func (s *Store) setLastSync(t time.Time) {
	_, _ = s.db.Exec(`INSERT INTO metadata (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, lastSyncKey, t.UTC().Format(time.RFC3339))
}

// syncSince is where a background run starts: an hour before the last
// completed run (any process), never further back than maxLookback.
func syncSince(last, now time.Time, maxLookback time.Duration) time.Time {
	floor := now.Add(-maxLookback)
	if last.IsZero() {
		return floor
	}
	if since := last.Add(-time.Hour); since.After(floor) {
		return since
	}
	return floor
}

// RunBackgroundSync records new transcript usage every interval (first run
// after delay) until ctx ends. Each run reads the transcripts changed since
// an hour before the last completed run of any process sharing the
// database (a TUI and a web server do not both catch up), and at most
// maxLookback back, so a deck that was down for days catches up once.
// roots is called per run so a new account slot is picked up.
func RunBackgroundSync(ctx context.Context, store *Store, pricer *Pricer, roots func() []ClaudeRoot, delay, interval, maxLookback time.Duration) {
	if interval <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		start := time.Now()
		owners, _ := store.ClaudeSessionOwners()
		res := SyncAllTranscripts(ctx, store, pricer, roots(), SyncAllOptions{Since: syncSince(store.LastSync(), start, maxLookback), Instances: owners})
		// A run with errors (a busy database, an unreadable file) keeps the
		// old start, so the next run reads those files again.
		if ctx.Err() == nil && len(res.Errors) == 0 {
			store.setLastSync(start)
		}
		timer.Reset(interval)
	}
}
