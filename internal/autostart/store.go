// Package autostart implements opt-in, once-per-boot session autostart for
// Agent Deck. Only local, non-archived sessions explicitly enabled by the user
// are started, at most once per host boot per enable toggle.
package autostart

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
)

// File names under a profile's autostart state directory.
const (
	RegistryFileName  = "enabled.json"
	LedgerFileName    = "boot-state.json"
	RegistryLockName  = "registry.lock"
	ReconcileLockName = "reconcile.lock"
	DaemonLockName    = "daemon.lock"
)

// Sentinel errors returned by Store operations.
var (
	ErrNotFound  = errors.New("session not found")
	ErrAmbiguous = errors.New("ambiguous session title")
)

// SessionInfo is the minimal view of a session that autostart needs.
type SessionInfo struct {
	ID                  string
	Title               string
	Status              string
	StatusSource        string
	Exists              bool
	ForeignServer       bool
	Archived            bool
	Queued              bool
	Remote              bool
	DeliberatelyStopped bool
	AuthHeld            bool
	AuthRemedy          string
}

// Entry records one opted-in session in enabled.json.
// Token is a random identifier minted when autostart is enabled; disabling and
// re-enabling mints a fresh token so the session can be started again during
// the current boot without resetting other sessions' boot ledger.
type Entry struct {
	Title     string    `json:"title"`
	Token     string    `json:"token"`
	EnabledAt time.Time `json:"enabled_at,omitempty"`
}

// Attempt records the retry count and timestamp for one toggle token during the
// current boot.
type Attempt struct {
	Count int       `json:"count"`
	When  time.Time `json:"when"`
}

// Ledger tracks once-per-boot startup outcomes in boot-state.json.
type Ledger struct {
	BootID   string             `json:"boot_id"`
	Handled  map[string]bool    `json:"handled"`
	Attempts map[string]Attempt `json:"attempts"`
}

func newLedger(bootID string) Ledger {
	return Ledger{
		BootID:   bootID,
		Handled:  make(map[string]bool),
		Attempts: make(map[string]Attempt),
	}
}

// EnableResult describes the outcome of Store.Enable.
type EnableResult struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Token          string `json:"token"`
	AlreadyEnabled bool   `json:"already_enabled"`
}

// DisableResult describes the outcome of Store.Disable.
type DisableResult struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	WasEnabled      bool   `json:"was_enabled"`
	MissingCleared  bool   `json:"missing_cleared,omitempty"`
	SessionExisting bool   `json:"session_existing"`
}

// Row represents one row of `agent-deck autostart list`.
type Row struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Enabled   bool   `json:"enabled"`
	Session   string `json:"session"`
	BootState string `json:"boot_state"`
	Attempts  int    `json:"attempts,omitempty"`
}

// Store persists one profile's autostart registry and per-boot ledger under
// Dir (typically <profileDir>/autostart).
type Store struct {
	dir string
	now func() time.Time
}

// NewStore creates a Store rooted at dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir, now: time.Now}
}

// Dir returns the root directory of the store.
func (s *Store) Dir() string { return s.dir }

// RegistryPath returns the path to enabled.json.
func (s *Store) RegistryPath() string { return filepath.Join(s.dir, RegistryFileName) }

// LedgerPath returns the path to boot-state.json.
func (s *Store) LedgerPath() string { return filepath.Join(s.dir, LedgerFileName) }

// RegistryLockPath returns the path to registry.lock.
func (s *Store) RegistryLockPath() string { return filepath.Join(s.dir, RegistryLockName) }

// ReconcileLockPath returns the path to reconcile.lock.
func (s *Store) ReconcileLockPath() string { return filepath.Join(s.dir, ReconcileLockName) }

// DaemonLockPath returns the path to daemon.lock.
func (s *Store) DaemonLockPath() string { return filepath.Join(s.dir, DaemonLockName) }

func (s *Store) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// HasRegistry reports whether enabled.json exists on disk.
func (s *Store) HasRegistry() bool {
	_, err := os.Stat(s.RegistryPath())
	return err == nil
}

// WithRegistryLock executes fn while holding an exclusive flock on registry.lock.
func (s *Store) WithRegistryLock(fn func() error) error {
	return withFileLock(s.RegistryLockPath(), false, fn)
}

// WithReconcileLock serializes reconciliation passes for this profile across
// every entry point (boot pass, --once, --watch, --all-profiles) while honoring
// ctx cancellation while waiting for the lock.
func (s *Store) WithReconcileLock(ctx context.Context, fn func() error) error {
	return withFileLockContext(ctx, s.ReconcileLockPath(), fn)
}

// TryDaemonLock executes fn while holding a non-blocking exclusive flock on
// daemon.lock. Returns ErrLockBusy if another watch loop is already running.
func (s *Store) TryDaemonLock(fn func() error) error {
	return withFileLock(s.DaemonLockPath(), true, fn)
}

// ReadRegistry reads and strictly validates enabled.json.
// A missing file yields an empty map. Invalid JSON, a JSON null, or an entry
// missing its token returns an error so callers fail closed and refuse to start
// sessions on a corrupt registry.
func (s *Store) ReadRegistry() (map[string]Entry, error) {
	data, err := os.ReadFile(s.RegistryPath())
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]Entry), nil
		}
		return nil, fmt.Errorf("read autostart registry: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("invalid autostart registry %s: expected JSON object", s.RegistryPath())
	}
	var entries map[string]Entry
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, fmt.Errorf("parse autostart registry %s: %w", s.RegistryPath(), err)
	}
	if entries == nil {
		return nil, fmt.Errorf("invalid autostart registry %s: expected JSON object", s.RegistryPath())
	}
	for id, entry := range entries {
		if strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("invalid autostart registry %s: empty session id", s.RegistryPath())
		}
		if strings.TrimSpace(entry.Token) == "" {
			return nil, fmt.Errorf("invalid autostart registry %s: session %q missing token", s.RegistryPath(), id)
		}
	}
	return entries, nil
}

// WriteRegistry atomically writes enabled.json with mode 0600.
func (s *Store) WriteRegistry(entries map[string]Entry) error {
	if entries == nil {
		entries = make(map[string]Entry)
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("encode autostart registry: %w", err)
	}
	data = append(data, '\n')
	if err := atomicfile.WritePrivate(s.RegistryPath(), data); err != nil {
		return fmt.Errorf("write autostart registry: %w", err)
	}
	return nil
}

// ReadLedger reads and strictly validates boot-state.json.
// A missing file yields an empty Ledger. Invalid JSON fails closed so the
// reconciler never double-starts sessions after state corruption.
func (s *Store) ReadLedger() (Ledger, error) {
	data, err := os.ReadFile(s.LedgerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return newLedger(""), nil
		}
		return Ledger{}, fmt.Errorf("read autostart boot ledger: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Ledger{}, fmt.Errorf("invalid autostart boot ledger %s: expected JSON object", s.LedgerPath())
	}
	var l Ledger
	if err := json.Unmarshal(trimmed, &l); err != nil {
		return Ledger{}, fmt.Errorf("parse autostart boot ledger %s: %w", s.LedgerPath(), err)
	}
	if strings.TrimSpace(l.BootID) == "" || l.Handled == nil || l.Attempts == nil {
		return Ledger{}, fmt.Errorf("invalid autostart boot ledger %s: missing boot_id, handled or attempts", s.LedgerPath())
	}
	for token, handled := range l.Handled {
		if strings.TrimSpace(token) == "" || !handled {
			return Ledger{}, fmt.Errorf("invalid autostart boot ledger %s: invalid handled entry", s.LedgerPath())
		}
	}
	return l, nil
}

// WriteLedger atomically writes boot-state.json with mode 0600.
func (s *Store) WriteLedger(l Ledger) error {
	if l.Handled == nil {
		l.Handled = make(map[string]bool)
	}
	if l.Attempts == nil {
		l.Attempts = make(map[string]Attempt)
	}
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return fmt.Errorf("encode autostart boot ledger: %w", err)
	}
	data = append(data, '\n')
	if err := atomicfile.WritePrivate(s.LedgerPath(), data); err != nil {
		return fmt.Errorf("write autostart boot ledger: %w", err)
	}
	return nil
}

// ResolveRef resolves a user-supplied session reference to a session ID.
// Only exact full IDs or exact unique titles are accepted so a typo or short
// prefix can never alter the wrong session's boot policy. Leading and trailing
// whitespace in ref is preserved during matching because session titles can
// contain ordinary spaces.
func ResolveRef(ref string, sessions map[string]SessionInfo, enabled map[string]Entry) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", fmt.Errorf("session reference is required: %w", ErrNotFound)
	}
	if _, ok := sessions[ref]; ok {
		return ref, nil
	}
	if _, ok := enabled[ref]; ok {
		return ref, nil
	}
	matches := make(map[string]struct{})
	for id, sess := range sessions {
		if sess.Title == ref {
			matches[id] = struct{}{}
		}
	}
	for id, entry := range enabled {
		if _, inLive := sessions[id]; !inLive && entry.Title == ref {
			matches[id] = struct{}{}
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no session named %q: %w", ref, ErrNotFound)
	case 1:
		for id := range matches {
			return id, nil
		}
	}
	return "", fmt.Errorf("multiple sessions named %q (%d matches); specify the full session ID: %w", ref, len(matches), ErrAmbiguous)
}

// Enable opts a local, non-archived session into once-per-boot autostart.
// If the session is already enabled, its existing toggle token is preserved and
// its stored title is refreshed if it was renamed.
func (s *Store) Enable(ref string, sessions map[string]SessionInfo) (EnableResult, error) {
	var res EnableResult
	err := s.WithRegistryLock(func() error {
		enabled, err := s.ReadRegistry()
		if err != nil {
			return err
		}
		id, err := ResolveRef(ref, sessions, enabled)
		if err != nil {
			return err
		}
		sess, exists := sessions[id]
		if !exists {
			return fmt.Errorf("cannot enable autostart for missing session %q", ref)
		}
		if sess.Remote {
			return fmt.Errorf("cannot enable autostart for remote session %q", sess.Title)
		}
		if sess.Archived {
			return fmt.Errorf("unarchive session %q before enabling autostart", sess.Title)
		}
		if existing, ok := enabled[id]; ok {
			if existing.Title != sess.Title {
				existing.Title = sess.Title
				enabled[id] = existing
				if err := s.WriteRegistry(enabled); err != nil {
					return err
				}
			}
			res = EnableResult{
				ID:             id,
				Title:          sess.Title,
				Token:          existing.Token,
				AlreadyEnabled: true,
			}
			return nil
		}
		tok, err := newToken()
		if err != nil {
			return err
		}
		enabled[id] = Entry{
			Title:     sess.Title,
			Token:     tok,
			EnabledAt: s.currentTime().UTC(),
		}
		if err := s.WriteRegistry(enabled); err != nil {
			return err
		}
		res = EnableResult{
			ID:             id,
			Title:          sess.Title,
			Token:          tok,
			AlreadyEnabled: false,
		}
		return nil
	})
	return res, err
}

// Disable removes a session from autostart. Turning autostart off never stops a
// running session, and works on removed/missing sessions so stale registrations
// can be cleared cleanly.
func (s *Store) Disable(ref string, sessions map[string]SessionInfo) (DisableResult, error) {
	var res DisableResult
	err := s.WithRegistryLock(func() error {
		enabled, err := s.ReadRegistry()
		if err != nil {
			return err
		}
		id, err := ResolveRef(ref, sessions, enabled)
		if err != nil {
			return err
		}
		sess, exists := sessions[id]
		entry, wasEnabled := enabled[id]
		title := sess.Title
		if !exists {
			title = entry.Title
		}
		if wasEnabled {
			delete(enabled, id)
			if len(enabled) == 0 {
				if err := removeIfExists(s.RegistryPath()); err != nil {
					return fmt.Errorf("remove autostart registry: %w", err)
				}
				if err := removeIfExists(s.LedgerPath()); err != nil {
					return fmt.Errorf("remove autostart boot ledger: %w", err)
				}
			} else if err := s.WriteRegistry(enabled); err != nil {
				return err
			}
		}
		res = DisableResult{
			ID:              id,
			Title:           title,
			WasEnabled:      wasEnabled,
			MissingCleared:  wasEnabled && !exists,
			SessionExisting: exists,
		}
		return nil
	})
	return res, err
}

// BuildRows constructs sorted display rows for all local sessions and any stale
// enabled registrations, annotated with current-boot ledger state.
func BuildRows(sessions map[string]SessionInfo, enabled map[string]Entry, ledger Ledger, bootID string, maxAttempts int) []Row {
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	ids := make(map[string]struct{}, len(sessions)+len(enabled))
	for id, sess := range sessions {
		if sess.Remote {
			continue
		}
		ids[id] = struct{}{}
	}
	for id := range enabled {
		ids[id] = struct{}{}
	}

	sameBoot := bootID != "" && ledger.BootID == bootID
	rows := make([]Row, 0, len(ids))
	for id := range ids {
		sess, inLive := sessions[id]
		entry, isEnabled := enabled[id]
		var title, sessionState string
		if inLive {
			title = sess.Title
			if sess.Archived {
				sessionState = "archived"
			} else if sess.Status != "" {
				sessionState = sess.Status
			} else {
				sessionState = "unknown"
			}
		} else {
			title = entry.Title
			sessionState = "missing"
		}

		bootState := "-"
		attempts := 0
		if isEnabled {
			switch {
			case !inLive:
				bootState = "missing"
			case sess.Archived:
				bootState = "archived"
			case sameBoot && ledger.Handled[entry.Token]:
				bootState = "handled"
			case sess.DeliberatelyStopped && !sess.Exists:
				bootState = "stopped (manual)"
			case sess.AuthHeld && !sess.Exists:
				bootState = "auth-hold"
			case sameBoot:
				if att, ok := ledger.Attempts[entry.Token]; ok && att.Count > 0 {
					attempts = att.Count
					if att.Count >= maxAttempts {
						bootState = fmt.Sprintf("retry-limit (%d/%d)", att.Count, maxAttempts)
					} else {
						bootState = fmt.Sprintf("retrying (%d/%d)", att.Count, maxAttempts)
					}
				} else {
					bootState = "pending"
				}
			default:
				bootState = "pending"
			}
		}

		rows = append(rows, Row{
			ID:        id,
			Title:     title,
			Enabled:   isEnabled,
			Session:   sessionState,
			BootState: bootState,
			Attempts:  attempts,
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		li := strings.ToLower(rows[i].Title)
		lj := strings.ToLower(rows[j].Title)
		if li != lj {
			return li < lj
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}

func newToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate autostart token: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// EnabledIDsInProfileDir returns the set of session IDs opted into autostart
// under profileDir without creating lock files or mutating disk. Returns nil
// when no registry exists or it cannot be read.
func EnabledIDsInProfileDir(profileDir string) map[string]bool {
	if strings.TrimSpace(profileDir) == "" {
		return nil
	}
	entries, err := NewStore(filepath.Join(profileDir, "autostart")).ReadRegistry()
	if err != nil || len(entries) == 0 {
		return nil
	}
	out := make(map[string]bool, len(entries))
	for id := range entries {
		out[id] = true
	}
	return out
}

// IsWorkerScratchPath reports whether p points to or inside an agent-deck
// worker-scratch directory (XDG data dir, legacy ~/.agent-deck, or any
// agent-deck/.agent-deck worker-scratch tree).
func IsWorkerScratchPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	check := func(candidate string) bool {
		clean := filepath.Clean(candidate)
		if root, err := agentpaths.EffectiveDataPath("worker-scratch", "worker-scratch"); err == nil && root != "" {
			rootClean := filepath.Clean(root)
			if resolvedRoot, err := filepath.EvalSymlinks(rootClean); err == nil {
				rootClean = filepath.Clean(resolvedRoot)
			}
			if clean == rootClean || strings.HasPrefix(clean, rootClean+string(os.PathSeparator)) {
				return true
			}
		}
		parts := strings.Split(clean, string(os.PathSeparator))
		for i := 0; i < len(parts)-1; i++ {
			if (parts[i] == ".agent-deck" || parts[i] == "agent-deck") && parts[i+1] == "worker-scratch" {
				return true
			}
		}
		return false
	}
	if check(p) {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != p {
		return check(resolved)
	}
	return false
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
