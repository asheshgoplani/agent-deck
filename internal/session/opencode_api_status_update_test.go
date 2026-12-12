package session

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestUpdateStatus_OpenCode2RunningJobAndMiss drives updateStatus, the path a
// status sweep already had before this fix. A running job must keep the
// session running. A miss must fall through to the pane instead of inventing
// a running status.
func TestUpdateStatus_OpenCode2RunningJobAndMiss(t *testing.T) {
	skipIfNoTmuxBinary(t)
	pinOpenCodeMajorVersion(t, 2, true)

	const (
		jobSession  = "ses_job"
		missSession = "ses_miss"
	)
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session/active", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !openCodeAPITestAuthed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	mux.HandleFunc("/api/experimental/job", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !openCodeAPITestAuthed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":[{"kind":"shell","sessionID":%q,"status":"running"}]}`, jobSession)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	inst := startOpenCodeAPIPane(t, jobSession)
	stub := openCodeAPIStatusInstance(t, srv.URL, "secret")
	inst.Tool = "opencode"
	inst.Command = stub.Command
	inst.OpenCodePort = 0
	inst.OpenCodeSessionID = jobSession
	inst.CreatedAt = time.Now().Add(-5 * time.Second)
	inst.ForceNextStatusCheck()

	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("updateStatus with a running job: %v", err)
	}
	if hits.Load() == 0 {
		t.Fatal("status pass did not ask the OpenCode service")
	}
	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("running job must keep the session running, got %s", got)
	}

	// The next sweep reuses that answer instead of asking again.
	asked := hits.Load()
	inst.ForceNextStatusCheck()
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("cached updateStatus: %v", err)
	}
	if hits.Load() != asked {
		t.Fatalf("the next status pass asked the service again (%d -> %d); a poll result is reused for a few seconds", asked, hits.Load())
	}
	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("cached running job must stay running, got %s", got)
	}

	inst.OpenCodeSessionID = missSession
	inst.ForceNextStatusCheck()
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("updateStatus on a miss: %v", err)
	}
	if hits.Load() == asked {
		t.Fatal("a different session must be asked, not served the previous session's cache")
	}
	if got := inst.GetStatusThreadSafe(); got == StatusRunning || got == StatusStarting {
		t.Fatalf("API miss must fall through to the pane, got %s", got)
	}

	// Same gates as OpenCodeSSETarget: a disabled switch, or a binary that is
	// not OpenCode 2, must not poll.
	setOpenCodeSSEStatusDisabled(t, inst.Command, true)
	inst.OpenCodeSessionID = "ses_disabled"
	inst.ForceNextStatusCheck()
	asked = hits.Load()
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("updateStatus with disable_sse_status: %v", err)
	}
	if hits.Load() != asked {
		t.Fatalf("disable_sse_status must not poll, hits %d -> %d", asked, hits.Load())
	}

	setOpenCodeSSEStatusDisabled(t, inst.Command, false)
	pinOpenCodeMajorVersion(t, 1, true)
	inst.OpenCodeSessionID = "ses_v1"
	inst.ForceNextStatusCheck()
	asked = hits.Load()
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("updateStatus for OpenCode 1: %v", err)
	}
	if hits.Load() != asked {
		t.Fatalf("a binary that is not OpenCode 2 must not poll, hits %d -> %d", asked, hits.Load())
	}
}

func TestUpdateStatus_OpenCode2ResponseLimit(t *testing.T) {
	skipIfNoTmuxBinary(t)
	pinOpenCodeMajorVersion(t, 2, true)

	// A complete JSON value fits in the first chunk. Even trailing whitespace
	// counts toward the limit, so decoding just a prefix would accept both.
	const active = `{"data":{"ses_limit":{"type":"running"},"ses_over":{"type":"running"}}}`
	padding := strings.Repeat(" ", openCodeSessionResponseLimit-len(active))
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session/active", func(w http.ResponseWriter, _ *http.Request) {
		n := polls.Add(1)
		_, _ = io.WriteString(w, active)
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, padding)
		if n == 2 {
			_, _ = io.WriteString(w, " ")
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	inst := startOpenCodeAPIPane(t, "limit")
	stub := openCodeAPIStatusInstance(t, srv.URL, "")
	inst.Tool, inst.Command = "opencode", stub.Command
	for _, tc := range []struct {
		id   string
		want Status
	}{
		{"ses_limit", StatusRunning},
		{"ses_over", StatusWaiting}, // Rejected poll falls back to the waiting event.
	} {
		inst.OpenCodeSessionID = tc.id
		inst.UpdateOpenCodeSSEStatus("waiting", time.Now())
		inst.ForceNextStatusCheck()
		if err := (&StatusUpdatePass{}).UpdateStatusOnly(inst); err != nil {
			t.Fatal(err)
		}
		if got := inst.GetStatusThreadSafe(); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.id, got, tc.want)
		}
	}
	if got := polls.Load(); got != 2 {
		t.Errorf("got %d active polls, want 2", got)
	}
}

func openCodeAPITestAuthed(r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	return ok && user == "opencode" && pass == "secret"
}

func startOpenCodeAPIPane(t *testing.T, id string) *Instance {
	t.Helper()
	inst := NewInstance("opencode-api-"+id, t.TempDir())
	inst.Tool = "shell"
	inst.Command = "sleep 60"
	if err := inst.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	time.Sleep(2 * time.Second)
	tmux.ExpireStartupWindowForTest(t, inst.tmuxSession)

	return inst
}

func TestUpdateStatus_OpenCode2TurnAndWaiting(t *testing.T) {
	skipIfNoTmuxBinary(t)
	pinOpenCodeMajorVersion(t, 2, true)
	var hits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session/active", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":{"ses_turn":{"type":"running"},"ses_shell":{"type":"running"}}}`))
	})
	mux.HandleFunc("/api/experimental/job", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"sessionID":"ses_shell","status":"running"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	turn := startOpenCodeAPIPane(t, "turn")
	shell := startOpenCodeAPIPane(t, "shell")
	stub := openCodeAPIStatusInstance(t, srv.URL, "")
	turn.OpenCodeSessionID, shell.OpenCodeSessionID = "ses_turn", "ses_shell"
	for _, inst := range []*Instance{turn, shell} {
		inst.Tool, inst.Command = "opencode", stub.Command
	}
	check := func(pass *StatusUpdatePass, inst *Instance, want Status) {
		t.Helper()
		inst.ForceNextStatusCheck()
		if err := pass.UpdateStatusOnly(inst); err != nil {
			t.Fatal(err)
		}
		if got := inst.GetStatusThreadSafe(); got != want {
			t.Errorf("%s: got %s, want %s", inst.OpenCodeSessionID, got, want)
		}
	}

	// A fresh running event is sufficient without service discovery.
	turn.UpdateOpenCodeSSEStatus("running", time.Now())
	start := time.Now()
	check(&StatusUpdatePass{}, turn, StatusRunning)
	t.Logf("fresh running event: %s", time.Since(start))
	if hits.Load() != 0 {
		t.Errorf("fresh running event triggered %d requests", hits.Load())
	}

	// The service sees new turns after an earlier waiting event. Both
	// instances should read the same pair of service-wide lists.
	pass := &StatusUpdatePass{}
	for _, inst := range []*Instance{turn, shell} {
		inst.UpdateOpenCodeSSEStatus("waiting", time.Now())
		check(pass, inst, StatusRunning)
	}

	// Both turns finish within the cache lifetime. Only the shell's
	// independent job should keep its session running.
	turn.UpdateOpenCodeSSEStatus("waiting", time.Now())
	shell.UpdateOpenCodeSSEStatus("waiting", time.Now())
	next := &StatusUpdatePass{}
	check(next, turn, StatusWaiting)
	check(next, shell, StatusRunning)
	if got := hits.Load(); got != 2 {
		t.Errorf("got %d requests, want one pair", got)
	}
	if calls, err := os.ReadFile(stub.Command + ".calls"); err != nil || string(calls) != "call\n" {
		t.Errorf("want one service discovery, got %q (err %v)", calls, err)
	}
}
