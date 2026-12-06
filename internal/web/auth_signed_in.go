package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// signedInDevicesFileName holds the devices that recently signed in to the
// web server (auth_throttle.go), so a restart or update does not make the
// owner's phone a stranger that a guessing attack keeps out.
const signedInDevicesFileName = "web-signed-in.json"

// SignedInDevicesPath is the profile's signed-in device list, or "" when
// the profile directory cannot be resolved (the list is then not kept).
func SignedInDevicesPath(profile string) string {
	dir, err := session.GetProfileDir(profile)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, signedInDevicesFileName)
}

// signedInStore reads and writes the signed-in list: device keys (IP
// addresses or /64s) and when each last signed in. No tokens.
type signedInStore struct {
	mu   sync.Mutex // serializes writes
	path string
}

type signedInFile struct {
	Devices map[string]time.Time `json:"devices"`
}

var authLog = logging.ForComponent(logging.CompWeb)

// load returns the stored list, at most authKnownMax of the newest
// entries (knownLocked ignores those older than authKnownTTL). A missing
// or unreadable file is an empty list.
func (s *signedInStore) load() map[string]time.Time {
	out := map[string]time.Time{}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			authLog.Warn("signed_in_devices_read_failed", slog.String("error", err.Error()))
		}
		return out
	}
	var f signedInFile
	if err := json.Unmarshal(raw, &f); err != nil {
		authLog.Warn("signed_in_devices_parse_failed", slog.String("error", err.Error()))
		return out
	}
	keys := make([]string, 0, len(f.Devices))
	for k := range f.Devices {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return f.Devices[keys[i]].After(f.Devices[keys[j]]) })
	for _, k := range keys[:min(len(keys), authKnownMax)] {
		out[k] = f.Devices[k]
	}
	return out
}

// save writes devices atomically with mode 0600. The caller holds s.mu.
func (s *signedInStore) save(devices map[string]time.Time) {
	if err := s.write(devices); err != nil {
		authLog.Warn("signed_in_devices_write_failed", slog.String("error", err.Error()))
	}
}

func (s *signedInStore) write(devices map[string]time.Time) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("creating signed-in devices dir: %w", err)
	}
	raw, err := json.Marshal(signedInFile{Devices: devices})
	if err != nil {
		return fmt.Errorf("encoding signed-in devices: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("writing signed-in devices: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replacing signed-in devices: %w", err)
	}
	return nil
}

// authLockNotice is what the owner is told while a shared lock is on.
const authLockNotice = "someone is guessing your web token; new devices wait until it stops; use a strong token (openssl rand -hex 32 with --token-file)"

// SetAuthLockNotice sets fn to be called (from a request goroutine) each
// time the loopback or overflow lock starts; the TUI shows it in its
// footer. The log and /connect report it without this.
func (s *Server) SetAuthLockNotice(fn func(text string)) {
	s.authLockNotice.Store(&fn)
}

// AuthLockActive reports whether the loopback or overflow lock is on:
// devices that have not signed in recently are being refused.
func (s *Server) AuthLockActive() bool {
	return s.authThrottle.sharedLockedFor() > 0
}

// noteSharedLock reports a shared lock starting.
func (s *Server) noteSharedLock(kind string, until time.Time) {
	authLog.Warn("owner_token_guessing",
		slog.String("lock", kind),
		slog.Time("until", until),
		slog.String("note", authLockNotice))
	if fn := s.authLockNotice.Load(); fn != nil && *fn != nil {
		(*fn)(authLockNotice)
	}
}
