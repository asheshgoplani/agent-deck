package statedb

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Recall phase 1 (docs/recall.md): durable human intent about a session.
//
// Hints, tags and links live in state.db, not in the (future, disposable)
// recall.db index, because they are the one thing a rebuild cannot
// reproduce from transcripts. The tables are created with CREATE TABLE IF
// NOT EXISTS and SchemaVersion deliberately stays at 13: Migrate has no
// downgrade guard, so a bumped version would be rewritten back by every
// older binary that shares the database (other profiles, remote hosts).

// Hint scope kinds. An instance-scoped row is keyed by the agent-deck
// instance id and written at creation or by `session annotate`; a
// harness-session row is keyed by the harness's own conversation id and is
// only ever populated by the binding arbitration path.
const (
	HintScopeInstance       = "instance"
	HintScopeHarnessSession = "harness_session"
)

// Hint sources record who wrote a row, so a derived value never outranks a
// typed one when the recall index ranks on them.
const (
	HintSourceCLICreate = "cli_create"
	HintSourceAnnotate  = "annotate"
	HintSourceHook      = "hook"
	HintSourceConductor = "conductor"
	HintSourceFleet     = "fleet"
	HintSourceDerived   = "derived"
)

// SessionHint is one single-valued key for a scope. Setting the same key
// again replaces the value (UPSERT) and bumps Seq; it never duplicates.
type SessionHint struct {
	ScopeKind string `json:"scope_kind"`
	ScopeID   string `json:"scope_id"`
	Harness   string `json:"harness,omitempty"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	Seq       int    `json:"seq"`
	Source    string `json:"source"`
	Author    string `json:"author,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

// SessionTag is one multi-valued label for a scope, ordered by Seq.
type SessionTag struct {
	ScopeKind string `json:"scope_kind"`
	ScopeID   string `json:"scope_id"`
	Tag       string `json:"tag"`
	Seq       int    `json:"seq"`
	Source    string `json:"source"`
	CreatedAt int64  `json:"created_at"`
}

// SessionLink maps an agent-deck instance to a harness conversation id.
// Exactly one row per (session, harness) is authoritative at a time; earlier
// ids stay as history with Authoritative=false.
type SessionLink struct {
	SessionID     string `json:"session_id"`
	Harness       string `json:"harness"`
	NativeID      string `json:"native_id"`
	Host          string `json:"host,omitempty"`
	Authoritative bool   `json:"authoritative"`
	FirstSeen     int64  `json:"first_seen"`
	LastSeen      int64  `json:"last_seen"`
}

// recallSchemaStatements is the phase 1 state.db addition. Additive only;
// see the package comment above for why SchemaVersion does not move.
var recallSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS session_hints (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		scope_kind    TEXT NOT NULL,
		scope_id      TEXT NOT NULL,
		harness       TEXT NOT NULL DEFAULT '',
		key           TEXT NOT NULL,
		value         TEXT NOT NULL,
		seq           INTEGER NOT NULL DEFAULT 0,
		source        TEXT NOT NULL,
		author        TEXT NOT NULL DEFAULT '',
		created_at    INTEGER NOT NULL,
		superseded_at INTEGER NOT NULL DEFAULT 0,
		UNIQUE(scope_kind, scope_id, key)
	)`,
	`CREATE TABLE IF NOT EXISTS session_tags (
		scope_kind TEXT NOT NULL,
		scope_id   TEXT NOT NULL,
		tag        TEXT NOT NULL,
		seq        INTEGER NOT NULL DEFAULT 0,
		source     TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		deleted_at INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY(scope_kind, scope_id, tag)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_hints_scope ON session_hints(scope_kind, scope_id)`,
	`CREATE INDEX IF NOT EXISTS idx_hints_kv ON session_hints(key, value)`,
	`CREATE INDEX IF NOT EXISTS idx_tags_tag ON session_tags(tag)`,
	`CREATE TABLE IF NOT EXISTS session_links (
		session_id    TEXT NOT NULL,
		harness       TEXT NOT NULL,
		native_id     TEXT NOT NULL,
		host          TEXT NOT NULL DEFAULT '',
		authoritative INTEGER NOT NULL DEFAULT 0,
		first_seen    INTEGER NOT NULL,
		last_seen     INTEGER NOT NULL,
		PRIMARY KEY (session_id, harness, native_id)
	)`,
}

// migrateRecallTables creates the recall tables inside the Migrate transaction.
func migrateRecallTables(e execer) error {
	for _, stmt := range recallSchemaStatements {
		if _, err := e.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: create recall tables: %w", err)
		}
	}
	return nil
}

// execer is the subset of *sql.DB / *sql.Tx the helpers below need.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// execAffected runs one write under the busy retry and reports whether it
// touched any row, which is what the unset/remove/retract paths return.
func (s *StateDB) execAffected(query string, args ...any) (bool, error) {
	var n int64
	err := withBusyRetry(func() error {
		res, err := s.db.Exec(query, args...)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n > 0, err
}

// pruneOrphanedRecallRows removes the instance-scoped hints, tags and links
// whose instance row is gone. Called by every path that deletes instances.
// The predicate is "no matching instances row" rather than a caller-supplied
// id list, so it stays correct for the sweep's DELETE ... NOT IN as well as
// for single deletes.
func pruneOrphanedRecallRows(e execer) error {
	stmts := []string{
		`DELETE FROM session_hints WHERE scope_kind = '` + HintScopeInstance + `'
		   AND scope_id NOT IN (SELECT id FROM instances)`,
		`DELETE FROM session_tags WHERE scope_kind = '` + HintScopeInstance + `'
		   AND scope_id NOT IN (SELECT id FROM instances)`,
		`DELETE FROM session_links WHERE session_id NOT IN (SELECT id FROM instances)`,
		`DELETE FROM claude_statuslines WHERE session_id IS NOT NULL AND session_id NOT IN (SELECT id FROM instances)`,
	}
	for _, stmt := range stmts {
		if _, err := e.Exec(stmt); err != nil {
			return fmt.Errorf("statedb: prune recall rows: %w", err)
		}
	}
	return nil
}

func validHintScope(scopeKind, scopeID string) error {
	if scopeKind != HintScopeInstance && scopeKind != HintScopeHarnessSession {
		return fmt.Errorf("statedb: invalid hint scope kind %q", scopeKind)
	}
	if strings.TrimSpace(scopeID) == "" {
		return fmt.Errorf("statedb: empty hint scope id")
	}
	return nil
}

// validHintToken accepts the identifier shape hint keys and tags share: no
// whitespace, no '=' (the CLI splits key=value on it), non-empty.
func validHintToken(what, s string) error {
	if s == "" {
		return fmt.Errorf("statedb: empty %s", what)
	}
	if strings.ContainsAny(s, " \t\r\n=") {
		return fmt.Errorf("statedb: %s %q must not contain whitespace or '='", what, s)
	}
	return nil
}

// SetSessionHint writes one single-valued hint, replacing any existing value
// for the same (scope, key). Correcting ticket=SB-412 to SB-413 therefore
// yields one live row, not two; setting an unset key revives its row.
func (s *StateDB) SetSessionHint(scopeKind, scopeID, key, value, source, author string) error {
	if err := validHintScope(scopeKind, scopeID); err != nil {
		return err
	}
	if err := validHintToken("hint key", key); err != nil {
		return err
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("statedb: empty value for hint %q", key)
	}
	if source == "" {
		source = HintSourceAnnotate
	}
	return withBusyRetry(func() error {
		_, err := s.db.Exec(`
			INSERT INTO session_hints (scope_kind, scope_id, key, value, seq, source, author, created_at)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?)
			ON CONFLICT(scope_kind, scope_id, key) DO UPDATE SET
			  value = excluded.value,
			  seq = session_hints.seq + 1,
			  source = excluded.source,
			  author = excluded.author,
			  created_at = excluded.created_at,
			  superseded_at = 0`,
			scopeKind, scopeID, key, value, source, author, time.Now().Unix())
		return err
	})
}

// UnsetSessionHint soft-deletes one hint key, like RemoveSessionTag, so the
// recall change feed still sees the removal. Returns whether a live hint was
// removed.
func (s *StateDB) UnsetSessionHint(scopeKind, scopeID, key string) (bool, error) {
	if err := validHintScope(scopeKind, scopeID); err != nil {
		return false, err
	}
	return s.execAffected(`UPDATE session_hints SET superseded_at = ?
		WHERE scope_kind = ? AND scope_id = ? AND key = ? AND superseded_at = 0`,
		time.Now().Unix(), scopeKind, scopeID, key)
}

// ListSessionHints returns a scope's live hints ordered by key.
func (s *StateDB) ListSessionHints(scopeKind, scopeID string) ([]SessionHint, error) {
	rows, err := s.db.Query(`
		SELECT scope_kind, scope_id, harness, key, value, seq, source, author, created_at
		  FROM session_hints WHERE scope_kind = ? AND scope_id = ? AND superseded_at = 0 ORDER BY key`, scopeKind, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionHint
	for rows.Next() {
		var h SessionHint
		if err := rows.Scan(&h.ScopeKind, &h.ScopeID, &h.Harness, &h.Key, &h.Value, &h.Seq, &h.Source, &h.Author, &h.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// AddSessionTag adds one tag to a scope. Adding a tag that already exists is
// a no-op; adding one that was removed revives it at the end of the order.
func (s *StateDB) AddSessionTag(scopeKind, scopeID, tag, source string) error {
	if err := validHintScope(scopeKind, scopeID); err != nil {
		return err
	}
	if err := validHintToken("tag", tag); err != nil {
		return err
	}
	if source == "" {
		source = HintSourceAnnotate
	}
	return withBusyRetry(func() error {
		_, err := s.db.Exec(`
			INSERT INTO session_tags (scope_kind, scope_id, tag, seq, source, created_at, deleted_at)
			VALUES (?, ?, ?,
			  COALESCE((SELECT MAX(seq) + 1 FROM session_tags WHERE scope_kind = ? AND scope_id = ?), 0),
			  ?, ?, 0)
			ON CONFLICT(scope_kind, scope_id, tag) DO UPDATE SET
			  seq = CASE WHEN session_tags.deleted_at = 0 THEN session_tags.seq ELSE excluded.seq END,
			  source = CASE WHEN session_tags.deleted_at = 0 THEN session_tags.source ELSE excluded.source END,
			  created_at = CASE WHEN session_tags.deleted_at = 0 THEN session_tags.created_at ELSE excluded.created_at END,
			  deleted_at = 0`,
			scopeKind, scopeID, tag, scopeKind, scopeID, source, time.Now().Unix())
		return err
	})
}

// RemoveSessionTag soft-deletes one tag. Returns whether a live tag was removed.
func (s *StateDB) RemoveSessionTag(scopeKind, scopeID, tag string) (bool, error) {
	if err := validHintScope(scopeKind, scopeID); err != nil {
		return false, err
	}
	return s.execAffected(`UPDATE session_tags SET deleted_at = ?
		WHERE scope_kind = ? AND scope_id = ? AND tag = ? AND deleted_at = 0`,
		time.Now().Unix(), scopeKind, scopeID, tag)
}

// ListSessionTags returns a scope's live tags in insertion order.
func (s *StateDB) ListSessionTags(scopeKind, scopeID string) ([]SessionTag, error) {
	rows, err := s.db.Query(`
		SELECT scope_kind, scope_id, tag, seq, source, created_at
		  FROM session_tags WHERE scope_kind = ? AND scope_id = ? AND deleted_at = 0 ORDER BY seq, tag`,
		scopeKind, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionTag
	for rows.Next() {
		var t SessionTag
		if err := rows.Scan(&t.ScopeKind, &t.ScopeID, &t.Tag, &t.Seq, &t.Source, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// InstanceAnnotations is every instance-scoped hint and live tag for one
// session, as read in bulk by ListInstanceAnnotations.
type InstanceAnnotations struct {
	Hints map[string]string
	Tags  []string
}

// ListInstanceAnnotations returns the hints and live tags of every
// instance-scoped row, keyed by instance id. It is the bulk form of
// ListSessionHints + ListSessionTags for surfaces that render the whole
// fleet at once (the web menu), so they issue two queries instead of two
// per session. Instances with neither hints nor tags are absent.
func (s *StateDB) ListInstanceAnnotations() (map[string]*InstanceAnnotations, error) {
	out := map[string]*InstanceAnnotations{}
	get := func(id string) *InstanceAnnotations {
		a := out[id]
		if a == nil {
			a = &InstanceAnnotations{}
			out[id] = a
		}
		return a
	}

	hintRows, err := s.db.Query(`
		SELECT scope_id, key, value FROM session_hints
		 WHERE scope_kind = ? AND superseded_at = 0 ORDER BY scope_id, key`, HintScopeInstance)
	if err != nil {
		return nil, err
	}
	defer hintRows.Close()
	for hintRows.Next() {
		var id, key, value string
		if err := hintRows.Scan(&id, &key, &value); err != nil {
			return nil, err
		}
		a := get(id)
		if a.Hints == nil {
			a.Hints = map[string]string{}
		}
		a.Hints[key] = value
	}
	if err := hintRows.Err(); err != nil {
		return nil, err
	}

	tagRows, err := s.db.Query(`
		SELECT scope_id, tag FROM session_tags
		 WHERE scope_kind = ? AND deleted_at = 0 ORDER BY scope_id, seq, tag`, HintScopeInstance)
	if err != nil {
		return nil, err
	}
	defer tagRows.Close()
	for tagRows.Next() {
		var id, tag string
		if err := tagRows.Scan(&id, &tag); err != nil {
			return nil, err
		}
		a := get(id)
		a.Tags = append(a.Tags, tag)
	}
	return out, tagRows.Err()
}

// sessionLinkLastSeenThrottle bounds how often an unchanged session_links row
// bumps last_seen (seconds). Issue #3414: unconditional DO UPDATE SET last_seen
// turned every 1-2s daemon confirmation into a WAL frame + fsync even when the
// link was byte-identical. Genuine changes (new link, authority change, host
// change) still write immediately.
const sessionLinkLastSeenThrottle = 60

// UpsertSessionLink records that instance sessionID is (or was) the harness
// conversation nativeID. With authoritative=true every other native id for
// the same (session, harness) is demoted, so at most one row is current.
func (s *StateDB) UpsertSessionLink(sessionID, harness, nativeID, host string, authoritative bool) error {
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := upsertSessionLink(tx, sessionID, harness, nativeID, host, authoritative, time.Now()); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func upsertSessionLink(e execer, sessionID, harness, nativeID, host string, authoritative bool, seen time.Time) error {
	if sessionID == "" || harness == "" || nativeID == "" {
		return fmt.Errorf("statedb: session link needs session, harness and native id")
	}
	if seen.IsZero() {
		seen = time.Now()
	}
	at := seen.Unix()
	auth := 0
	if authoritative {
		auth = 1
		if _, err := e.Exec(`UPDATE session_links SET authoritative = 0
			WHERE session_id = ? AND harness = ? AND native_id <> ? AND authoritative <> 0`, sessionID, harness, nativeID); err != nil {
			return err
		}
	}
	_, err := e.Exec(`
		INSERT INTO session_links (session_id, harness, native_id, host, authoritative, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, harness, native_id) DO UPDATE SET
		  last_seen = CASE WHEN excluded.last_seen > session_links.last_seen THEN excluded.last_seen ELSE session_links.last_seen END,
		  authoritative = excluded.authoritative,
		  host = CASE WHEN excluded.host = '' THEN session_links.host ELSE excluded.host END
		WHERE session_links.authoritative <> excluded.authoritative
		   OR (excluded.host <> '' AND session_links.host <> excluded.host)
		   OR excluded.last_seen >= session_links.last_seen + ?`,
		sessionID, harness, nativeID, host, auth, at, at, sessionLinkLastSeenThrottle)
	return err
}

// demoteSessionLinks clears authority for every link of an instance (all
// harnesses). Used when a binding is cleared without a replacement.
func demoteSessionLinks(e execer, sessionID string) error {
	_, err := e.Exec(`UPDATE session_links SET authoritative = 0 WHERE session_id = ? AND authoritative <> 0`, sessionID)
	return err
}

// RetractSessionLink removes the link for a candidate the adoption
// arbitration rejected. Returns whether a row existed.
func (s *StateDB) RetractSessionLink(sessionID, harness, nativeID string) (bool, error) {
	return s.execAffected(`DELETE FROM session_links WHERE session_id = ? AND harness = ? AND native_id = ?`,
		sessionID, harness, nativeID)
}

// ListSessionLinks returns every recorded harness conversation id for an
// instance, authoritative first, then most recently seen.
func (s *StateDB) ListSessionLinks(sessionID string) ([]SessionLink, error) {
	rows, err := s.db.Query(`
		SELECT session_id, harness, native_id, host, authoritative, first_seen, last_seen
		  FROM session_links WHERE session_id = ?
		 ORDER BY authoritative DESC, last_seen DESC, native_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionLink
	for rows.Next() {
		var l SessionLink
		var auth int
		if err := rows.Scan(&l.SessionID, &l.Harness, &l.NativeID, &l.Host, &auth, &l.FirstSeen, &l.LastSeen); err != nil {
			return nil, err
		}
		l.Authoritative = auth != 0
		out = append(out, l)
	}
	return out, rows.Err()
}

// AuthoritativeLinkOwner returns the instance an authoritative link binds
// to a harness conversation id ("" when none). The recall index binds
// session.deck_id only through this, never by working directory.
func (s *StateDB) AuthoritativeLinkOwner(harness, nativeID string) (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT session_id FROM session_links WHERE harness = ? AND native_id = ? AND authoritative = 1
		ORDER BY last_seen DESC LIMIT 1`, harness, nativeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// HarnessRef names one harness conversation.
type HarnessRef struct {
	Harness  string
	NativeID string
}

// RecallChangedRefs returns the harness conversations whose hints, tags or
// authoritative link were written or removed at or after since (unix
// seconds): the recall sweep re-projects exactly those cards instead of all
// of them.
// Rows scoped on the conversation id carry no harness (nothing writes the
// column yet), so their Harness is "" and means "any harness".
func (s *StateDB) RecallChangedRefs(since int64) ([]HarnessRef, error) {
	rows, err := s.db.Query(`
		SELECT DISTINCT l.harness, l.native_id FROM session_links l
		 WHERE l.authoritative = 1 AND (l.last_seen >= ?
		    OR EXISTS (SELECT 1 FROM session_hints h WHERE h.scope_kind = ? AND h.scope_id = l.session_id AND (h.created_at >= ? OR h.superseded_at >= ?))
		    OR EXISTS (SELECT 1 FROM session_tags t WHERE t.scope_kind = ? AND t.scope_id = l.session_id AND (t.created_at >= ? OR t.deleted_at >= ?)))
		UNION
		SELECT DISTINCT h.harness, h.scope_id FROM session_hints h WHERE h.scope_kind = ? AND (h.created_at >= ? OR h.superseded_at >= ?)
		UNION
		SELECT DISTINCT '', t.scope_id FROM session_tags t WHERE t.scope_kind = ? AND (t.created_at >= ? OR t.deleted_at >= ?)`,
		since, HintScopeInstance, since, since, HintScopeInstance, since, since, HintScopeHarnessSession, since, since, HintScopeHarnessSession, since, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HarnessRef
	for rows.Next() {
		var r HarnessRef
		if err := rows.Scan(&r.Harness, &r.NativeID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
