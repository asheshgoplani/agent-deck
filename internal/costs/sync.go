package costs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/google/uuid"
)

// Usage extraction is the recall Claude reader's (internal/recall/reader):
// the transcript is decoded once, with the same decoder that indexes its
// text, and the usage records land here. `costs sync` still works without
// the index (it walks the transcript itself), and a recall backfill or
// sweep hands the same events to ImportUsage for every conversation bound
// to a deck session, so a 4 GB corpus is not read a second time for costs.

// SyncResult holds the result of a historical sync operation.
type SyncResult struct {
	SessionsScanned int
	EventsImported  int
	EventsSkipped   int
	// EventsRejected counts usage records refused as malformed (a negative,
	// fractional or implausibly large token count).
	EventsRejected int
	Errors         []string
}

// SyncSession holds the info needed to locate a session's transcript.
type SyncSession struct {
	InstanceID      string
	ClaudeSessionID string
	ProjectPath     string
	Tool            string
}

// SyncFromTranscripts reads historical usage from Claude transcript files
// and backfills cost_events for managed sessions.
func SyncFromTranscripts(store *Store, pricer *Pricer, sessions []SyncSession) SyncResult {
	var result SyncResult

	claudeDir, err := sandboxguard.HomeJoin("Claude config dir (~/.claude)", ".claude")
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("get home dir: %v", err))
		return result
	}
	// Sessions of an account slot keep their transcripts in that slot's
	// config dir (~/.claude-<slot>, CLAUDE_CONFIG_DIR), not in ~/.claude:
	// looking only in ~/.claude found none of them.
	configured := []string{claudeDir}
	if env := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); env != "" {
		configured = append(configured, env)
	}
	roots := DiscoverClaudeRoots(filepath.Dir(claudeDir), configured)

	importer := NewUsageImporter(store, pricer)
	for _, sess := range sessions {
		if sess.Tool != "claude" || sess.ClaudeSessionID == "" {
			continue
		}

		// ~/<config dir>/projects/<slugified-path>/<session-id>.jsonl
		sluggedPath := slugifyProjectPath(sess.ProjectPath)
		transcriptPath := ""
		for _, root := range roots {
			p := filepath.Join(root.Dir, "projects", sluggedPath, sess.ClaudeSessionID+".jsonl")
			if _, err := os.Stat(p); err == nil {
				transcriptPath = p
				break
			}
		}
		result.SessionsScanned++
		if transcriptPath == "" {
			continue
		}

		events, err := reader.ScanClaudeUsage(context.Background(), transcriptPath)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("scan %s: %v", transcriptPath, err))
		}
		imported, skipped, errs := importer.Import(sess.InstanceID, events)
		result.EventsImported += imported
		result.EventsSkipped += skipped
		result.Errors = append(result.Errors, errs...)
	}

	return result
}

// UsageImporter writes reader usage events as cost_events, deduplicated on
// the record uuid so a re-run (or a recall sweep after a `costs sync`)
// never double counts.
type UsageImporter struct {
	store    *Store
	pricer   *Pricer
	existing map[string]bool
}

// NewUsageImporter returns an importer over store.
func NewUsageImporter(store *Store, pricer *Pricer) *UsageImporter {
	return &UsageImporter{store: store, pricer: pricer, existing: map[string]bool{}}
}

// Import writes the events of one deck session. It returns how many were
// imported, how many already existed, and the write errors.
func (u *UsageImporter) Import(instanceID string, events []reader.Usage) (imported, skipped int, errs []string) {
	for _, ev := range events {
		if ev.In == 0 && ev.Out == 0 {
			continue
		}
		key := ev.UUID
		if key == "" {
			key = uuid.NewString()
		}
		// A Claude message is several records (one per content block) that
		// repeat its usage: count it once, under its message id. legacyKey is
		// the per-record id earlier versions stored.
		dedupKey := fmt.Sprintf("%s_%s", instanceID, key)
		legacyKey := ""
		if ev.MessageID != "" {
			legacyKey = dedupKey
			dedupKey = UsageEventID(instanceID, ev.MessageID, ev.UUID)
		}
		if u.existing[dedupKey] {
			u.dropLegacy(legacyKey, dedupKey)
			skipped++
			continue
		}
		var count int
		if err := u.store.db.QueryRow("SELECT COUNT(*) FROM cost_events WHERE id = ?", dedupKey).Scan(&count); err != nil {
			continue
		}
		if count > 0 {
			u.dropLegacy(legacyKey, dedupKey)
			skipped++
			u.existing[dedupKey] = true
			continue
		}
		if legacyKey != "" {
			// A row stored per record by an earlier version becomes the
			// message's one row; later records of the message drop theirs.
			res, err := u.store.db.Exec("UPDATE cost_events SET id = ? WHERE id = ?", dedupKey, legacyKey)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					skipped++
					u.existing[dedupKey] = true
					continue
				}
			}
		}
		ts := ev.TS
		if ts.IsZero() {
			ts = time.Now()
		}
		costEvent := CostEvent{
			ID:               dedupKey,
			SessionID:        instanceID,
			Timestamp:        ts,
			Model:            ev.Model,
			InputTokens:      ev.In,
			OutputTokens:     ev.Out,
			CacheReadTokens:  ev.CacheR,
			CacheWriteTokens: ev.CacheW,
			CostMicrodollars: u.pricer.ComputeCost(ev.Model, ev.In, ev.Out, ev.CacheR, ev.CacheW),
			MessageID:        ev.MessageID,
			HarnessSessionID: ev.SessionID,
			ProjectPath:      ev.CWD,
			Source:           "transcript",
		}
		// A transcript scan of every account may already hold this message
		// under its own id: keep that row instead of failing on message_id.
		wrote, err := u.store.UpsertUsageTx(nil, costEvent)
		if err != nil {
			errs = append(errs, fmt.Sprintf("write event: %v", err))
			continue
		}
		if !wrote {
			skipped++
			u.existing[dedupKey] = true
			continue
		}
		u.existing[dedupKey] = true
		imported++
	}
	return imported, skipped, errs
}

// dropLegacy deletes the per-record row an earlier version stored for a
// record of a message that is already counted under its message id. The
// transcript names the record, so the match is exact.
func (u *UsageImporter) dropLegacy(legacyKey, dedupKey string) {
	if legacyKey != "" && legacyKey != dedupKey {
		_, _ = u.store.db.Exec("DELETE FROM cost_events WHERE id = ?", legacyKey)
	}
}

// UsageEventID is the cost_events id of one usage record: "<instance>_<message
// id>" when the format has message ids (Claude), so the records of one message
// and the Stop hook's copy of it share one row; else "<instance>_<record uuid>".
func UsageEventID(instanceID, messageID, recordUUID string) string {
	if messageID != "" {
		return fmt.Sprintf("%s_%s", instanceID, messageID)
	}
	return fmt.Sprintf("%s_%s", instanceID, recordUUID)
}

// Usage implements the recall ingest UsageSink: the sweep hands over the
// usage of every conversation bound to a deck session.
func (u *UsageImporter) Usage(instanceID string, events []reader.Usage) error {
	_, _, errs := u.Import(instanceID, events)
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// slugifyProjectPath converts a project path to Claude's directory slug format.
// /home/user/Documents/Projects/foo -> -home-user-Documents-Projects-foo
// Claude replaces / with - and also . with -, and trims trailing slashes.
func slugifyProjectPath(projectPath string) string {
	projectPath = strings.TrimRight(projectPath, "/")
	slug := strings.ReplaceAll(projectPath, "/", "-")
	slug = strings.ReplaceAll(slug, ".", "-")
	return slug
}
