package session

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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

	inst := NewInstance("opencode-api-status", t.TempDir())
	inst.Tool = "shell"
	inst.Command = "sleep 60"
	if err := inst.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	time.Sleep(2 * time.Second)
	tmux.ExpireStartupWindowForTest(t, inst.tmuxSession)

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

func openCodeAPITestAuthed(r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	return ok && user == "opencode" && pass == "secret"
}
