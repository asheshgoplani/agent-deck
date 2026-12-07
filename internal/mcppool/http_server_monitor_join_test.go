package mcppool

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// slowExitHandler delays the monitor goroutine's exit record so a monitor
// that logs after signalling "done" is still logging when Stop returns.
type slowExitHandler struct {
	*logassert.Capture
}

func (h slowExitHandler) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "process_exit") {
		time.Sleep(300 * time.Millisecond)
	}
	return h.Capture.Handle(ctx, r)
}

// TestHTTPServer_StopJoinsMonitorLogging: Stop must not return while the
// process monitor goroutine is still running code outside mu. Before the
// fix the monitor closed processDone and only then logged process_exited,
// so Stop returned first; a test restoring httpLog in Cleanup then raced the
// monitor's read of httpLog (TestHTTPServer_ServerReadyLogRedactsURL under
// -race), and process_exited could land after process_stopped.
func TestHTTPServer_StopJoinsMonitorLogging(t *testing.T) {
	ts, marker := markerHealthServer(t)

	capture := logassert.NewCapture()
	orig := httpLog
	httpLog = slog.New(slowExitHandler{capture})
	t.Cleanup(func() { httpLog = orig })

	server := NewHTTPServer(context.Background(), "join", ts.URL, ts.URL, "sh", fakeMCPArgs(marker), nil, 5*time.Second)
	if err := server.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := server.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	exitIdx, stoppedIdx := -1, -1
	for i, rec := range capture.Records() {
		switch {
		case strings.HasPrefix(rec.Message, "process_exit") && exitIdx < 0:
			exitIdx = i
		case rec.Message == "process_stopped" && stoppedIdx < 0:
			stoppedIdx = i
		}
	}
	if exitIdx < 0 {
		t.Fatal("Stop returned before the monitor goroutine logged the process exit: the monitor outlives Stop")
	}
	if stoppedIdx < 0 {
		t.Fatal("no process_stopped record")
	}
	if exitIdx > stoppedIdx {
		t.Errorf("process exit logged at %d after process_stopped at %d", exitIdx, stoppedIdx)
	}
}
