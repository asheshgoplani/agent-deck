package testutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// PrivateTmuxServerPID starts a tmux server on a private socket of the
// test's own and returns its pid. Cleanup ends only the test's own named
// session (the server then exits by itself).
func PrivateTmuxServerPID(t testing.TB) int {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	dir, err := os.MkdirTemp("", "ad3634k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	const name = "ad3634-nokernel-owner"
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append([]string{"-S", sock, "-f", "/dev/null"}, args...)...)
		cmd.Env = envWithoutTmuxVars()
		return cmd.CombinedOutput()
	}
	if out, err := run("new-session", "-d", "-x", "100", "-y", "30", "-s", name, "sleep 120"); err != nil {
		t.Fatalf("private tmux server: %v: %s", err, out)
	}
	t.Cleanup(func() { _, _ = run("kill-session", "-t", "="+name) })
	out, err := run("display-message", "-p", "-t", "="+name, "#{pid}")
	if err != nil {
		t.Fatalf("private tmux server pid: %v: %s", err, out)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 1 {
		t.Fatalf("private tmux server pid %q: %v", out, err)
	}
	return pid
}
