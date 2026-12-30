package desknotify

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/remoteid"
)

// ReadAction identifies the session without carrying its untrusted title or reply.
type ReadAction struct {
	Terminal    []string
	Profile, ID string
	// TerminalFailed reports a failed launch without exposing argv.
	TerminalFailed func()
}

// --action waits for interaction. Keep that wait independent of the notifier
// deadline, sound and hooks. Under load fall back to ordinary banners.
var pendingReads = make(chan struct{}, 16)

func readBanner(ctx context.Context, title, body string, h Hints) error {
	a := h.Read
	if strings.TrimSpace(a.Profile) == "" || len(a.Terminal) == 0 || a.Terminal[0] == "" || !remoteid.ValidSessionID(a.ID) || strings.HasPrefix(a.ID, "-") {
		return errors.New("invalid Read action")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	select {
	case pendingReads <- struct{}{}:
		defer func() { <-pendingReads }()
	default:
		return errors.New("too many pending Read actions")
	}
	args := append([]string{"--action=read=Read"}, notifySendArgs(title, body, h)...)
	output := &cappedBuffer{max: 64}
	cmd := exec.CommandContext(ctx, "notify-send", args...)
	cmd.Stdout = output
	cmd.Env = childenv.WithoutClaudeJobDir()
	killGroupOnCancel(cmd)
	if err := cmd.Run(); err != nil {
		// Once the client started, an expired action wait is a dismissal.
		// Retrying now could show a second banner minutes after the first.
		if cmd.Process != nil && ctx.Err() == context.DeadlineExceeded {
			return nil
		}
		return err
	}
	if output.buf.Len() == 64 || strings.TrimSpace(output.buf.String()) != "read" {
		return nil
	}
	if ctx.Err() != nil {
		return nil // Already clicked, but shutdown or the deadline won.
	}
	// A clicked terminal belongs to the operator and outlives the notification.
	terminal := append([]string(nil), a.Terminal...)
	terminal = append(terminal, exe, "-p", a.Profile, "session", "desktop-read", a.ID)
	// #nosec G204 -- direct argv, no shell or session text.
	viewer := exec.Command(terminal[0], terminal[1:]...)
	viewer.Env = childenv.WithoutClaudeJobDir()
	if err := viewer.Start(); err != nil {
		// The click confirms delivery. Report the configuration problem
		// without logging command arguments or triggering a plain retry.
		if a.TerminalFailed != nil {
			a.TerminalFailed()
		}
		return nil
	}
	go func() { _ = viewer.Wait() }()
	return nil
}
