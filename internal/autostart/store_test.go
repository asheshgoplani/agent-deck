package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestStoreEnableDisableAndResolve(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "autostart")
	store := NewStore(dir)
	fixedNow := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return fixedNow }

	sessions := map[string]SessionInfo{
		"sess-1": {ID: "sess-1", Title: "pm", Status: "idle"},
		"sess-2": {ID: "sess-2", Title: "worker", Status: "running", Exists: true},
		"sess-3": {ID: "sess-3", Title: "worker", Status: "idle"},
		"sess-4": {ID: "sess-4", Title: "old-desk", Status: "stopped", Archived: true},
		"sess-5": {ID: "sess-5", Title: "remote-desk", Status: "running", Remote: true},
		"sess-6": {ID: "sess-6", Title: " padded ", Status: "idle"},
		"sess-7": {ID: "sess-7", Title: "padded", Status: "idle"},
	}

	// Enable by unique title.
	res, err := store.Enable("pm", sessions)
	if err != nil {
		t.Fatalf("Enable(pm) failed: %v", err)
	}
	if res.ID != "sess-1" || res.Title != "pm" || res.AlreadyEnabled || res.Token == "" {
		t.Fatalf("unexpected enable result: %+v", res)
	}
	firstToken := res.Token

	// Exact whitespace is preserved when matching titles: " padded " must select
	// sess-6 rather than trimming and matching "padded" (sess-7).
	padRes, err := store.Enable(" padded ", sessions)
	if err != nil {
		t.Fatalf("Enable(' padded ') failed: %v", err)
	}
	if padRes.ID != "sess-6" {
		t.Fatalf("Enable(' padded ') selected %q, want sess-6", padRes.ID)
	}
	padDis, err := store.Disable(" padded ", sessions)
	if err != nil || padDis.ID != "sess-6" || !padDis.WasEnabled {
		t.Fatalf("Disable(' padded ') = %+v, err=%v; want sess-6", padDis, err)
	}

	// Whitespace-only input is still rejected.
	if _, err := store.Enable("   ", sessions); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Enable('   ') err = %v, want ErrNotFound", err)
	}

	// Private permissions on enabled.json.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(store.RegistryPath())
		if err != nil {
			t.Fatalf("stat enabled.json: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("enabled.json perm = %o, want 0600", perm)
		}
	}

	// Re-enabling preserves token and refreshes renamed title.
	sessions["sess-1"] = SessionInfo{ID: "sess-1", Title: "pm-renamed", Status: "idle"}
	res2, err := store.Enable("sess-1", sessions)
	if err != nil {
		t.Fatalf("re-Enable(sess-1) failed: %v", err)
	}
	if !res2.AlreadyEnabled || res2.Token != firstToken || res2.Title != "pm-renamed" {
		t.Fatalf("unexpected re-enable result: %+v", res2)
	}

	// Ambiguous title is refused; full ID succeeds.
	if _, err := store.Enable("worker", sessions); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("Enable(ambiguous) err = %v, want ErrAmbiguous", err)
	}
	if _, err := store.Enable("sess-2", sessions); err != nil {
		t.Fatalf("Enable(sess-2) failed: %v", err)
	}

	// Archived, remote, and missing sessions are refused on enable.
	if _, err := store.Enable("old-desk", sessions); err == nil {
		t.Fatal("expected error enabling archived session")
	}
	if _, err := store.Enable("remote-desk", sessions); err == nil {
		t.Fatal("expected error enabling remote session")
	}
	if _, err := store.Enable("does-not-exist", sessions); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Enable(missing) err = %v, want ErrNotFound", err)
	}

	// Disable then re-enable mints a fresh token.
	dis, err := store.Disable("pm-renamed", sessions)
	if err != nil {
		t.Fatalf("Disable(pm-renamed) failed: %v", err)
	}
	if !dis.WasEnabled || dis.MissingCleared || !dis.SessionExisting {
		t.Fatalf("unexpected disable result: %+v", dis)
	}
	res3, err := store.Enable("pm-renamed", sessions)
	if err != nil {
		t.Fatalf("re-enable after disable failed: %v", err)
	}
	if res3.Token == firstToken {
		t.Fatal("expected fresh token after disable/enable toggle")
	}

	// Deleting the session from live storage leaves a stale entry that Disable clears cleanly.
	delete(sessions, "sess-1")
	if _, err := store.Enable("pm-renamed", sessions); err == nil {
		t.Fatal("expected error re-enabling missing session")
	}
	disMissing, err := store.Disable("pm-renamed", sessions)
	if err != nil {
		t.Fatalf("Disable(stale missing) failed: %v", err)
	}
	if !disMissing.WasEnabled || !disMissing.MissingCleared || disMissing.SessionExisting {
		t.Fatalf("unexpected stale disable result: %+v", disMissing)
	}
}

func TestStoreFailClosedOnCorruptJSON(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"invalid_json", "{not-json"},
		{"null_json", "null"},
		{"missing_token", `{"sess-1":{"title":"pm"}}`},
		{"empty_id", `{"":{"title":"pm","token":"abc"}}`},
	}

	for _, tc := range cases {
		t.Run("registry_"+tc.name, func(t *testing.T) {
			store := NewStore(filepath.Join(t.TempDir(), "autostart"))
			if err := os.MkdirAll(store.Dir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(store.RegistryPath(), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ReadRegistry(); err == nil {
				t.Fatalf("expected ReadRegistry error for %s", tc.name)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		content string
	}{
		{"invalid_json", "{bad"},
		{"null_json", "null"},
		{"empty_object", `{}`},
		{"missing_boot", `{"handled":{},"attempts":{}}`},
		{"null_handled", `{"boot_id":"boot","handled":null,"attempts":{}}`},
		{"null_attempts", `{"boot_id":"boot","handled":{},"attempts":null}`},
		{"null_handled_value", `{"boot_id":"boot","handled":{"token":null},"attempts":{}}`},
	} {
		t.Run("ledger_"+tc.name, func(t *testing.T) {
			store := NewStore(filepath.Join(t.TempDir(), "autostart"))
			if err := os.MkdirAll(store.Dir(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(store.LedgerPath(), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ReadLedger(); err == nil {
				t.Fatalf("expected ReadLedger error for %s", tc.name)
			}
		})
	}
}

func TestBuildRows(t *testing.T) {
	sessions := map[string]SessionInfo{
		"s1": {ID: "s1", Title: "Beta", Status: "running", Exists: true},
		"s2": {ID: "s2", Title: "alpha", Status: "error"},
		"s3": {ID: "s3", Title: "Gamma", Status: "idle"},
		"s4": {ID: "s4", Title: "Remote", Status: "running", Remote: true},
		"s5": {ID: "s5", Title: "ManualStop", Status: "stopped", DeliberatelyStopped: true},
		"s6": {ID: "s6", Title: "AuthHeld", Status: "error", AuthHeld: true, AuthRemedy: "run /login"},
	}
	enabled := map[string]Entry{
		"s1": {Title: "Beta", Token: "t1"},
		"s2": {Title: "alpha", Token: "t2"},
		"s5": {Title: "ManualStop", Token: "t5"},
		"s6": {Title: "AuthHeld", Token: "t6"},
		"s9": {Title: "Deleted", Token: "t9"},
	}
	ledger := Ledger{
		BootID:  "boot-a",
		Handled: map[string]bool{"t1": true},
		Attempts: map[string]Attempt{
			"t2": {Count: 3, When: time.Now()},
		},
	}

	rows := BuildRows(sessions, enabled, ledger, "boot-a", 3)
	if len(rows) != 6 {
		t.Fatalf("len(rows) = %d, want 6 (remote excluded, deleted included)", len(rows))
	}
	// Sorted case-insensitively: alpha, AuthHeld, Beta, Deleted, Gamma, ManualStop.
	want := []struct {
		id        string
		enabled   bool
		session   string
		bootState string
	}{
		{"s2", true, "error", "retry-limit (3/3)"},
		{"s6", true, "error", "auth-hold"},
		{"s1", true, "running", "handled"},
		{"s9", true, "missing", "missing"},
		{"s3", false, "idle", "-"},
		{"s5", true, "stopped", "stopped (manual)"},
	}
	for i, w := range want {
		got := rows[i]
		if got.ID != w.id || got.Enabled != w.enabled || got.Session != w.session || got.BootState != w.bootState {
			t.Errorf("row[%d] = %+v, want %+v", i, got, w)
		}
	}
}

func TestStoreDisableLastRemovesStateFiles(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "autostart"))
	sessions := map[string]SessionInfo{
		"s1": {ID: "s1", Title: "one", Status: "running"},
		"s2": {ID: "s2", Title: "two", Status: "running"},
	}
	if _, err := store.Enable("one", sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable("two", sessions); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteLedger(Ledger{BootID: "boot-1", Handled: map[string]bool{"tok": true}, Attempts: map[string]Attempt{}}); err != nil {
		t.Fatal(err)
	}

	// Disabling one of two keeps enabled.json and boot-state.json intact.
	if _, err := store.Disable("one", sessions); err != nil {
		t.Fatal(err)
	}
	if !store.HasRegistry() || !fileExists(store.LedgerPath()) {
		t.Fatal("expected registry and ledger to remain while another session is enabled")
	}

	// Disabling the last session removes both enabled.json and boot-state.json.
	if _, err := store.Disable("two", sessions); err != nil {
		t.Fatal(err)
	}
	if store.HasRegistry() {
		t.Fatalf("expected %s to be removed after disabling last session", store.RegistryPath())
	}
	if fileExists(store.LedgerPath()) {
		t.Fatalf("expected %s to be removed after disabling last session", store.LedgerPath())
	}
}
