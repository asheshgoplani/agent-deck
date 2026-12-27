package sendqueue

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

// A sender in a sandbox runs in another PID namespace than its tmux server
// and ends with the sandboxed command. A worker it started would be killed
// with it, at any point of a send, so none is started there.
func TestSpawnWorkerNotStartedOutOfTmuxServerSight(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the tmux server is looked up in /proc")
	}
	// No process has this pid: it is above any the kernel hands out.
	t.Setenv("TMUX", "/tmp/tmux-0/default,2147483646,0")
	// The check is on, also when the test run itself has the way out set.
	t.Setenv("AGENTDECK_SEND_WORKER_HERE", "")
	if err := SpawnWorker("confined-test", "confined-target"); err == nil {
		t.Fatal("SpawnWorker started a worker in a process that cannot see its tmux server; want an error and no worker")
	}
}

// In a pane whose tmux server is in sight the worker starts as before. The
// worker is this test binary: it rejects -p and exits at once.
func TestSpawnWorkerStartsInTmuxServerSight(t *testing.T) {
	t.Setenv("TMUX", fmt.Sprintf("/tmp/tmux-0/default,%d,0", os.Getpid()))
	// The check is on, so the start is the check's answer and not the way
	// out's, also when the test run itself has the way out set.
	t.Setenv("AGENTDECK_SEND_WORKER_HERE", "")
	if err := SpawnWorker("confined-test", "confined-target"); err != nil {
		t.Fatalf("SpawnWorker with the tmux server in sight: %v", err)
	}
}

// The sight check cannot tell a sandbox from a container that uses the host's
// tmux and stays up: there AGENTDECK_SEND_WORKER_HERE=1 starts the worker.
func TestSpawnWorkerStartsOutOfSightWhenToldTo(t *testing.T) {
	t.Setenv("TMUX", "/tmp/tmux-0/default,2147483646,0")
	t.Setenv("AGENTDECK_SEND_WORKER_HERE", "1")
	if err := SpawnWorker("confined-test", "confined-target"); err != nil {
		t.Fatalf("SpawnWorker with AGENTDECK_SEND_WORKER_HERE=1: %v", err)
	}
}
