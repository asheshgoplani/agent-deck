package costs

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
	"github.com/google/uuid"
)

// Usage extraction is the recall Claude reader's (internal/recall/reader): the
// transcript is decoded once, with the same decoder that indexes its text, and
// the usage records land here. `costs sync` (SyncAllTranscripts, scan_all.go)
// still works without the index (it walks the transcripts itself), and a recall
// backfill or sweep hands the same events to ImportUsage for every conversation
// bound to a deck session, so a 4 GB corpus is not read a second time for
// costs.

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
