package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// seedHoldRows writes n claude/codex/shell rows the way older binaries and
// other processes leave them in state.db.
func seedHoldRows(t testing.TB, s *Storage, n int) {
	t.Helper()
	tools := []string{"shell", "claude", "codex"}
	rows := make([]*statedb.InstanceRow, n)
	for i := range rows {
		id := fmt.Sprintf("hold-%04d", i)
		rows[i] = &statedb.InstanceRow{
			ID: id, Title: id, ProjectPath: "/tmp/p", GroupPath: "work",
			Order: i, Tool: tools[i%3], Status: string(StatusIdle), TmuxSession: "agentdeck_" + id,
			CreatedAt: time.Now().Add(-time.Hour), ToolData: json.RawMessage(`{}`),
		}
	}
	if err := s.db.SaveInstances(rows); err != nil {
		t.Fatal(err)
	}
}

func writeHoldConfig(t *testing.T, body string, mtime time.Time) {
	t.Helper()
	path, err := GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// TestLoadChecksConfigOncePerLoad: loading N sessions reads config.toml
// through several per-session helpers (tool definitions, tmux settings,
// status patterns). Each of those reads used to resolve and stat the file
// again (~11 per session, 17,000 stat calls for a 500-session list); a load
// now checks it once however many sessions there are.
func TestLoadChecksConfigOncePerLoad(t *testing.T) {
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	// A frozen clock keeps a slow (race-enabled, loaded) run inside one hold
	// window; the bound itself is TestHoldUserConfigStalenessIsBounded's.
	frozen := time.Now()
	userConfigNow = func() time.Time { return frozen }
	t.Cleanup(func() { userConfigNow = time.Now })
	writeHoldConfig(t, "[tmux]\n", time.Now().Add(-time.Minute))
	for _, n := range []int{10, 200} {
		t.Run(fmt.Sprintf("sessions=%d", n), func(t *testing.T) {
			s := newTestStorage(t)
			seedHoldRows(t, s, n)
			before := userConfigRevalidations.Load()
			insts, _, err := s.LoadWithGroups()
			if err != nil {
				t.Fatal(err)
			}
			if len(insts) != n {
				t.Fatalf("loaded %d sessions, want %d", len(insts), n)
			}
			if got := userConfigRevalidations.Load() - before; got > 2 {
				t.Fatalf("loading %d sessions checked config.toml %d times, want at most 2", n, got)
			}
		})
	}
}

// TestHoldUserConfigSeesSavesAndLaterEdits: a hold never hides this
// process's own save, and an external edit made during a hold is read by
// the first load after the hold ends.
func TestHoldUserConfigSeesSavesAndLaterEdits(t *testing.T) {
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	writeHoldConfig(t, "[tmux]\nsocket_name = \"one\"\n", time.Now().Add(-time.Minute))

	release := HoldUserConfig()
	if got := GetTmuxSettings().GetSocketName(); got != "one" {
		t.Fatalf("socket under hold = %q, want one", got)
	}

	// In-process save: the cache is cleared, so the hold cannot serve the
	// old value.
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	edited := *cfg
	edited.Tmux.SocketName = "two"
	if err := SaveUserConfig(&edited); err != nil {
		t.Fatal(err)
	}
	if got := GetTmuxSettings().GetSocketName(); got != "two" {
		t.Fatalf("socket after a save under hold = %q, want two", got)
	}

	// External edit during the hold: served from the snapshot until release.
	writeHoldConfig(t, "[tmux]\nsocket_name = \"three\"\n", time.Now().Add(time.Minute))
	if got := GetTmuxSettings().GetSocketName(); got != "two" {
		t.Fatalf("socket after an external edit under hold = %q, want the held two", got)
	}
	release()
	release() // idempotent
	if got := GetTmuxSettings().GetSocketName(); got != "three" {
		t.Fatalf("socket after release = %q, want three", got)
	}
}

// TestHoldUserConfigStalenessIsBounded: holds are process-wide and can
// overlap without end (a web server answering several pollers), so a hold
// may serve the cached config only for userConfigHoldMaxAge after the last
// check. An external edit is then read even while a hold stays open.
func TestHoldUserConfigStalenessIsBounded(t *testing.T) {
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	now := time.Now()
	userConfigNow = func() time.Time { return now }
	t.Cleanup(func() { userConfigNow = time.Now })
	writeHoldConfig(t, "[tmux]\nsocket_name = \"one\"\n", now.Add(-time.Minute))

	release := HoldUserConfig()
	defer release()
	writeHoldConfig(t, "[tmux]\nsocket_name = \"two\"\n", now.Add(time.Minute))
	now = now.Add(userConfigHoldMaxAge / 2)
	if got := GetTmuxSettings().GetSocketName(); got != "one" {
		t.Fatalf("socket inside the hold window = %q, want the held one", got)
	}
	now = now.Add(userConfigHoldMaxAge)
	if got := GetTmuxSettings().GetSocketName(); got != "two" {
		t.Fatalf("socket after the hold window under an open hold = %q, want two (edit must not wait for the hold to end)", got)
	}
	// The fresh check restarts the window: the pass keeps its savings.
	before := userConfigRevalidations.Load()
	for i := 0; i < 50; i++ {
		_, _ = LoadUserConfig()
	}
	if got := userConfigRevalidations.Load() - before; got != 0 {
		t.Fatalf("%d re-checks inside a fresh hold window, want 0", got)
	}
}

// TestHoldUserConfigIgnoresWallClockSteps: the hold window is measured on
// the monotonic clock, so a wall-clock step back (NTP, a manual change)
// cannot make an old check look fresh. A check whose stamp lies ahead of
// the clock (the shape a step back gave the old wall-clock stamps) counts as
// stale, never as fresh for ever.
func TestHoldUserConfigIgnoresWallClockSteps(t *testing.T) {
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	start := time.Now() // carries a monotonic reading
	now := start
	userConfigNow = func() time.Time { return now }
	t.Cleanup(func() { userConfigNow = time.Now })
	writeHoldConfig(t, "[tmux]\nsocket_name = \"one\"\n", start.Add(-time.Minute))

	release := HoldUserConfig()
	defer release()
	writeHoldConfig(t, "[tmux]\nsocket_name = \"two\"\n", start.Add(time.Minute))

	// Past the window on the monotonic clock: the edit is read.
	now = start.Add(2 * userConfigHoldMaxAge)
	if got := GetTmuxSettings().GetSocketName(); got != "two" {
		t.Fatalf("socket after the window = %q, want two", got)
	}

	// A check stamped in the future (reading out of order) is stale, not
	// fresh for ever.
	writeHoldConfig(t, "[tmux]\nsocket_name = \"three\"\n", start.Add(2*time.Minute))
	userConfigValidatedAt.Store(int64(userConfigClock() + time.Hour))
	if got := GetTmuxSettings().GetSocketName(); got != "three" {
		t.Fatalf("socket with a check stamped in the future = %q, want three (negative age must count as stale)", got)
	}
}

// BenchmarkLoadWithGroupsConfigReads: LoadWithGroups over 500 stored
// sessions with a config.toml on disk.
func BenchmarkLoadWithGroupsConfigReads(b *testing.B) {
	ClearUserConfigCache()
	b.Cleanup(ClearUserConfigCache)
	path, err := GetUserConfigPath()
	if err != nil {
		b.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[tmux]\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	db, err := statedb.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		b.Fatal(err)
	}
	s := &Storage{db: db, dbPath: filepath.Join(dir, "state.db"), profile: "_test"}
	seedHoldRows(b, s, 500)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := s.LoadWithGroups(); err != nil {
			b.Fatal(err)
		}
	}
}
