package session

import (
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// secretReaperScript sleeps for $1 seconds, then deletes the remaining
// arguments. The paths are passed as separate argv words, never spliced into
// the script, so nothing in them is interpreted.
const secretReaperScript = `sleep "$1"; shift; command -p rm -f -- "$@"` //nolint:gosec // G101: shell script text, not a credential

// startDetachedSecretReaper starts a detached process (its own session, no
// terminal, stdio closed) that deletes paths once delay has passed. It does
// not depend on the tmux server or on the agent-deck process that starts it:
// a CLI `session start` exits right away, and a tmux server whose only pane
// ended exits too, killing its own background jobs. A var so tests can make
// it fail.
//
// Nobody joins the Wait goroutine: it ends with the reaper, which is detached
// on purpose (Setsid) and outlives a short-lived caller; a long-lived caller
// (TUI, web) reaps it there instead of leaving a zombie.
var startDetachedSecretReaper = func(delay time.Duration, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	secs := int64((delay + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	args := append([]string{"-c", secretReaperScript, "agent-deck-secret-reaper", strconv.FormatInt(secs, 10)}, paths...)
	// #nosec G204 -- fixed script; the paths are separate argv words of our
	// own launch env files (runtime dir + sanitized stem + random hex).
	cmd := exec.Command("/bin/sh", args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Dir = "/"
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
