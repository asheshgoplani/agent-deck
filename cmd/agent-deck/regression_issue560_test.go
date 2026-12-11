package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Regression for #560: launching the agent-deck TUI from inside a plain
// (non-agent-deck) tmux session nested it under that tmux, so Ctrl+Q dropped
// the user back into the outer tmux instead of a shell. Bare `agent-deck`
// inside a foreign tmux must refuse with the opt-in hint and exit 1 before
// the TUI starts, unless AGENT_DECK_ALLOW_OUTER_TMUX is exactly "1"; CLI
// subcommands must keep working there.
func TestRegression_Issue560_TUIRefusesInsideForeignTmux(t *testing.T) {
	bin := channelsCLIBinary(t)
	const foreignTmux = "TMUX=/tmp/tmux-issue560/default,12345,0"

	run := func(t *testing.T, extra []string, args ...string) (stdout, stderr string, code int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.WaitDelay = 5 * time.Second
		// The harness has no PTY; let the TUI path get as far as the
		// outer-tmux guard instead of stopping at the no-terminal check.
		cmd.Env = agentDeckTestEnv(t.TempDir(), append([]string{"AGENT_DECK_ALLOW_NO_TTY=1"}, extra...))
		cmd.Stdin = strings.NewReader("")
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		var exitErr *exec.ExitError
		switch {
		case err == nil:
		case ctx.Err() != nil:
			t.Fatalf("agent-deck %v did not exit within 30s (the TUI started instead of refusing)\nstderr: %s", args, errOut.String())
		case errors.As(err, &exitErr):
			code = exitErr.ExitCode()
		default:
			t.Fatalf("run agent-deck: %v", err)
		}
		return out.String(), errOut.String(), code
	}

	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"no_opt_in", []string{foreignTmux}},
		{"opt_in_not_exactly_1", []string{foreignTmux, "AGENT_DECK_ALLOW_OUTER_TMUX=true"}},
		{"opt_in_empty", []string{foreignTmux, "AGENT_DECK_ALLOW_OUTER_TMUX="}},
	} {
		t.Run("tui_"+tc.name, func(t *testing.T) {
			_, stderr, code := run(t, tc.extra)
			if code != 1 {
				t.Errorf("bare agent-deck inside a foreign tmux exited %d, want 1\nstderr: %s", code, stderr)
			}
			if !strings.Contains(stderr, "AGENT_DECK_ALLOW_OUTER_TMUX=1") {
				t.Errorf("refusal does not name the AGENT_DECK_ALLOW_OUTER_TMUX=1 opt-in\nstderr: %s", stderr)
			}
		})
	}

	t.Run("cli_subcommand_still_works", func(t *testing.T) {
		stdout, stderr, code := run(t, []string{foreignTmux}, "list", "--json")
		if code != 0 {
			t.Fatalf("list --json inside a foreign tmux exited %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if strings.Contains(stderr, "AGENT_DECK_ALLOW_OUTER_TMUX") {
			t.Errorf("CLI subcommand printed the TUI refusal\nstderr: %s", stderr)
		}
	})
}
