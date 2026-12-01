package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func getSystemStats(t *testing.T, s *Server) map[string]json.RawMessage {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/system/stats", nil)
	w := httptest.NewRecorder()
	s.handleSystemStats(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", w.Code, w.Body.String())
	}
	var resp map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	return resp
}

// TestHandleSystemStats_AccountsBlock pins the "accounts" block the web
// footer's usage meter reads: per slot the known windows with percent,
// provider reset and level; unknown slots carry their reason and no windows;
// an old snapshot is flagged stale instead of shown as current.
func TestHandleSystemStats_AccountsBlock(t *testing.T) {
	now := time.Now()
	reset := now.Add(80 * time.Minute).Unix()
	s := &Server{cfg: Config{}, accountUsage: func(time.Time) []session.AccountUsage {
		return []session.AccountUsage{
			{
				Name: "personal", Known: true, HasUpdatedAt: true, UpdatedAt: now.Add(-2 * time.Minute),
				FiveHour: session.AccountUsageWindow{Known: true, Percent: 82, ResetsAt: &reset},
				SevenDay: session.AccountUsageWindow{Known: true, Percent: 40},
			},
			{
				Name: "work", Known: true, HasUpdatedAt: true, UpdatedAt: now.Add(-2 * time.Hour),
				FiveHour: session.AccountUsageWindow{Known: true, Percent: 97},
			},
			{Name: "spare", UnknownReason: session.AccountUsageNoFeed},
		}
	}}

	raw, ok := getSystemStats(t, s)["accounts"]
	if !ok {
		t.Fatalf("response has no accounts block")
	}
	var accounts []accountUsageJSON
	if err := json.Unmarshal(raw, &accounts); err != nil {
		t.Fatalf("accounts: %v (%s)", err, raw)
	}
	if len(accounts) != 3 {
		t.Fatalf("got %d accounts, want 3: %s", len(accounts), raw)
	}

	p := accounts[0]
	if p.Name != "personal" || !p.Known || p.Stale {
		t.Fatalf("personal = %+v, want known and fresh", p)
	}
	if p.FiveHour == nil || p.FiveHour.Percent != 82 || p.FiveHour.Level != session.UsageLevelWarn {
		t.Fatalf("personal five_hour = %+v, want 82%% warn", p.FiveHour)
	}
	if p.FiveHour.ResetsAt == nil || *p.FiveHour.ResetsAt != reset {
		t.Fatalf("personal five_hour resets_at = %v, want %d", p.FiveHour.ResetsAt, reset)
	}
	if p.SevenDay == nil || p.SevenDay.Level != session.UsageLevelOK || p.SevenDay.ResetsAt != nil {
		t.Fatalf("personal seven_day = %+v, want 40%% ok without reset", p.SevenDay)
	}
	if p.UpdatedAt != now.Add(-2*time.Minute).Unix() {
		t.Fatalf("personal updated_at = %d", p.UpdatedAt)
	}

	wk := accounts[1]
	if !wk.Stale {
		t.Fatalf("work = %+v, want stale (2h old snapshot)", wk)
	}
	if wk.FiveHour == nil || wk.FiveHour.Level != session.UsageLevelCritical {
		t.Fatalf("work five_hour = %+v, want critical", wk.FiveHour)
	}
	if wk.SevenDay != nil {
		t.Fatalf("work seven_day = %+v, want omitted (never reported)", wk.SevenDay)
	}

	sp := accounts[2]
	if sp.Known || sp.UnknownReason != session.AccountUsageNoFeed || sp.FiveHour != nil || sp.SevenDay != nil || sp.Stale {
		t.Fatalf("spare = %+v, want unknown no_feed without windows", sp)
	}
}

// TestHandleSystemStats_AccountsAbsentWithoutConfig: when the user config
// cannot be loaded (or has no slots) the loader returns nil and the key is
// left out; a non-nil empty result is sent as an empty list.
func TestHandleSystemStats_AccountsAbsentWithoutConfig(t *testing.T) {
	s := &Server{cfg: Config{}, accountUsage: func(time.Time) []session.AccountUsage { return nil }}
	if _, ok := getSystemStats(t, s)["accounts"]; ok {
		t.Fatalf("accounts present for a nil loader result")
	}
	s.accountUsage = func(time.Time) []session.AccountUsage { return []session.AccountUsage{} }
	raw, ok := getSystemStats(t, s)["accounts"]
	if !ok || string(raw) != "[]" {
		t.Fatalf("accounts = %s (present %v), want []", raw, ok)
	}
}

// TestHandleSystemStats_AccountsNeedAuth: the usage block is behind the same
// token as every other stats field.
func TestHandleSystemStats_AccountsNeedAuth(t *testing.T) {
	called := false
	s := &Server{cfg: Config{Token: "secret"}, accountUsage: func(time.Time) []session.AccountUsage {
		called = true
		return []session.AccountUsage{{Name: "personal"}}
	}}
	req := httptest.NewRequest(http.MethodGet, "/api/system/stats", nil)
	w := httptest.NewRecorder()
	s.handleSystemStats(w, req)
	if w.Code != http.StatusUnauthorized || called {
		t.Fatalf("status = %d, loader called = %v; want 401 and no read", w.Code, called)
	}
}

// TestMemoAccountUsage_OneCollectionPerWindow: many tabs polling within the
// stats window cost one collection; the next window (or a clock that went
// backwards) collects again.
func TestMemoAccountUsage_OneCollectionPerWindow(t *testing.T) {
	loads := 0
	memo := memoAccountUsage(5*time.Second, func(time.Time) []session.AccountUsage {
		loads++
		return []session.AccountUsage{{Name: "personal"}}
	})
	t0 := time.Unix(1_800_000_000, 0)
	for i := 0; i < 10; i++ {
		if got := memo(t0.Add(time.Duration(i) * 400 * time.Millisecond)); len(got) != 1 {
			t.Fatalf("memo returned %v", got)
		}
	}
	if loads != 1 {
		t.Fatalf("loads within one window = %d, want 1", loads)
	}
	memo(t0.Add(5 * time.Second))
	if loads != 2 {
		t.Fatalf("loads after the window = %d, want 2", loads)
	}
	memo(t0)
	if loads != 3 {
		t.Fatalf("loads after the clock went back = %d, want 3", loads)
	}
}
