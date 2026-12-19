package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"al.essio.dev/pkg/shellescape"
	"github.com/google/uuid"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/shellwords"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

const (
	toolDataAntigravitySessionIDKey  = "antigravity_session_id"
	toolDataAntigravityDetectedAtKey = "antigravity_detected_at"

	antigravityScanMinInterval = 2 * time.Second
	antigravityStartupTimeSkew = 5 * time.Second
	// antigravityMetadataMaxBytes caps how much of the CLI's metadata cache a
	// scan reads. A large file must not stall every status pass.
	antigravityMetadataMaxBytes = 8 << 20
	// antigravityForkChildTimeout bounds how long a fork with an initial
	// message waits for the child conversation to appear before giving up.
	antigravityForkChildTimeout = 20 * time.Second
	// antigravityForkReadyTimeout bounds the wait for the composer before
	// /fork, so a fork on a sign-in or trust screen cannot hold a web
	// mutation lock for the full launch readiness budget.
	antigravityForkReadyTimeout = 90 * time.Second
	// AntigravityConfirmWait leaves room for the two workspace sightings a
	// binding requires (antigravityScanMinInterval apart) plus the final poll.
	AntigravityConfirmWait           = antigravityScanMinInterval + 4*time.Second
	toolDataAntigravityForkParentKey = "antigravity_fork_parent_id"
	// toolDataAntigravitySpawnKnownKey lists the workspace conversations that
	// existed when an unbound session spawned agy (#3622).
	toolDataAntigravitySpawnKnownKey = "antigravity_spawn_known_ids"
	// antigravitySpawnKnownMax bounds the persisted pre-spawn snapshot.
	antigravitySpawnKnownMax = 4096
)

var antigravitySessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)

// applyAntigravitySessionID merges the Antigravity CLI conversation
// id and detection timestamp into the tool_data extras zone.
//
// An empty sessionID with intentionalClear=false omits the keys so
// MergeToolDataExtras carries forward any stored binding written by another
// process. An intentional clear writes explicit empty/zero values so sticky
// merge clears the stored binding.
func applyAntigravitySessionID(m toolDataFields, sessionID string, detectedAt time.Time, intentionalClear bool) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" && !intentionalClear {
		return false
	}
	if sessionID == "" {
		m[toolDataAntigravitySessionIDKey] = json.RawMessage(`""`)
		m[toolDataAntigravityDetectedAtKey] = json.RawMessage(`0`)
		return true
	}
	rawID, err := json.Marshal(sessionID)
	if err != nil {
		return false
	}
	m[toolDataAntigravitySessionIDKey] = rawID
	if !detectedAt.IsZero() {
		if rawAt, err := json.Marshal(detectedAt.Unix()); err == nil {
			m[toolDataAntigravityDetectedAtKey] = rawAt
		}
	}
	return true
}

func stripAntigravityClearFromToolData(td json.RawMessage) json.RawMessage {
	if len(td) == 0 {
		return td
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(td, &m); err != nil {
		return td
	}
	delete(m, toolDataAntigravitySessionIDKey)
	delete(m, toolDataAntigravityDetectedAtKey)
	out, err := json.Marshal(m)
	if err != nil {
		return td
	}
	return out
}

// ReadAntigravitySessionIDFromToolData returns the recorded Antigravity CLI
// conversation id, or "" if none is stored.
func ReadAntigravitySessionIDFromToolData(td json.RawMessage) string {
	if len(td) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(td, &m); err != nil {
		return ""
	}
	var id string
	if err := json.Unmarshal(m[toolDataAntigravitySessionIDKey], &id); err != nil {
		return ""
	}
	return strings.TrimSpace(id)
}

func readAntigravityBindingRevision(td json.RawMessage) string {
	var binding struct {
		Revision string `json:"antigravity_binding_revision"`
	}
	_ = json.Unmarshal(td, &binding)
	return binding.Revision
}

// ReadAntigravityDetectedAtFromToolData returns when the Antigravity
// conversation id was recorded, or zero.
func ReadAntigravityDetectedAtFromToolData(td json.RawMessage) time.Time {
	if len(td) == 0 {
		return time.Time{}
	}
	var blob struct {
		At int64 `json:"antigravity_detected_at"`
	}
	if json.Unmarshal(td, &blob) != nil || blob.At == 0 {
		return time.Time{}
	}
	return time.Unix(blob.At, 0).UTC()
}

// applyAntigravityForkParent records the conversation a forked child
// started from until it binds its own, so a reload during the /fork transition
// still excludes the parent. An empty parent leaves the blob untouched: the
// value is tiny and is ignored once a binding exists.
func applyAntigravityForkParent(m toolDataFields, parentID string) bool {
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		return false
	}
	raw, err := json.Marshal(parentID)
	if err != nil {
		return false
	}
	m[toolDataAntigravityForkParentKey] = raw
	return true
}

// antigravityForkParentForLoad applies a stored fork exclusion only while the
// session is still unbound; once it has its own ID the exclusion is stale.
func antigravityForkParentForLoad(boundID, parentID string) string {
	if strings.TrimSpace(boundID) != "" {
		return ""
	}
	return strings.TrimSpace(parentID)
}

// ReadAntigravityForkParentFromToolData returns the parent conversation a fork
// excludes, or "".
func ReadAntigravityForkParentFromToolData(td json.RawMessage) string {
	if len(td) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(td, &m); err != nil {
		return ""
	}
	var id string
	if err := json.Unmarshal(m[toolDataAntigravityForkParentKey], &id); err != nil {
		return ""
	}
	return strings.TrimSpace(id)
}

// antigravitySpawnUnknown is the snapshot entry that says the pre-spawn
// snapshot could not be taken (an unreadable data dir, or more conversations
// than antigravitySpawnKnownMax). It is not a valid conversation ID. A session
// whose snapshot is unknown is never bound by a disk scan or a hook: it stays
// unbound and visible (#3622).
const antigravitySpawnUnknown = "*"

// applyAntigravitySpawnKnown records the conversations that already existed
// when an unbound session spawned agy, so every process that scans for its
// binding later can refuse them (#3622). A nil snapshot leaves the stored one
// untouched; an empty one overwrites a stale list. A snapshot too large to
// store is written as unknown, so no other process scans without it.
func applyAntigravitySpawnKnown(m toolDataFields, known map[string]bool) bool {
	raw, ok := antigravitySpawnKnownJSON(known)
	if !ok {
		return false
	}
	m[toolDataAntigravitySpawnKnownKey] = raw
	return true
}

// antigravitySpawnKnownJSON is the stored form of a snapshot: sorted IDs, or
// ["*"] when it is unknown or past antigravitySpawnKnownMax.
func antigravitySpawnKnownJSON(known map[string]bool) (json.RawMessage, bool) {
	if known == nil {
		return nil, false
	}
	ids := make([]string, 0, len(known))
	if known[antigravitySpawnUnknown] || len(known) > antigravitySpawnKnownMax {
		ids = append(ids, antigravitySpawnUnknown)
	} else {
		for id := range known {
			ids = append(ids, id)
		}
		sort.Strings(ids)
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// ReadAntigravitySpawnKnownFromToolData returns the stored pre-spawn snapshot,
// or nil when none is stored. Entries that are not valid conversation IDs are
// dropped, except the unknown marker.
func ReadAntigravitySpawnKnownFromToolData(td json.RawMessage) []string {
	if len(td) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(td, &m); err != nil {
		return nil
	}
	raw, ok := m[toolDataAntigravitySpawnKnownKey]
	if !ok {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		// Present but unreadable: unknown, never "no conversations".
		return []string{antigravitySpawnUnknown}
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == antigravitySpawnUnknown {
			out = append(out, id)
		} else if v := antigravityValidConversationID(id); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// antigravitySpawnKnownForLoad applies a stored snapshot only while the
// session is still unbound; once it has its own ID the snapshot is stale.
func antigravitySpawnKnownForLoad(boundID string, ids []string) map[string]bool {
	if strings.TrimSpace(boundID) != "" || ids == nil {
		return nil
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	return known
}

// antigravitySpawnSnapshotUsable reports whether a snapshot can prove a
// conversation new to this run: one was taken (or loaded) and it is not
// unknown. Without it a session stays unbound until a restart takes one.
func antigravitySpawnSnapshotUsable(known map[string]bool) bool {
	return known != nil && !known[antigravitySpawnUnknown]
}

// antigravityConversationsOnDisk lists every conversation agy's data dir knows,
// in any folder: conversations/*.db, every metadata cache entry and every
// last_conversations.json entry. ok is false when a source exists but cannot
// be read (a torn cache, an oversized file, an unreadable directory), so the
// caller can treat the result as unknown rather than empty.
func antigravityConversationsOnDisk(dataDir string) (map[string]bool, bool) {
	known := map[string]bool{}
	if dataDir == "" {
		return known, false
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "conversations"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return known, false
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".db") {
			continue
		}
		if id := antigravityValidConversationID(strings.TrimSuffix(name, ".db")); id != "" {
			known[id] = true
		}
	}
	metaPath := filepath.Join(dataDir, "cache", "conversation_metadata.json")
	if meta, _, ok := readAntigravityMetadata(metaPath); ok {
		for mapID, entry := range meta.Conversations {
			if id := antigravityConversationEntryID(mapID, entry); id != "" {
				known[id] = true
			}
			if id := antigravityValidConversationID(mapID); id != "" {
				known[id] = true
			}
		}
	} else if _, err := os.Stat(metaPath); !errors.Is(err, os.ErrNotExist) {
		return known, false
	}
	lastPath := filepath.Join(dataDir, "cache", "last_conversations.json")
	if last, ok := readAntigravityLastConversations(lastPath); ok {
		for _, rawID := range last {
			if id := antigravityValidConversationID(rawID); id != "" {
				known[id] = true
			}
		}
	} else if _, err := os.Stat(lastPath); !errors.Is(err, os.ErrNotExist) {
		return known, false
	}
	return known, true
}

// captureAntigravitySpawnSnapshot records a new launch before agy can
// refresh any old conversations. Only the launcher may commit an explicit
// selection, and only after the pane successfully starts.
func (i *Instance) captureAntigravitySpawnSnapshot() *statedb.AntigravityBindingClaim {
	if i.Tool != "antigravity" {
		return nil
	}
	i.antigravitySyncMu.Lock()
	defer i.antigravitySyncMu.Unlock()
	i.mu.RLock()
	bound, parent := i.AntigravitySessionID, i.antigravityForkParentID
	command, wrapper := i.Command, i.Wrapper
	i.mu.RUnlock()
	if bound != "" {
		return nil
	}
	selected := extractAntigravityConversationID(command, wrapper)
	if selected != "" && selected != parent {
		// Suppress discovery while the launch is pending, including when
		// a watcher reads the row before the first successful spawn.
		revision, snapshot := i.persistAntigravitySpawnKnown(map[string]bool{antigravitySpawnUnknown: true})
		return &statedb.AntigravityBindingClaim{
			ConversationID: selected, Command: command, Wrapper: wrapper,
			Revision: revision, Snapshot: snapshot, ExplicitLaunch: true,
		}
	}

	var known map[string]bool
	if i.SSHHost == "" && !i.IsSandboxed() {
		var ok bool
		known, ok = antigravityConversationsOnDisk(i.antigravityDataDir())
		if !ok || len(known) > antigravitySpawnKnownMax {
			known = map[string]bool{antigravitySpawnUnknown: true}
		}
	}
	i.persistAntigravitySpawnKnown(known)
	return nil
}

// The revision identifies this observation even when two snapshots are
// identical. The caller holds antigravitySyncMu across capture and publication.
func (i *Instance) persistAntigravitySpawnKnown(known map[string]bool) (string, json.RawMessage) {
	revision := uuid.NewString()
	snapshot, _ := antigravitySpawnKnownJSON(known)
	i.mu.Lock()
	previous := i.antigravityBindingRevision
	i.resetAntigravityDiscoveryLocked()
	i.antigravityDiscoveryStale = false
	i.antigravityForkSentAt = time.Time{}
	i.antigravityForkKnownIDs = nil
	i.antigravitySpawnKnownIDs = known
	i.antigravityBindingRevision = revision
	i.mu.Unlock()
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		return db.RecordAntigravityLaunch(i.ID, previous, revision, snapshot)
	})
	if err != nil && !errors.Is(err, errNoStateDB) {
		sessionLog.Warn("antigravity_spawn_snapshot_persist_failed",
			slog.String("instance_id", logging.SanitizeValue(i.ID)),
			slog.String("error", err.Error()))
	}
	return revision, snapshot
}

func (i *Instance) commitAntigravitySelection(selection *statedb.AntigravityBindingClaim) {
	if selection == nil {
		return
	}
	i.antigravitySyncMu.Lock()
	defer i.antigravitySyncMu.Unlock()
	i.mu.RLock()
	unchanged := i.AntigravitySessionID == "" && i.Command == selection.Command && i.Wrapper == selection.Wrapper &&
		i.antigravityBindingRevision == selection.Revision
	known := i.antigravitySpawnKnownIDs
	i.mu.RUnlock()
	snapshot, _ := antigravitySpawnKnownJSON(known)
	if unchanged && bytes.Equal(snapshot, selection.Snapshot) {
		i.claimAntigravityConversation(*selection)
	}
}

// An operator edit invalidates every pending observation, including an
// earlier explicit selection. The caller holds antigravitySyncMu.
func (i *Instance) editAntigravityBinding(id string, detectedAt time.Time) {
	revision := uuid.NewString()
	i.mu.Lock()
	i.resetAntigravityDiscoveryLocked()
	i.antigravityForkSentAt = time.Time{}
	i.antigravityForkKnownIDs = nil
	i.AntigravitySessionID = id
	i.AntigravityDetectedAt = detectedAt
	i.antigravitySessionCleared = id == ""
	i.antigravityBindingRevision = revision
	i.antigravitySpawnKnownIDs = nil
	if id == "" {
		i.antigravitySpawnKnownIDs = map[string]bool{antigravitySpawnUnknown: true}
	}
	i.mu.Unlock()
	i.persistAntigravitySessionBinding(id, detectedAt, revision)
}

// noteAntigravityHookConversationLocked records the conversation ID a
// lifecycle hook from this session's pane reported, while the session is
// unbound. The ID is verified and bound outside i.mu by
// SyncAntigravitySessionID, because that check reads the state DBs and the
// data dir. Hook stdin is untrusted: only a well-formed ID from a hook dated
// after the current spawn is kept, and never the parent a fork child
// excludes. A hook never replaces a binding. Caller holds i.mu.
func (i *Instance) noteAntigravityHookConversationLocked(rawID, cwd string, at time.Time) {
	if i.Tool != "antigravity" || i.antigravityDiscoveryStale || strings.TrimSpace(i.AntigravitySessionID) != "" {
		return
	}
	id := antigravityValidConversationID(rawID)
	if id == "" || id == strings.TrimSpace(i.antigravityForkParentID) {
		return
	}
	// A hook file written by an earlier process of this session (before a
	// restart) names that process's conversation, not this one's. Hook times
	// are whole seconds, so the spawn time is compared at that precision; a
	// stale hook from the same second names a conversation in the snapshot.
	var spawnedAt time.Time
	if i.AntigravityStartedAt > 0 {
		spawnedAt = time.UnixMilli(i.AntigravityStartedAt)
	} else if !i.LastStartedAt.IsZero() {
		spawnedAt = i.LastStartedAt
	}
	if !spawnedAt.IsZero() && (at.IsZero() || at.Before(spawnedAt.Truncate(time.Second))) {
		return
	}
	// A hook from outside the session's folders is not this pane's agy (a
	// nested agy run elsewhere inherits AGENTDECK_INSTANCE_ID).
	if i.hookCwdIsForeign(cwd) {
		return
	}
	i.antigravityHookID = id
}

// canAdoptAntigravityHookConversation checks whether we can bind the
// conversation a hook from this pane reported, once it is proven new to this
// run: a local session whose pre-spawn snapshot (or, for a fork child, the
// pre-fork snapshot) does not hold it and whose data dir has it. It must not be bound to another
// session. A conversation not written yet stays pending for the next sync;
// one that can never be proven is dropped. A remote or sandboxed session is
// not bound by hook: its data dir is not readable here. The caller holds
// antigravitySyncMu.
func (i *Instance) canAdoptAntigravityHookConversation(hookID string, local bool) bool {
	drop := func() {
		i.mu.Lock()
		if i.antigravityHookID == hookID {
			i.antigravityHookID = ""
		}
		i.mu.Unlock()
	}
	i.mu.RLock()
	known := i.antigravitySpawnKnownIDs
	if strings.TrimSpace(i.antigravityForkParentID) != "" {
		known = i.antigravityForkKnownIDs
	}
	i.mu.RUnlock()
	if !local || !antigravitySpawnSnapshotUsable(known) || known[hookID] {
		drop()
		return false
	}
	if !antigravityConversationExistsInDir(i.antigravityDataDir(), hookID) {
		return false
	}
	if i.antigravitySessionIDBoundElsewhere(hookID) {
		if i.noteAntigravityOwnedCandidate(hookID) {
			sessionLog.Info("antigravity_hook_binding_owned_elsewhere",
				slog.String("instance_id", logging.SanitizeValue(i.ID)),
				slog.String("session_id", logging.SanitizeValue(hookID)))
		}
		drop()
		return false
	}
	return true
}

// persistAntigravitySessionBinding writes the binding through the owning state
// DB. It reports whether the write landed so the caller can retry a failed
// write later; a lost write must not leave an in-memory binding that looks
// durable.
func (i *Instance) persistAntigravitySessionBinding(sessionID string, detectedAt time.Time, revision string) bool {
	if sessionID != "" {
		// Validate at the sink as well as at the source: the value is logged
		// and written, and a future caller must not be able to skip the check
		// (CodeQL go/log-injection).
		normalized, err := normalizeToolSessionID(FieldAntigravitySessionID, sessionID)
		if err != nil || normalized != sessionID {
			// Log only the length: the value failed validation, so it is
			// arbitrary input and has no length bound (CodeQL go/log-injection).
			sessionLog.Warn("antigravity_session_bind_invalid_id",
				slog.String("instance_id", logging.SanitizeValue(i.ID)),
				slog.Int("session_id_length", len(sessionID)))
			return false
		}
	}
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		return db.WriteAntigravityBindingEdit(i.ID, sessionID, detectedAt, revision)
	})
	if errors.Is(err, errNoStateDB) {
		// No DB to write to in this context, so there is nothing to retry.
		return true
	}
	if err != nil {
		sessionLog.Warn("antigravity_session_bind_persist_failed",
			slog.String("instance_id", logging.SanitizeValue(i.ID)),
			slog.String("new_id", logging.SanitizeValue(sessionID)),
			slog.String("error", err.Error()))
		return false
	}
	return true
}

func splitAntigravityTokens(s string) []string {
	if tokens, ok := shellwords.Split(s); ok {
		return tokens
	}
	return strings.Fields(s)
}

// antigravityValueOptions are the options whose next token is a value. A
// prompt such as `--conversation=conv-other` after --prompt-interactive is
// data, never a selector.
var antigravityValueOptions = map[string]bool{
	"--conversation":       true,
	"--prompt-interactive": true,
	"-i":                   true,
	"--add-dir":            true,
}

func antigravityValidConversationID(candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate != "" && antigravitySessionIDPattern.MatchString(candidate) {
		return candidate
	}
	return ""
}

// extractAntigravityConversationID returns an explicit --conversation <id>
// value from command or wrapper, if present and shell-safe. Options are parsed
// with their values so a prompt or path that spells another option is not read
// as a selector.
func extractAntigravityConversationID(command, wrapper string) string {
	for _, raw := range []string{command, wrapper} {
		tokens := splitAntigravityTokens(raw)
		for idx := 0; idx < len(tokens); idx++ {
			tok := tokens[idx]
			switch {
			case tok == "--conversation" && idx+1 < len(tokens):
				if id := antigravityValidConversationID(tokens[idx+1]); id != "" {
					return id
				}
				idx++
			case strings.HasPrefix(tok, "--conversation="):
				if id := antigravityValidConversationID(strings.TrimPrefix(tok, "--conversation=")); id != "" {
					return id
				}
			case antigravityValueOptions[tok]:
				idx++ // the value is data, never another option
			}
		}
	}
	return ""
}

func antigravityHasSessionSelector(command, wrapper string) bool {
	if antigravityTokensHaveSessionSelector(splitAntigravityTokens(command), true) {
		return true
	}
	if strings.TrimSpace(wrapper) == "" {
		return false
	}
	// A wrapper's own flags belong to the wrapper, not to agy. Only a
	// -c/--continue after {command} can be an agy --continue; a wrapper like
	// sh -c '{command}' owns its -c.
	return antigravityWrapperHasSessionSelector(splitAntigravityTokens(wrapper))
}

func antigravityTokensHaveSessionSelector(tokens []string, continueFlags bool) bool {
	for idx := 0; idx < len(tokens); idx++ {
		tok := tokens[idx]
		switch {
		case tok == "--conversation" || strings.HasPrefix(tok, "--conversation="):
			return true
		case continueFlags && (tok == "-c" || tok == "--continue"):
			return true
		case antigravityValueOptions[tok]:
			idx++
		}
	}
	return false
}

// antigravityWrapperHasSessionSelector looks for agy selectors in a wrapper.
// --conversation is agy's flag anywhere in the wrapper's argv; a bare -c or
// --continue only counts after {command}, where an auto-wrapped parent's
// selector is appended.
func antigravityWrapperHasSessionSelector(tokens []string) bool {
	placeholderAt := -1
	for idx, tok := range tokens {
		if strings.Contains(tok, wrapperPlaceholder) {
			placeholderAt = idx
			break
		}
	}
	for idx := 0; idx < len(tokens); idx++ {
		tok := tokens[idx]
		switch {
		case tok == "--conversation" || strings.HasPrefix(tok, "--conversation="):
			return true
		case (tok == "-c" || tok == "--continue") && placeholderAt >= 0 && idx > placeholderAt:
			return true
		case antigravityValueOptions[tok]:
			idx++
		}
	}
	return false
}

func antigravityHasAddDir(command, dir string) bool {
	want := normalizePath(dir)
	if want == "" {
		return false
	}
	tokens := splitAntigravityTokens(command)
	for idx := 0; idx < len(tokens); idx++ {
		tok := tokens[idx]
		var candidate string
		switch {
		case tok == "--add-dir" && idx+1 < len(tokens):
			candidate = tokens[idx+1]
			idx++
		case strings.HasPrefix(tok, "--add-dir="):
			candidate = strings.TrimPrefix(tok, "--add-dir=")
		case antigravityValueOptions[tok]:
			idx++
		}
		if candidate != "" && normalizePath(candidate) == want {
			return true
		}
	}
	return false
}

// antigravityTokenNeedsShell reports whether a token carries shell syntax that
// re-quoting cannot preserve (expansions, globs). operators says the token
// came from a single simple command, where control characters must have been
// quoted and can be re-quoted losslessly. Such a launcher is otherwise
// rejected rather than rewritten into something with a different meaning.
func antigravityTokenNeedsShell(tok string, operators bool) bool {
	if tok == "" {
		return false
	}
	if strings.ContainsAny(tok, "`$<>()") || strings.ContainsAny(tok, "*?[]") || strings.HasPrefix(tok, "~") {
		return true
	}
	if !operators {
		return strings.ContainsAny(tok, ";&|")
	}
	// Commands splits on ; | || &&, so those left inside one simple command
	// must have been quoted. A lone & is not modeled there and would
	// background the command, so only && is safe.
	return strings.Contains(tok, "&") && !strings.Contains(tok, "&&")
}

// antigravityAssignment splits a leading shell assignment (NAME=value) from a
// word, so rewriting keeps the NAME=value syntax and quotes only the value.
func antigravityAssignment(tok string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(tok, "=")
	if !ok || name == "" {
		return "", "", false
	}
	for idx, r := range name {
		if r == '_' || unicode.IsLetter(r) || (idx > 0 && unicode.IsDigit(r)) {
			continue
		}
		return "", "", false
	}
	return name, value, true
}

// quoteAntigravityToken re-quotes one shell word without changing its meaning:
// assignments keep NAME=value syntax and the wrapper placeholder stays
// literal. It reports false for shell syntax the rewrite cannot preserve.
func quoteAntigravityToken(tok string, operators bool) (string, bool) {
	if tok == wrapperPlaceholder {
		return tok, true
	}
	if name, value, ok := antigravityAssignment(tok); ok {
		if antigravityTokenNeedsShell(value, operators) {
			return "", false
		}
		return name + "=" + shellescape.Quote(value), true
	}
	if antigravityTokenNeedsShell(tok, operators) {
		return "", false
	}
	return quoteAntigravityArg(tok), true
}

// antigravityOpaqueWrapperHasSelector looks inside a quoted {command} token,
// whose content is agy's command string rather than the wrapper's argv.
func antigravityOpaqueWrapperHasSelector(tokens []string) bool {
	for _, tok := range tokens {
		if strings.Contains(tok, wrapperPlaceholder) &&
			antigravityWrapperHasSessionSelector(splitAntigravityTokens(tok)) {
			return true
		}
	}
	return false
}

// stripAntigravitySessionFlags removes conversation-selection and one-shot
// prompt-interactive flags from a base Antigravity command while preserving
// unrelated user flags (such as --mode, --model, --effort, --sandbox). It
// reports false when the command uses shell syntax that cannot be rewritten
// safely; the fork is rejected rather than launched with a changed meaning.
func stripAntigravitySessionFlags(command string) (string, bool) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return "", true
	}
	tokens, ok := shellwords.Split(trimmed)
	if !ok {
		return "", false
	}
	// Appending flags is only safe to exactly one simple command. A pipeline,
	// redirection, comment or line break owns the rest of the line, so the
	// fork is refused instead of rewriting it into a different command. Within
	// one simple command, control characters left in a token must have been
	// quoted, so re-quoting them is lossless.
	commands, commandsOK := shellwords.Commands(trimmed)
	if !commandsOK || len(commands) != 1 || commands[0] != trimmed {
		return "", false
	}
	words := shellwords.CommandWords(tokens)
	cmdStart := len(tokens) - len(words)
	agyLauncher := len(words) > 0 && shellwords.ExecutableBase(words) == "agy"
	kept := make([]string, 0, len(tokens))
	for idx := 0; idx < len(tokens); idx++ {
		tok := tokens[idx]
		switch {
		case idx >= cmdStart && (tok == "--conversation" || tok == "--prompt-interactive"):
			idx++ // skip paired value
			continue
		case idx >= cmdStart && agyLauncher && tok == "-i":
			idx++ // skip paired value
			continue
		case idx >= cmdStart && (strings.HasPrefix(tok, "--conversation=") || strings.HasPrefix(tok, "--prompt-interactive=")):
			continue
		case idx >= cmdStart && agyLauncher && (tok == "-c" || tok == "--continue"):
			continue
		}
		quoted, ok := quoteAntigravityToken(tok, true)
		if !ok {
			return "", false
		}
		kept = append(kept, quoted)
	}
	return strings.Join(kept, " "), true
}

// stripAntigravityConversationFromWrapper removes a parent's conversation
// selector from a wrapper that carries {command}, so a fork does not stay
// pinned to its parent's conversation across future restarts. A wrapper
// without {command} is opaque: its argv is the user's, so it cannot be
// rewritten safely and the fork is rejected. If only {command} remains, it
// returns "".
func stripAntigravityConversationFromWrapper(wrapper string) (string, bool) {
	trimmed := strings.TrimSpace(wrapper)
	if trimmed == "" {
		return "", true
	}
	// Rebuilding a wrapper around its {command} word must not turn a trailing
	// shell comment or a second command into agy arguments.
	commands, commandsOK := shellwords.Commands(trimmed)
	if !commandsOK || len(commands) != 1 || commands[0] != trimmed {
		return "", false
	}
	// A standalone {command} word can be rewritten in place. A quoted or
	// embedded placeholder is opaque, but a wrapper with no selector needs no
	// rewrite; only one carrying a selector is rejected.
	tokens := splitAntigravityTokens(trimmed)
	standalone := false
	placeholderAt := -1
	for idx, tok := range tokens {
		if tok == wrapperPlaceholder {
			standalone = true
			placeholderAt = idx
			break
		}
		if placeholderAt < 0 && strings.Contains(tok, wrapperPlaceholder) {
			placeholderAt = idx
		}
	}
	if placeholderAt < 0 {
		return "", false
	}
	if !standalone {
		// A quoted or embedded {command} leaves the wrapper's own argv opaque,
		// but a wrapper with no selector needs no rewrite.
		if antigravityWrapperHasSessionSelector(tokens) || antigravityOpaqueWrapperHasSelector(tokens) {
			return "", false
		}
		return trimmed, true
	}
	kept := make([]string, 0, len(tokens))
	for idx := 0; idx < len(tokens); idx++ {
		tok := tokens[idx]
		switch {
		case tok == "--conversation" || tok == "--prompt-interactive":
			idx++
			continue
		case tok == "-i" && idx > placeholderAt:
			idx++
			continue
		case (tok == "-c" || tok == "--continue") && idx > placeholderAt:
			continue
		case strings.HasPrefix(tok, "--conversation=") || strings.HasPrefix(tok, "--prompt-interactive="):
			continue
		}
		quoted, ok := quoteAntigravityToken(tok, false)
		if !ok {
			return "", false
		}
		kept = append(kept, quoted)
	}
	if len(kept) == 1 && kept[0] == wrapperPlaceholder {
		return "", true
	}
	return strings.Join(kept, " "), true
}

func quoteAntigravityArg(tok string) string {
	if tok == "" {
		return "''"
	}
	if antigravitySessionIDPattern.MatchString(tok) || strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "/") {
		if !strings.ContainsAny(tok, " \t\n'\"\\$`!;|&<>()[]{}") {
			return tok
		}
	}
	return shellescape.Quote(tok)
}

// buildAntigravityResumeCommand returns the normal launch/restart command for
// an Antigravity session, appending --conversation <id> when a conversation ID
// is bound and no explicit session selector is already set.
//
// A wrapper that carries {command} gets the flag through the substitution, so
// `nice {command}` resumes too. A wrapper without {command} is opaque: its
// argv is the user's, so the flag is not appended and the binding does not
// resume (documented in docs/guide/tools.md).
func (i *Instance) buildAntigravityResumeCommand() string {
	command := i.antigravityCommand()
	i.mu.RLock()
	sessionID := strings.TrimSpace(i.AntigravitySessionID)
	wrapper := strings.TrimSpace(i.Wrapper)
	i.mu.RUnlock()
	if sessionID == "" || antigravityHasSessionSelector(command, wrapper) {
		return command
	}
	normalized, err := normalizeToolSessionID(FieldAntigravitySessionID, sessionID)
	if err != nil || normalized == "" {
		return command
	}
	resume := command + " --conversation " + shellescape.Quote(normalized)
	if wrapper == "" || strings.Contains(wrapper, wrapperPlaceholder) {
		return resume
	}
	return command
}

// buildAntigravityLaunchCommand wraps an Antigravity command with the
// configured env sources plus AGENTDECK_INSTANCE_ID / AGENTDECK_PROFILE exports
// so agy and any lifecycle hooks it spawns inherit them even when tmux starts
// the command as the initial pane process before SetEnvironment runs (#3416).
// When an explicit data_dir is configured (via account slot, ANTIGRAVITY_DATA_DIR,
// active profile, or [antigravity].data_dir), ANTIGRAVITY_DATA_DIR is exported
// to the launched agy process and its hooks as well.
func (i *Instance) buildAntigravityLaunchCommand(cmd string) string {
	profile := i.antigravityProfile()
	envPrefix := fmt.Sprintf("export AGENTDECK_INSTANCE_ID=%s; export AGENTDECK_PROFILE=%s; ",
		shellescape.Quote(i.ID), shellescape.Quote(profile))
	account := i.antigravityAccount()
	if dataDir := antigravityExplicitDataDirFor(account, profile, true); dataDir != "" {
		envPrefix += fmt.Sprintf("export ANTIGRAVITY_DATA_DIR=%s; ", shellescape.Quote(dataDir))
	}
	return i.buildEnvSourceCommand() + envPrefix + cmd
}

func antigravityProfileFromDBPath(dbPath string) string {
	if strings.TrimSpace(dbPath) == "" {
		return ""
	}
	dir := filepath.Dir(filepath.Clean(dbPath))
	if filepath.Base(filepath.Dir(dir)) == "profiles" {
		return filepath.Base(dir)
	}
	return ""
}

func (i *Instance) antigravityProfile() string {
	if i != nil {
		if owner := i.restartDB.Load(); owner != nil {
			if p := antigravityProfileFromDBPath(owner.Path()); p != "" {
				return p
			}
		}
	}
	if strings.TrimSpace(os.Getenv("AGENTDECK_PROFILE")) != "" {
		return resolvedProcessProfile()
	}
	if g := statedb.GetGlobal(); g != nil {
		if p := antigravityProfileFromDBPath(g.Path()); p != "" {
			return p
		}
	}
	return resolvedProcessProfile()
}

// antigravityExplicitDataDirFor returns the explicitly configured Antigravity
// CLI data directory for (account, profile), or "" when falling back to the
// default ~/.gemini/antigravity-cli (or when a named account slot cannot be
// resolved).
//
// Precedence (most specific first, mirroring Codex's CODEX_HOME chain):
//  1. [profiles.<account>.antigravity].data_dir (per-session account slot;
//     fails closed when account is set but has no configured data_dir or config
//     cannot be loaded, so a named slot never crosses into another account's
//     cache)
//  2. ANTIGRAVITY_DATA_DIR environment variable (when useEnv is true)
//  3. [profiles.<profile>.antigravity].data_dir (agent-deck profile)
//  4. [antigravity].data_dir (global config override)
func antigravityExplicitDataDirFor(account, profile string, useEnv bool) string {
	account = strings.TrimSpace(account)
	profile = strings.TrimSpace(profile)
	if profile == "" {
		profile = resolvedProcessProfile()
	}
	cfg, err := LoadUserConfig()
	if err != nil {
		cfg = nil
	}
	if account != "" {
		if cfg == nil {
			return ""
		}
		if dir := cfg.GetProfileAntigravityDataDir(account); dir != "" {
			return antigravityAbsoluteDataDir(dir)
		}
		return ""
	}
	if useEnv {
		if envDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_DATA_DIR")); envDir != "" {
			return antigravityAbsoluteDataDir(ExpandPath(envDir))
		}
	}
	if cfg != nil {
		if dir := cfg.GetProfileAntigravityDataDir(profile); dir != "" {
			return antigravityAbsoluteDataDir(dir)
		}
		if dir := strings.TrimSpace(cfg.Antigravity.DataDir); dir != "" {
			return antigravityAbsoluteDataDir(ExpandPath(dir))
		}
	}
	return ""
}

// Resolve relative overrides before the pane changes to its project directory.
// Both the exported path and the disk reader must use the same working directory.
func antigravityAbsoluteDataDir(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	return sandboxedToolDir("Antigravity CLI data dir", abs)
}

// antigravityDataDirFor resolves the Antigravity CLI data directory for
// (account, profile), falling back to ~/.gemini/antigravity-cli when no named
// account slot is set. When account is non-empty and cannot be resolved, it
// returns "" (fail closed) rather than reading the default account's cache.
func antigravityDataDirFor(account, profile string, useEnv bool) string {
	account = strings.TrimSpace(account)
	if dir := antigravityExplicitDataDirFor(account, profile, useEnv); dir != "" {
		return dir
	}
	if account != "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return sandboxguard.MustHome("Antigravity CLI data dir (~/.gemini/antigravity-cli)", filepath.Join(home, ".gemini", "antigravity-cli"))
}

func antigravityDataDir() string {
	return antigravityDataDirFor("", "", true)
}

// antigravityDataDir resolves the Antigravity CLI data directory for this
// session using the same precedence as antigravityExplicitDataDirFor, falling
// back to ~/.gemini/antigravity-cli when no named account slot is set.
func (i *Instance) antigravityDataDir() string {
	if i == nil {
		return antigravityDataDirFor("", "", true)
	}
	account := i.antigravityAccount()
	return antigravityDataDirFor(account, i.antigravityProfile(), true)
}

type antigravityConversationMetadataFile struct {
	Conversations map[string]antigravityConversationEntry `json:"conversations"`
}

type antigravityConversationEntry struct {
	Summary struct {
		ID            string   `json:"ID"`
		UpdatedAt     string   `json:"UpdatedAt"`
		WorkspaceURIs []string `json:"WorkspaceURIs"`
		Internal      bool     `json:"Internal"`
	} `json:"summary"`
	IsInternal       bool   `json:"is_internal"`
	LastModifiedTime string `json:"last_modified_time"`
}

func antigravityWorkspaceURIToPath(rawURI string) string {
	rawURI = strings.TrimSpace(rawURI)
	if rawURI == "" {
		return ""
	}
	if strings.HasPrefix(rawURI, "file://") {
		if parsed, err := url.Parse(rawURI); err == nil && parsed.Path != "" {
			return normalizePath(parsed.Path)
		}
		return normalizePath(strings.TrimPrefix(rawURI, "file://"))
	}
	return normalizePath(rawURI)
}

func parseAntigravityTimestamp(values ...string) time.Time {
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts
		}
		if ts, err := time.Parse(time.RFC3339, raw); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func antigravityConversationExistsInDir(dataDir, sessionID string) bool {
	if dataDir == "" || sessionID == "" {
		return false
	}
	if info, err := os.Stat(filepath.Join(dataDir, "conversations", sessionID+".db")); err == nil && !info.IsDir() {
		return true
	}
	if meta, _, ok := readAntigravityMetadata(filepath.Join(dataDir, "cache", "conversation_metadata.json")); ok {
		if entry, found := meta.Conversations[sessionID]; found && !entry.IsInternal && !entry.Summary.Internal {
			return true
		}
	}
	if last, ok := readAntigravityLastConversations(filepath.Join(dataDir, "cache", "last_conversations.json")); ok {
		for _, id := range last {
			if strings.TrimSpace(id) == sessionID {
				return true
			}
		}
	}
	return false
}

func antigravityConversationExistsOnDisk(sessionID string) bool {
	return antigravityConversationExistsInDir(antigravityDataDir(), sessionID)
}

func antigravityWorkspaceMatches(uriList []string, wantDirs []string) bool {
	for _, rawURI := range uriList {
		norm := antigravityWorkspaceURIToPath(rawURI)
		if norm == "" {
			continue
		}
		for _, want := range wantDirs {
			if want != "" && norm == want {
				return true
			}
		}
	}
	return false
}

// antigravityConversationEntryID returns the entry's own conversation ID,
// falling back to the map key when the summary omits it.
func antigravityConversationEntryID(mapID string, entry antigravityConversationEntry) string {
	id := strings.TrimSpace(entry.Summary.ID)
	if id == "" {
		id = strings.TrimSpace(mapID)
	}
	if !antigravitySessionIDPattern.MatchString(id) {
		return ""
	}
	return id
}

// antigravityCacheKey identifies one parsed cache generation. The CLI rewrites
// these files in place; size plus mtime is enough to notice a change without
// decoding every poll from every unbound session.
type antigravityCacheKey struct {
	path    string
	size    int64
	modTime time.Time
}

type antigravityMetadataCacheEntry struct {
	meta     antigravityConversationMetadataFile
	internal map[string]bool
	ok       bool
}

type antigravityLastCacheEntry struct {
	last map[string]string
	ok   bool
}

const antigravityCacheMaxPaths = 32

type antigravityMetadataCacheSlot struct {
	key   antigravityCacheKey
	entry antigravityMetadataCacheEntry
}

type antigravityLastCacheSlot struct {
	key   antigravityCacheKey
	entry antigravityLastCacheEntry
}

var (
	antigravityMetadataCache struct {
		sync.Mutex
		entries map[string]antigravityMetadataCacheSlot
	}
	antigravityLastCache struct {
		sync.Mutex
		entries map[string]antigravityLastCacheSlot
	}
)

func antigravityCacheKeyFor(path string) (antigravityCacheKey, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() > antigravityMetadataMaxBytes {
		return antigravityCacheKey{}, false
	}
	return antigravityCacheKey{path: path, size: info.Size(), modTime: info.ModTime()}, true
}

// readAntigravityMetadata reads the CLI's conversation metadata, bounded and
// cached per path so multiple accounts do not evict each other and a large
// cache can never stall repeated status passes. The returned maps are shared
// and must be treated as read-only. It also returns the internal IDs the scan
// must keep out of every discovery path, including the last_conversations
// fallback.
func readAntigravityMetadata(path string) (antigravityConversationMetadataFile, map[string]bool, bool) {
	var meta antigravityConversationMetadataFile
	key, statOK := antigravityCacheKeyFor(path)
	if !statOK {
		return meta, nil, false
	}
	antigravityMetadataCache.Lock()
	if slot, found := antigravityMetadataCache.entries[path]; found && slot.key == key {
		entry := slot.entry
		antigravityMetadataCache.Unlock()
		return entry.meta, entry.internal, entry.ok
	}
	antigravityMetadataCache.Unlock()

	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &meta) != nil {
		return meta, nil, false
	}
	internal := make(map[string]bool)
	for mapID, entry := range meta.Conversations {
		if entry.IsInternal || entry.Summary.Internal {
			if id := antigravityConversationEntryID(mapID, entry); id != "" {
				internal[id] = true
			}
		}
	}
	antigravityMetadataCache.Lock()
	if antigravityMetadataCache.entries == nil {
		antigravityMetadataCache.entries = make(map[string]antigravityMetadataCacheSlot)
	} else if _, exists := antigravityMetadataCache.entries[path]; !exists && len(antigravityMetadataCache.entries) >= antigravityCacheMaxPaths {
		clear(antigravityMetadataCache.entries)
	}
	antigravityMetadataCache.entries[path] = antigravityMetadataCacheSlot{
		key:   key,
		entry: antigravityMetadataCacheEntry{meta: meta, internal: internal, ok: true},
	}
	antigravityMetadataCache.Unlock()
	return meta, internal, true
}

// readAntigravityLastConversations reads the workspace -> conversation map with
// the same size cap and per-path parsed cache as the metadata file.
func readAntigravityLastConversations(path string) (map[string]string, bool) {
	key, statOK := antigravityCacheKeyFor(path)
	if !statOK {
		return nil, false
	}
	antigravityLastCache.Lock()
	if slot, found := antigravityLastCache.entries[path]; found && slot.key == key {
		entry := slot.entry
		antigravityLastCache.Unlock()
		return entry.last, entry.ok
	}
	antigravityLastCache.Unlock()

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var last map[string]string
	if json.Unmarshal(data, &last) != nil {
		return nil, false
	}
	antigravityLastCache.Lock()
	if antigravityLastCache.entries == nil {
		antigravityLastCache.entries = make(map[string]antigravityLastCacheSlot)
	} else if _, exists := antigravityLastCache.entries[path]; !exists && len(antigravityLastCache.entries) >= antigravityCacheMaxPaths {
		clear(antigravityLastCache.entries)
	}
	antigravityLastCache.entries[path] = antigravityLastCacheSlot{
		key:   key,
		entry: antigravityLastCacheEntry{last: last, ok: true},
	}
	antigravityLastCache.Unlock()
	return last, true
}

// discoverAntigravityConversationFromDisk finds the Antigravity conversation ID
// matching workDir/projectPath from Antigravity CLI's local cache files.
//
// Rules:
//   - A bound ID that still exists on disk or in metadata is kept, even when
//     metadata is missing it or lists a newer sibling: the cache cannot prove
//     which pane owns it.
//   - Skips internal/subagent conversations in the metadata scan and in the
//     last_conversations fallback.
//   - Never adopts excludeID (prevents a newly forked child from binding to its
//     parent's conversation before /fork finishes).
//   - When unbound and startedAt > 0, only adopts conversations updated on or
//     after startedAt - antigravityStartupTimeSkew; an entry with no timestamp
//     cannot prove it belongs to this pane and is treated as old.
func discoverAntigravityConversationFromDisk(dataDir, workDir, projectPath, currentID, excludeID string, startedAt int64) string {
	return discoverAntigravityConversationExcluding(dataDir, workDir, projectPath, currentID, excludeID, startedAt, nil)
}

// discoverAntigravityConversationExcluding is discoverAntigravityConversationFromDisk
// that also never adopts a conversation in spawnKnown: one that already existed
// when this session spawned agy cannot be the one it created (#3622).
func discoverAntigravityConversationExcluding(dataDir, workDir, projectPath, currentID, excludeID string, startedAt int64, spawnKnown map[string]bool) string {
	if dataDir == "" {
		return ""
	}
	if currentID != "" && antigravityConversationExistsInDir(dataDir, currentID) {
		return currentID
	}
	wantDirs := make([]string, 0, 2)
	if norm := normalizePath(workDir); norm != "" {
		wantDirs = append(wantDirs, norm)
	}
	if norm := normalizePath(projectPath); norm != "" && (len(wantDirs) == 0 || wantDirs[0] != norm) {
		wantDirs = append(wantDirs, norm)
	}
	if len(wantDirs) == 0 {
		return ""
	}

	var threshold time.Time
	if startedAt > 0 {
		threshold = time.UnixMilli(startedAt).Add(-antigravityStartupTimeSkew)
	}

	meta, internalIDs, ok := readAntigravityMetadata(filepath.Join(dataDir, "cache", "conversation_metadata.json"))
	if ok && len(meta.Conversations) > 0 {
		var bestID string
		var bestTime time.Time
		currentFound := false

		for mapID, entry := range meta.Conversations {
			if entry.IsInternal || entry.Summary.Internal {
				continue
			}
			id := antigravityConversationEntryID(mapID, entry)
			if id == "" {
				continue
			}
			if excludeID != "" && id == excludeID {
				continue
			}
			if currentID == "" && spawnKnown[id] {
				continue
			}
			if !antigravityWorkspaceMatches(entry.Summary.WorkspaceURIs, wantDirs) {
				continue
			}
			if currentID != "" && id == currentID {
				currentFound = true
				continue
			}
			ts := parseAntigravityTimestamp(entry.Summary.UpdatedAt, entry.LastModifiedTime)
			if currentID == "" && !threshold.IsZero() && (ts.IsZero() || ts.Before(threshold)) {
				continue
			}
			if bestID == "" || ts.After(bestTime) {
				bestID = id
				bestTime = ts
			}
		}

		if currentID != "" && currentFound {
			return currentID
		}
		if bestID != "" {
			return bestID
		}
	}

	// Fallback: cache/last_conversations.json maps workspace path -> conversation ID.
	lastPath := filepath.Join(dataDir, "cache", "last_conversations.json")
	if last, ok := readAntigravityLastConversations(lastPath); ok {
		for dir, rawID := range last {
			id := strings.TrimSpace(rawID)
			if id == "" || !antigravitySessionIDPattern.MatchString(id) {
				continue
			}
			if internalIDs[id] {
				continue
			}
			if excludeID != "" && id == excludeID {
				continue
			}
			if currentID == "" && spawnKnown[id] {
				continue
			}
			normDir := normalizePath(dir)
			matched := false
			for _, want := range wantDirs {
				if normDir == want {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if currentID != "" && id == currentID {
				return currentID
			}
			if currentID == "" && !threshold.IsZero() {
				var modTime time.Time
				if dbInfo, err := os.Stat(filepath.Join(dataDir, "conversations", id+".db")); err == nil {
					modTime = dbInfo.ModTime()
				} else if fileInfo, err := os.Stat(lastPath); err == nil {
					modTime = fileInfo.ModTime()
				}
				if !modTime.IsZero() && modTime.Before(threshold) {
					continue
				}
			}
			return id
		}
	}

	if currentID != "" && antigravityConversationExistsInDir(dataDir, currentID) {
		return currentID
	}
	return ""
}

// effectiveAntigravitySessionID returns the session's bound Antigravity
// conversation ID, falling back to an explicit --conversation flag in the
// configured command or wrapper.
func (i *Instance) effectiveAntigravitySessionID() string {
	i.mu.RLock()
	bound := strings.TrimSpace(i.AntigravitySessionID)
	command := i.Command
	wrapper := i.Wrapper
	i.mu.RUnlock()
	if bound != "" {
		return bound
	}
	return extractAntigravityConversationID(command, wrapper)
}

// confirmAntigravityWorkspaceCandidate requires a workspace-discovered ID to
// be seen twice, at least one scan interval apart, before it becomes durable.
// Shared-workspace metadata cannot prove which pane created a conversation, so
// a single sighting is not evidence: two unbound siblings that start together
// would otherwise adopt each other's conversation.
func (i *Instance) confirmAntigravityWorkspaceCandidate(candidate string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.antigravityPendingID != candidate {
		i.antigravityPendingID = candidate
		i.antigravityPendingAt = time.Now()
		return false
	}
	return !i.antigravityPendingAt.IsZero() && time.Since(i.antigravityPendingAt) >= antigravityScanMinInterval
}

// clearAntigravityPending forgets a workspace candidate, e.g. one another
// session already owns.
func (i *Instance) clearAntigravityPending() {
	i.mu.Lock()
	i.antigravityPendingID = ""
	i.antigravityPendingAt = time.Time{}
	i.mu.Unlock()
}

// antigravitySessionIDBoundElsewhere reports whether another agent-deck
// session, in this profile or another local profile, already stores candidate.
// A conversation discovered only through shared workspace metadata must never
// be stolen from the session that bound it first.
func (i *Instance) antigravitySessionIDBoundElsewhere(candidate string) bool {
	if candidate == "" {
		return false
	}
	key := "owned\x00" + candidate
	if i.antigravityBlockedRecently(key) {
		return true
	}
	match := func(_ string, row *statedb.InstanceRow) bool {
		return row.ID != i.ID &&
			strings.TrimSpace(ReadAntigravitySessionIDFromToolData(row.ToolData)) == candidate
	}
	bound, err := i.antigravityAnyProfileRow(match)
	if err != nil {
		if i.noteAntigravityFailClosed("binding_lookup") {
			sessionLog.Warn("antigravity_binding_lookup_failed",
				slog.String("instance_id", logging.SanitizeValue(i.ID)),
				slog.String("error", err.Error()))
		}
		i.rememberAntigravityBlocked(key)
		return true // fail closed: stay unbound rather than steal
	}
	if bound {
		i.rememberAntigravityBlocked(key)
	}
	return bound
}

// antigravityBlockedRecheckInterval is how long a blocking answer from the
// all-profile scan (owned elsewhere, ambiguous workspace, or a failed lookup)
// is reused before the state DBs are read again. Reusing a blocking answer
// can only delay a bind, never cause a wrong one. A "free" answer is never
// reused: every check that could lead to a bind reads the DBs again.
var antigravityBlockedRecheckInterval = 15 * time.Second

// antigravityBlockedRecently reports whether key got a blocking answer within
// antigravityBlockedRecheckInterval.
func (i *Instance) antigravityBlockedRecently(key string) bool {
	i.mu.RLock()
	defer i.mu.RUnlock()
	at, ok := i.antigravityBlockedAt[key]
	return ok && time.Since(at) < antigravityBlockedRecheckInterval
}

// rememberAntigravityBlocked records a blocking answer for key and drops
// expired entries, so the map stays small.
func (i *Instance) rememberAntigravityBlocked(key string) {
	now := time.Now()
	i.mu.Lock()
	defer i.mu.Unlock()
	for k, at := range i.antigravityBlockedAt {
		if now.Sub(at) >= antigravityBlockedRecheckInterval {
			delete(i.antigravityBlockedAt, k)
		}
	}
	if i.antigravityBlockedAt == nil {
		i.antigravityBlockedAt = map[string]time.Time{}
	}
	i.antigravityBlockedAt[key] = now
}

// antigravityAnyProfileRow reports whether match accepts a session row in this
// profile's state DB or in any other local profile's. When profiles share an
// Antigravity cache (such as the default ~/.gemini/antigravity-cli), a
// conversation owned by, or possibly created by, a session in another profile
// must count too. Other profiles are opened read-only. Any error means some
// sessions are unknown, and callers must fail closed.
func (i *Instance) antigravityAnyProfileRow(match func(profile string, row *statedb.InstanceRow) bool) (bool, error) {
	if antigravityProfileScanHook != nil {
		antigravityProfileScanHook()
	}
	found := false
	ownPath := ""
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		ownPath = db.Path()
		ownProfile := antigravityProfileFromDBPath(ownPath)
		if ownProfile == "" {
			ownProfile = i.antigravityProfile()
		}
		rows, err := db.LoadInstances()
		if err != nil {
			return err
		}
		for _, row := range rows {
			if match(ownProfile, row) {
				found = true
				return nil
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoStateDB) {
		return true, err
	}
	if found {
		return true, nil
	}
	return antigravityOtherProfilesRow(ownPath, match)
}

// antigravityProfileScanHook, when set by a test, is called once per
// all-profile scan, so tests can count how often the state DBs are read.
var antigravityProfileScanHook func()

// antigravityOtherProfilesRow scans every local profile's state DB except the
// one at ownPath, read-only.
func antigravityOtherProfilesRow(ownPath string, match func(profile string, row *statedb.InstanceRow) bool) (bool, error) {
	profiles, err := ListProfiles()
	if err != nil {
		return true, fmt.Errorf("list profiles: %w", err)
	}
	own := sameFileKey(ownPath)
	for _, profile := range profiles {
		dbPath, err := GetDBPathForProfile(profile)
		if err != nil {
			return true, fmt.Errorf("profile %q: %w", profile, err)
		}
		if own != "" && sameFileKey(dbPath) == own {
			continue
		}
		found, err := antigravityProfileDBRow(profile, dbPath, match)
		if err != nil {
			return true, fmt.Errorf("profile %q: %w", profile, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

func antigravityProfileDBRow(profile, dbPath string, match func(profile string, row *statedb.InstanceRow) bool) (bool, error) {
	db, err := statedb.OpenReadOnlyLive(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		// A legacy profile with only sessions.json has no rows yet.
		return false, nil
	}
	if err != nil {
		return true, err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.LoadInstances()
	if err != nil {
		return true, err
	}
	for _, row := range rows {
		if match(profile, row) {
			return true, nil
		}
	}
	return false, nil
}

// sameFileKey returns a comparable key for a DB path, resolving symlinks when
// it can, so the own profile is not scanned twice.
func sameFileKey(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// antigravityWorkspaceDirs lists the directories whose conversations this pane
// may have created. Used by sibling and known-at-launch checks.
func (i *Instance) antigravityWorkspaceDirs() []string {
	dirs := make([]string, 0, 2)
	if norm := normalizePath(i.EffectiveWorkingDir()); norm != "" {
		dirs = append(dirs, norm)
	}
	if norm := normalizePath(i.ProjectPath); norm != "" && (len(dirs) == 0 || dirs[0] != norm) {
		dirs = append(dirs, norm)
	}
	return dirs
}

// antigravityUnboundSiblingSharesWorkspace reports whether another unbound
// Antigravity session sharing the same Antigravity data dir, in this profile
// or another local profile, works in the same directory. Shared workspace
// metadata cannot say which unbound pane created a conversation, so a new ID
// there is ambiguous and neither pane may adopt it. Sessions pointed at
// distinct data directories have separate caches and do not collide.
func (i *Instance) antigravityUnboundSiblingSharesWorkspace() bool {
	return i.antigravityUnboundSiblingSharesWorkspaceInDir(i.antigravityDataDir())
}

func (i *Instance) antigravityUnboundSiblingSharesWorkspaceInDir(rawOwnDataDir string) bool {
	wantDirs := i.antigravityWorkspaceDirs()
	if len(wantDirs) == 0 {
		return false
	}
	if rawOwnDataDir == "" {
		rawOwnDataDir = i.antigravityDataDir()
	}
	ownDataDir := normalizePath(rawOwnDataDir)
	ownProfile := i.antigravityProfile()
	hasProcessEnv := strings.TrimSpace(os.Getenv("ANTIGRAVITY_DATA_DIR")) != ""
	cfg, cfgErr := LoadUserConfig()
	if cfgErr != nil {
		cfg = nil
	}
	key := "sibling\x00" + ownDataDir + "\x00" + strings.Join(wantDirs, "\x00")
	if i.antigravityBlockedRecently(key) {
		return true
	}
	match := func(rowProfile string, row *statedb.InstanceRow) bool {
		if row.ID == i.ID || row.Tool != "antigravity" || !row.ArchivedAt.IsZero() {
			return false
		}
		// A stopped, errored or queued row cannot have created a new
		// conversation, so it must not make a live sibling ambiguous.
		switch Status(row.Status) {
		case StatusStopped, StatusError, StatusQueued:
			return false
		}
		if strings.TrimSpace(ReadAntigravitySessionIDFromToolData(row.ToolData)) != "" {
			return false
		}
		if ownDataDir != "" {
			sameProfile := rowProfile == ownProfile
			// When this process has ANTIGRAVITY_DATA_DIR set, we cannot know
			// whether another profile's daemon also has it set unless the
			// sibling binds an explicit Antigravity account data_dir (which
			// outranks env). Fail closed in that case instead of assuming
			// disjoint caches.
			rowAccount := strings.TrimSpace(row.Account)
			hasExplicitAccountDir := rowAccount != "" && cfg != nil && cfg.GetProfileAntigravityDataDir(rowAccount) != ""
			canCompare := cfg != nil && (sameProfile || !hasProcessEnv || hasExplicitAccountDir)
			if canCompare {
				if rowAccount != "" && !hasExplicitAccountDir {
					// Apply the same legacy account handling as a restart.
					rowAccount = instanceDataFromRow(row).Account
				}
				siblingDataDir := normalizePath(antigravityDataDirFor(rowAccount, rowProfile, sameProfile))
				if siblingDataDir != "" && siblingDataDir != ownDataDir {
					return false
				}
			}
		}
		path := row.WorktreePath
		if strings.TrimSpace(path) == "" {
			path = row.ProjectPath
		}
		norm := normalizePath(path)
		for _, want := range wantDirs {
			if norm != "" && norm == want {
				return true
			}
		}
		return false
	}
	ambiguous, err := i.antigravityAnyProfileRow(match)
	if err != nil {
		if i.noteAntigravityFailClosed("sibling_lookup") {
			sessionLog.Warn("antigravity_sibling_lookup_failed",
				slog.String("instance_id", logging.SanitizeValue(i.ID)),
				slog.String("error", err.Error()))
		}
		i.rememberAntigravityBlocked(key)
		return true // fail closed: ambiguity is safer than stealing
	}
	if ambiguous {
		i.rememberAntigravityBlocked(key)
	}
	return ambiguous
}

// noteAntigravityFailClosed reports whether a fail-closed lookup failure of the
// given cause should be logged. The scan retries every couple of seconds while
// the cause persists, so each cause is logged once per session.
func (i *Instance) noteAntigravityFailClosed(cause string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.antigravityFailClosedLogged[cause] {
		return false
	}
	if i.antigravityFailClosedLogged == nil {
		i.antigravityFailClosedLogged = map[string]bool{}
	}
	i.antigravityFailClosedLogged[cause] = true
	return true
}

// noteAntigravityOwnedCandidate reports whether this owned-elsewhere sighting
// should be logged. A sibling stays owned across scans, so logging every scan
// only adds noise.
func (i *Instance) noteAntigravityOwnedCandidate(candidate string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.antigravityOwnedLoggedID == candidate {
		return false
	}
	i.antigravityOwnedLoggedID = candidate
	return true
}

// captureAntigravityForkKnownConversations snapshots the workspace's existing
// conversations before /fork, so neither the wait loop nor status polling can
// mistake a sibling for the child.
func (i *Instance) captureAntigravityForkKnownConversations() {
	i.antigravitySyncMu.Lock()
	defer i.antigravitySyncMu.Unlock()
	known := i.antigravityKnownConversations()
	i.persistAntigravitySpawnKnown(known)
	i.mu.Lock()
	i.antigravityForkKnownIDs = known
	i.mu.Unlock()
}

// Pending sightings and write retries belong to a single launch.
func (i *Instance) resetAntigravityDiscoveryLocked() {
	i.antigravityBindingPending = nil
	i.antigravityBindingRetries = 0
	i.antigravityBindingRetryAt = time.Time{}
	i.antigravityPendingID = ""
	i.antigravityPendingAt = time.Time{}
	i.antigravityHookID = ""
}

func (i *Instance) bindAntigravityConversation(candidate string) string {
	i.mu.RLock()
	command, wrapper, known := i.Command, i.Wrapper, i.antigravitySpawnKnownIDs
	revision := i.antigravityBindingRevision
	i.mu.RUnlock()
	snapshot, _ := antigravitySpawnKnownJSON(known)
	return i.claimAntigravityConversation(statedb.AntigravityBindingClaim{
		ConversationID: candidate, Command: command, Wrapper: wrapper, Revision: revision, Snapshot: snapshot,
	})
}

// The caller holds antigravitySyncMu. A separate process can set or clear
// the binding while we scan, so claim before publishing to memory or tmux.
func (i *Instance) claimAntigravityConversation(claim statedb.AntigravityBindingClaim) string {
	candidate := claim.ConversationID
	if candidate == "" || antigravityValidConversationID(candidate) != candidate {
		return ""
	}
	now := time.Now()
	var current *statedb.InstanceRow
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		claimed, err := db.ClaimAntigravitySessionBinding(i.ID, claim, now)
		if err != nil || claimed {
			return err
		}
		current, err = db.LoadInstanceByID(i.ID)
		// A new instance can discover its ID before its first save.
		// A previously stored instance whose row disappeared cannot.
		if err == nil && current == nil && i.restartDB.Load() != nil {
			return errors.New("antigravity session row disappeared")
		}
		return err
	})
	i.mu.Lock()
	if err != nil && !errors.Is(err, errNoStateDB) {
		// Retry the conditional claim, never an unconditional binding write.
		if i.antigravityBindingPending != nil {
			i.antigravityBindingRetries++
			delay := antigravityScanMinInterval << min(i.antigravityBindingRetries, 4)
			i.antigravityBindingRetryAt = now.Add(min(delay, 30*time.Second))
		}
		i.antigravityBindingPending = &claim
		i.mu.Unlock()
		sessionLog.Warn("antigravity_session_claim_failed", slog.String("error", err.Error()))
		return ""
	}
	i.resetAntigravityDiscoveryLocked()
	if current != nil {
		// The winning writer owns tmux. Refresh just the binding and
		// discovery state so a stale watcher cannot retry the old hook.
		td := current.ToolData
		id := ReadAntigravitySessionIDFromToolData(td)
		revision := readAntigravityBindingRevision(td)
		if revision != claim.Revision {
			// This watcher still has the old pane and start time. Replaying
			// a hook against the winning revision would bypass the check.
			i.antigravityDiscoveryStale = true
			i.antigravityForkSentAt = time.Time{}
			i.antigravityForkKnownIDs = nil
		}
		i.antigravityBindingRevision = revision
		i.AntigravitySessionID = id
		i.AntigravityDetectedAt = ReadAntigravityDetectedAtFromToolData(td)
		i.antigravitySpawnKnownIDs = antigravitySpawnKnownForLoad(id, ReadAntigravitySpawnKnownFromToolData(td))
		i.antigravityForkParentID = antigravityForkParentForLoad(id, ReadAntigravityForkParentFromToolData(td))
		i.mu.Unlock()
		return id
	}
	i.AntigravitySessionID = candidate
	i.antigravitySpawnKnownIDs = nil
	i.AntigravityDetectedAt = now
	i.antigravitySessionCleared = false
	i.antigravityForkParentID = ""
	tmuxSess := i.tmuxSession
	i.mu.Unlock()

	if tmuxSess != nil {
		if err := tmuxSess.SetEnvironment("ANTIGRAVITY_SESSION_ID", candidate); err != nil {
			sessionLog.Warn("antigravity_set_env_failed", slog.String("error", err.Error()))
		}
	}
	return candidate
}

// SyncAntigravitySessionID resolves and binds the Antigravity conversation ID
// from explicit command flags, tmux environment, or local disk metadata.
func (i *Instance) SyncAntigravitySessionID() string {
	if i.Tool != "antigravity" {
		return ""
	}
	// Serialize discovery with its commit: a slower scan must not publish an
	// older result after a newer one.
	i.antigravitySyncMu.Lock()
	defer i.antigravitySyncMu.Unlock()

	i.mu.RLock()
	currentID := strings.TrimSpace(i.AntigravitySessionID)
	if currentID != "" || i.antigravityDiscoveryStale {
		i.mu.RUnlock()
		return currentID
	}
	retryAt := i.antigravityBindingRetryAt
	bindingPending := i.antigravityBindingPending
	command := i.Command
	wrapper := i.Wrapper
	tmuxSession := i.tmuxSession
	excludeID := strings.TrimSpace(i.antigravityForkParentID)
	hookID := i.antigravityHookID
	spawnKnown := i.antigravitySpawnKnownIDs
	startedAt := i.AntigravityStartedAt
	if startedAt <= 0 && !i.LastStartedAt.IsZero() {
		startedAt = i.LastStartedAt.UnixMilli()
	}
	sshHost := i.SSHHost
	sandboxed := i.IsSandboxed()
	workDir := i.EffectiveWorkingDir()
	projectPath := i.ProjectPath
	i.mu.RUnlock()

	if bindingPending != nil {
		if time.Now().Before(retryAt) {
			return ""
		}
		return i.claimAntigravityConversation(*bindingPending)
	}
	// A configured selector takes precedence over any hook from a previous
	// process. A watcher cannot turn a cleared or superseded run into a new
	// explicit launch. Only the spawn path can consume that snapshot.
	if explicit := extractAntigravityConversationID(command, wrapper); explicit != "" && explicit != excludeID {
		if spawnKnown != nil {
			return ""
		}
		return i.bindAntigravityConversation(explicit)
	}
	// A lifecycle hook from this pane names its own conversation: that is
	// proof the disk scan cannot give. It only fills an empty binding (#3622).
	if hookID != "" && i.canAdoptAntigravityHookConversation(hookID, sshHost == "" && !sandboxed) {
		return i.bindAntigravityConversation(hookID)
	}

	candidate := ""
	trusted := false
	if tmuxSession != nil {
		if envID, err := tmuxSession.GetEnvironment("ANTIGRAVITY_SESSION_ID"); err == nil {
			envID = strings.TrimSpace(envID)
			if envID != "" && envID != excludeID && antigravitySessionIDPattern.MatchString(envID) {
				candidate, trusted = envID, true
			}
		}
	}
	dataDir := ""
	// Without a usable pre-spawn snapshot nothing proves which workspace
	// conversation is this run's: a process that loaded the row before the
	// spawn wrote one, a session started by an older Agent Deck, or an
	// unreadable data dir at spawn. Such a session stays unbound and visible
	// (#3622). A fork child has its own pre-fork proof below.
	scanAllowed := excludeID != "" || antigravitySpawnSnapshotUsable(spawnKnown)
	if candidate == "" && sshHost == "" && !sandboxed && scanAllowed {
		dataDir = i.antigravityDataDir()
		candidate = discoverAntigravityConversationExcluding(dataDir, workDir, projectPath, "", excludeID, startedAt, spawnKnown)
	}
	if candidate == "" {
		return currentID
	}
	// A fork child is bound by the process that sent /fork: it records the send
	// time and the pre-fork snapshot, so status polling can require exactly one
	// new conversation since then and two sightings. A child reloaded without
	// that state stays unbound (fail safe) instead of adopting a sibling; the
	// forking process's wait remains the only binder.
	if !trusted {
		if dataDir == "" {
			dataDir = i.antigravityDataDir()
		}
		if excludeID != "" {
			i.mu.RLock()
			forkSentAt := i.antigravityForkSentAt
			forkKnown := i.antigravityForkKnownIDs
			i.mu.RUnlock()
			if forkSentAt.IsZero() {
				sessionLog.Debug("antigravity_fork_poll_without_send_time",
					slog.String("instance_id", logging.SanitizeValue(i.ID)))
				return ""
			}
			if forkKnown != nil && forkKnown[candidate] {
				// The child's conversation is created by /fork, so a
				// conversation that was already there belongs to someone else.
				return ""
			}
			newIDs := antigravityUnknownConversations(
				antigravityConversationsSince(dataDir, i.antigravityWorkspaceDirs(), excludeID, forkSentAt),
				forkKnown,
			)
			if len(newIDs) != 1 || newIDs[0] != candidate {
				return ""
			}
		}
		if !i.confirmAntigravityWorkspaceCandidate(candidate) {
			return ""
		}
		if i.antigravitySessionIDBoundElsewhere(candidate) {
			if i.noteAntigravityOwnedCandidate(candidate) {
				sessionLog.Info("antigravity_binding_owned_elsewhere",
					slog.String("instance_id", logging.SanitizeValue(i.ID)),
					slog.String("session_id", logging.SanitizeValue(candidate)))
			}
			i.clearAntigravityPending()
			return ""
		}
		if excludeID == "" && i.antigravityUnboundSiblingSharesWorkspaceInDir(dataDir) {
			sessionLog.Debug("antigravity_binding_ambiguous_workspace",
				slog.String("instance_id", logging.SanitizeValue(i.ID)))
			i.clearAntigravityPending()
			return ""
		}
	}

	return i.bindAntigravityConversation(candidate)
}

// UpdateAntigravitySession refreshes the bound Antigravity conversation ID,
// rate-limited to avoid unnecessary filesystem reads on render/status ticks.
// A durable binding stops the scan entirely; only an unbound session, or one
// whose SQLite write still has to be retried, reads the cache again.
func (i *Instance) UpdateAntigravitySession() {
	if i.Tool != "antigravity" {
		return
	}
	i.mu.Lock()
	if i.AntigravitySessionID != "" {
		i.mu.Unlock()
		return
	}
	if !i.lastAntigravityScanAt.IsZero() && time.Since(i.lastAntigravityScanAt) < antigravityScanMinInterval {
		i.mu.Unlock()
		return
	}
	i.lastAntigravityScanAt = time.Now()
	i.mu.Unlock()

	i.SyncAntigravitySessionID()
}

func (i *Instance) postStartSyncAntigravity(maxWait time.Duration) {
	if i.Tool != "antigravity" {
		return
	}
	if maxWait <= 0 || maxWait > AntigravityConfirmWait {
		maxWait = AntigravityConfirmWait
	}
	i.WaitForAntigravitySession(maxWait)
}

// WaitForAntigravitySession polls discovery until it binds a conversation or
// the deadline passes. A workspace binding needs two sightings, so a single
// scan right after launch (or before a CLI fork) would report "not forkable"
// for a session that is about to bind.
func (i *Instance) WaitForAntigravitySession(maxWait time.Duration) string {
	if i.Tool != "antigravity" {
		return ""
	}
	if maxWait <= 0 {
		maxWait = AntigravityConfirmWait
	}
	deadline := time.Now().Add(maxWait)
	for {
		if id := i.SyncAntigravitySessionID(); id != "" {
			return id
		}
		if !time.Now().Before(deadline) {
			return ""
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// forkAntigravityInPane sends /fork through the ready composer and stops the
// spawned pane when the send fails, so a child no caller can manage never
// keeps running in tmux.
func (i *Instance) forkAntigravityInPane() error {
	if i.tmuxSession == nil {
		return fmt.Errorf("sending /fork to Antigravity session: tmux session not initialized")
	}
	if err := send.WaitForAgentReady(i.tmuxSession, i.Tool, antigravityForkReadyTimeout, send.PromptGates{
		ClaudeComposer:      IsClaudeCompatible(i.Tool),
		CodexPrompt:         IsCodexCompatible(i.Tool),
		AntigravityComposer: IsAntigravityCompatible(i.Tool),
	}); err != nil {
		return i.stopAntigravityForkPane(fmt.Errorf("waiting for the Antigravity composer before /fork: %w", err))
	}
	if err := i.sendMessageWhenReady("/fork"); err != nil {
		return i.stopAntigravityForkPane(fmt.Errorf("sending /fork to Antigravity session: %w", err))
	}
	return nil
}

// stopAntigravityForkPane kills the spawned fork pane after a failed /fork so
// no live child is left untracked, and reports both failures when the kill
// fails too.
func (i *Instance) stopAntigravityForkPane(err error) error {
	if i.tmuxSession == nil {
		return err
	}
	if killErr := i.tmuxSession.Kill(); killErr != nil {
		sessionLog.Warn("antigravity_fork_pane_kill_failed", slog.String("error", killErr.Error()))
		return fmt.Errorf("%w (stopping the pane also failed: %v)", err, killErr)
	}
	return err
}

// antigravityKnownConversations snapshots the conversations that already exist
// for this workspace, so a fork wait binds only the conversation /fork creates
// and not a sibling that happened to be newer.
func (i *Instance) antigravityKnownConversations() map[string]bool {
	known := map[string]bool{}
	dataDir := i.antigravityDataDir()
	if dataDir == "" {
		return known
	}
	wantDirs := make([]string, 0, 2)
	if norm := normalizePath(i.EffectiveWorkingDir()); norm != "" {
		wantDirs = append(wantDirs, norm)
	}
	if norm := normalizePath(i.ProjectPath); norm != "" && (len(wantDirs) == 0 || wantDirs[0] != norm) {
		wantDirs = append(wantDirs, norm)
	}
	if len(wantDirs) == 0 {
		return known
	}
	if meta, _, ok := readAntigravityMetadata(filepath.Join(dataDir, "cache", "conversation_metadata.json")); ok {
		for mapID, entry := range meta.Conversations {
			if entry.IsInternal || entry.Summary.Internal {
				continue
			}
			if !antigravityWorkspaceMatches(entry.Summary.WorkspaceURIs, wantDirs) {
				continue
			}
			if id := antigravityConversationEntryID(mapID, entry); id != "" {
				known[id] = true
			}
		}
	}
	if last, ok := readAntigravityLastConversations(filepath.Join(dataDir, "cache", "last_conversations.json")); ok {
		for dir, rawID := range last {
			if !antigravityWorkspaceMatches([]string{dir}, wantDirs) {
				continue
			}
			if id := antigravityValidConversationID(rawID); id != "" {
				known[id] = true
			}
		}
	}
	return known
}

// antigravityConversationsSince lists workspace conversations created or
// updated at or after since. Fork binding requires exactly one of these: a
// sibling fork can create its own child after our launch snapshot, and a
// conversation that existed before /fork was sent cannot be ours.
func antigravityConversationsSince(dataDir string, wantDirs []string, excludeID string, since time.Time) []string {
	if dataDir == "" || len(wantDirs) == 0 {
		return nil
	}
	ids := make([]string, 0, 2)
	if meta, _, ok := readAntigravityMetadata(filepath.Join(dataDir, "cache", "conversation_metadata.json")); ok {
		for mapID, entry := range meta.Conversations {
			if entry.IsInternal || entry.Summary.Internal {
				continue
			}
			id := antigravityConversationEntryID(mapID, entry)
			if id == "" || (excludeID != "" && id == excludeID) {
				continue
			}
			if !antigravityWorkspaceMatches(entry.Summary.WorkspaceURIs, wantDirs) {
				continue
			}
			ts := parseAntigravityTimestamp(entry.Summary.UpdatedAt, entry.LastModifiedTime)
			if ts.IsZero() || ts.Before(since) {
				continue
			}
			ids = append(ids, id)
		}
	}
	if last, ok := readAntigravityLastConversations(filepath.Join(dataDir, "cache", "last_conversations.json")); ok {
		for dir, rawID := range last {
			id := antigravityValidConversationID(rawID)
			if id == "" || (excludeID != "" && id == excludeID) || !antigravityWorkspaceMatches([]string{dir}, wantDirs) {
				continue
			}
			info, err := os.Stat(filepath.Join(dataDir, "conversations", id+".db"))
			if err != nil || info.ModTime().Before(since) {
				continue
			}
			ids = append(ids, id)
		}
	}
	return ids
}

func antigravityUnknownConversations(ids []string, known map[string]bool) []string {
	unknown := make([]string, 0, len(ids))
	for _, id := range ids {
		if !known[id] {
			unknown = append(unknown, id)
		}
	}
	return unknown
}

// waitForAntigravityForkChild waits until /fork creates a conversation that
// did not exist before the send and binds it. The ready prompt can return while
// the parent's composer is still on screen, so an initial message must not be
// sent until the pane is known to target the child.
func (i *Instance) waitForAntigravityForkChild(forkSentAt time.Time, knownBefore map[string]bool, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = antigravityForkChildTimeout
	}
	i.mu.RLock()
	revision := i.antigravityBindingRevision
	if knownBefore == nil {
		knownBefore = i.antigravityForkKnownIDs
	}
	i.mu.RUnlock()
	deadline := time.Now().Add(timeout)
	for {
		i.mu.RLock()
		if i.antigravityDiscoveryStale || i.antigravityBindingRevision != revision {
			i.mu.RUnlock()
			return false
		}
		parentID := strings.TrimSpace(i.antigravityForkParentID)
		currentID := strings.TrimSpace(i.AntigravitySessionID)
		i.mu.RUnlock()
		if currentID != "" && currentID != parentID {
			return true
		}
		if parentID == "" {
			return false // no exclusion to compare against; cannot confirm
		}
		// Exactly one new conversation means /fork produced our child. Two
		// concurrent forks in one workspace make it ambiguous, so keep waiting
		// and let the timeout fail loudly rather than bind a sibling's child.
		newIDs := antigravityUnknownConversations(
			antigravityConversationsSince(i.antigravityDataDir(), i.antigravityWorkspaceDirs(), parentID, forkSentAt),
			knownBefore,
		)
		if len(newIDs) == 1 {
			candidate := newIDs[0]
			if i.antigravitySessionIDBoundElsewhere(candidate) {
				if i.noteAntigravityOwnedCandidate(candidate) {
					sessionLog.Info("antigravity_fork_candidate_owned_elsewhere",
						slog.String("instance_id", logging.SanitizeValue(i.ID)),
						slog.String("session_id", logging.SanitizeValue(candidate)))
				}
				newIDs = nil
			}
			if len(newIDs) == 1 {
				// Hold the sync lock only for the bind, not across the 20s scan
				// window, so a status poll is never blocked behind this wait.
				i.antigravitySyncMu.Lock()
				i.mu.RLock()
				if i.antigravityDiscoveryStale || i.antigravityBindingRevision != revision {
					i.mu.RUnlock()
					i.antigravitySyncMu.Unlock()
					return false
				}
				currentID = strings.TrimSpace(i.AntigravitySessionID)
				parentID = strings.TrimSpace(i.antigravityForkParentID)
				i.mu.RUnlock()
				if currentID != "" && currentID != parentID {
					i.antigravitySyncMu.Unlock()
					return true
				}
				bound := i.bindAntigravityConversation(candidate)
				i.antigravitySyncMu.Unlock()
				if bound == candidate {
					return true
				}
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// CanForkAntigravity reports whether this Antigravity session currently has a
// resolvable conversation ID to fork from.
func (i *Instance) CanForkAntigravity() bool {
	return i.canForkAntigravity(i.DisplayFieldsThreadSafe())
}

// canForkAntigravity is CanForkAntigravity with the tool and wrapper SetField
// writes under mu read by the caller under that lock (#3639).
//
// Every stored field it needs (tool, wrapper, command, bound id, detection
// time) comes from f, so a TUI draw deciding on its non-blocking copy never
// takes mu here (#3639).
func (i *Instance) canForkAntigravity(f DisplayFields) bool {
	tool, wrapper := f.Tool, f.Wrapper
	if tool != "antigravity" {
		return false
	}
	sid := strings.TrimSpace(f.AntigravitySessionID)
	if sid == "" {
		sid = extractAntigravityConversationID(f.Command, f.Wrapper)
	}
	if sid == "" {
		return false
	}
	normalized, err := normalizeToolSessionID(FieldAntigravitySessionID, sid)
	if err != nil || normalized == "" || normalized != sid {
		return false
	}
	if i.SSHHost != "" || i.IsSandboxed() {
		// The fork would run agy locally against a conversation that lives on
		// the parent's host, so reject it rather than launch in the wrong
		// execution scope.
		return false
	}
	detectedAt := f.AntigravityDetectedAt
	explicit := extractAntigravityConversationID(f.Command, f.Wrapper) != ""
	if _, ok := stripAntigravitySessionFlags(antigravityCommandFor(f.Command)); !ok {
		// CanFork drives the TUI/Web affordance; a command the fork builder
		// would refuse must not offer the key in the first place.
		return false
	}
	if _, ok := stripAntigravityConversationFromWrapper(wrapper); !ok {
		return false
	}
	if explicit || (!detectedAt.IsZero() && time.Since(detectedAt) < 5*time.Minute) {
		return true
	}
	return antigravityConversationExistsInDir(i.antigravityDataDir(), normalized)
}

// buildAntigravityForkCommandForTarget builds the one-shot launch command for
// a forked Antigravity CLI session.
//
// Open the parent conversation first. Start or StartWithMessage delivers the
// /fork slash command through tmux once the composer is ready.
func (i *Instance) buildAntigravityForkCommandForTarget(target *Instance, baseCommand string) (string, error) {
	if target == nil {
		return "", fmt.Errorf("cannot build Antigravity fork command: target instance is nil")
	}
	if !i.CanForkAntigravity() {
		return "", fmt.Errorf("cannot fork: no resumable Antigravity conversation")
	}
	parentID, err := normalizeToolSessionID(FieldAntigravitySessionID, i.effectiveAntigravitySessionID())
	if err != nil || parentID == "" {
		return "", fmt.Errorf("cannot fork: invalid Antigravity conversation id")
	}

	resolvedBase := strings.TrimSpace(baseCommand)
	if resolvedBase == "" {
		resolvedBase = GetToolCommand("antigravity")
	} else {
		fields := strings.Fields(resolvedBase)
		if len(fields) > 0 && strings.EqualFold(fields[0], "antigravity") {
			resolvedBase = GetToolCommand("antigravity") + resolvedBase[len(fields[0]):]
		}
	}
	cleanCmd, ok := stripAntigravitySessionFlags(resolvedBase)
	if !ok {
		return "", fmt.Errorf("cannot fork: Antigravity command %q uses shell syntax agent-deck cannot rewrite safely", resolvedBase)
	}
	if cleanCmd == "" {
		cleanCmd = GetToolCommand("antigravity")
	}

	parts := []string{cleanCmd, "--conversation", shellescape.Quote(parentID)}
	if target.ProjectPath != "" && i.ProjectPath != "" &&
		normalizePath(target.ProjectPath) != normalizePath(i.ProjectPath) &&
		!antigravityHasAddDir(cleanCmd, target.ProjectPath) {
		parts = append(parts, "--add-dir", shellescape.Quote(target.ProjectPath))
	}

	return strings.Join(parts, " "), nil
}

// CreateForkedAntigravityInstanceWithOptions creates a forked Antigravity CLI
// instance. Mirrors CreateForkedCodexInstanceWithOptions /
// CreateForkedPiInstanceWithOptions: opts is the shared worktree carrier (only
// WorkDir and Worktree* fields are consumed); launch is deferred via
// ForkStartCommand.
func (i *Instance) CreateForkedAntigravityInstanceWithOptions(
	newTitle, newGroupPath string,
	opts *ClaudeOptions,
) (*Instance, string, error) {
	if !i.CanForkAntigravity() {
		return nil, "", fmt.Errorf("cannot fork: no resumable Antigravity conversation")
	}
	parentID := i.effectiveAntigravitySessionID()

	projectPath := i.ProjectPath
	if opts != nil && opts.WorkDir != "" {
		projectPath = opts.WorkDir
	}

	forked := NewInstance(newTitle, projectPath)
	if newGroupPath != "" {
		forked.GroupPath = newGroupPath
	} else {
		forked.GroupPath = i.GroupPath
	}
	forked.tmuxSession.SetGroupPath(forked.GroupPath)
	forked.Tool = "antigravity"
	forked.setAccountThreadSafe(i.antigravityAccount())
	wrapper, ok := stripAntigravityConversationFromWrapper(i.Wrapper)
	if !ok {
		return nil, "", fmt.Errorf("cannot fork: Antigravity wrapper %q has no {command} placeholder, so its arguments cannot be rewritten safely", i.Wrapper)
	}
	forked.Wrapper = wrapper

	baseCommand, ok := stripAntigravitySessionFlags(i.antigravityCommand())
	if !ok {
		return nil, "", fmt.Errorf("cannot fork: Antigravity command %q uses shell syntax agent-deck cannot rewrite safely", i.antigravityCommand())
	}
	if baseCommand == "" {
		baseCommand = GetToolCommand("antigravity")
	}
	forked.Command = baseCommand

	cmd, err := i.buildAntigravityForkCommandForTarget(forked, i.antigravityCommand())
	if err != nil {
		return nil, "", err
	}
	forked.ForkStartCommand = cmd
	forked.IsForkAwaitingStart = true
	forked.antigravityForkParentID = parentID

	if opts != nil && opts.WorktreePath != "" {
		forked.WorktreePath = opts.WorktreePath
		forked.WorktreeRepoRoot = opts.WorktreeRepoRoot
		forked.WorktreeBranch = opts.WorktreeBranch
	}

	return forked, cmd, nil
}
