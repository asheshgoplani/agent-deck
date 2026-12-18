package tmux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
)

// Viewer targeting (#3653): move the one terminal a person is reading a
// session in, never every client on the server.
//
// The building blocks are here; cmd/agent-deck decides which session's viewer
// to drive and what to do when the target lives on another tmux server.

// viewerPIDFormat is viewerFormat plus the client pid, which the TUI path
// needs to recognise the client the TUI recorded for its attach.
const viewerPIDFormat = viewerFormat + "\t#{client_pid}"

// ListViewersWithPID is ListViewers with each viewer's client pid filled in.
// Same contract: an empty list for a session, or a server, nobody views.
func ListViewersWithPID(ctx context.Context, socketName, sessionName string) ([]Viewer, error) {
	out, err := commandOutput(tmuxExecContext(ctx, socketName, "list-clients", "-t", sessionName, "-F", viewerPIDFormat))
	if err != nil {
		if viewersListingIsEmpty(err) {
			return nil, nil
		}
		return nil, err
	}
	return parseViewers(string(out), ttyOwner)[sessionName], nil
}

// ListServerViewersWithPID returns every viewer on socketName, whatever
// session it shows, most recently active first.
func ListServerViewersWithPID(ctx context.Context, socketName string) ([]Viewer, error) {
	bySession, err := viewersFromListing(commandOutput(tmuxExecContext(ctx, socketName, "list-clients", "-F", viewerPIDFormat)))
	if err != nil {
		return nil, err
	}
	var all []Viewer
	for _, vs := range bySession {
		all = append(all, vs...)
	}
	sortViewersByActivity(all)
	return all, nil
}

// sortViewersByActivity orders viewers most recently active first; ties keep
// their order (stable), so the pick is deterministic for one listing.
func sortViewersByActivity(viewers []Viewer) {
	sort.SliceStable(viewers, func(i, j int) bool { return viewers[i].Activity.After(viewers[j].Activity) })
}

// PickViewer returns the most recently active viewer that belongs to user.
// A viewer of another account (a client let in with tmux's server-access) or
// of an unknown account is never picked: a session may only drive its own
// user's terminals. ok=false when no viewer qualifies.
func PickViewer(viewers []Viewer, user string) (Viewer, bool) {
	var best Viewer
	found := false
	for _, v := range viewers {
		if user == "" || v.User != user {
			continue
		}
		// Ties (activity has one-second resolution) go to the lower client
		// name, so the pick does not depend on tmux's listing order.
		if !found || v.Activity.After(best.Activity) ||
			(v.Activity.Equal(best.Activity) && v.Name < best.Name) {
			best, found = v, true
		}
	}
	return best, found
}

// SwitchClient moves the one client named client (a tty path from
// list-clients) on socket to targetSession. Both must be on the same tmux
// server: switch-client cannot cross servers.
func SwitchClient(socket, client, targetSession string) error {
	if client == "" || targetSession == "" {
		return errors.New("switch-client needs a client and a target session")
	}
	if err := runBoundedMutation(socket, "switch-client", "-c", client, "-t", targetSession); err != nil {
		return fmt.Errorf("tmux switch-client -c %s -t %s: %w", client, targetSession, err)
	}
	return nil
}

// DetachClient detaches the one client named client on socket.
func DetachClient(socket, client string) error {
	return detachClientNamed(socket, client)
}

// ReplaceClient detaches the one client named client on socket and has the
// client process run argv in its place (`detach-client -E`): the terminal
// that showed a session on this server goes on to show argv's output, which
// is how a terminal moves to a session on another tmux server. Every argv
// element is single-quoted for the shell tmux hands the command to.
func ReplaceClient(socket, client string, argv []string) error {
	if client == "" || len(argv) == 0 {
		return errors.New("replacing a client needs a client and a command")
	}
	cmd := ShellQuoteArgv(argv)
	if err := runBoundedMutation(socket, "detach-client", "-t", client, "-E", cmd); err != nil {
		statusLog.Warn("replace_client_failed",
			slog.String("client", client),
			slog.String("error", err.Error()))
		return fmt.Errorf("tmux detach-client -t %s -E: %w", client, err)
	}
	return nil
}

// ShellQuoteArgv joins argv into one POSIX shell command line, each element
// single-quoted ('it'\”s' for an embedded quote), so no element is ever read
// as shell syntax.
func ShellQuoteArgv(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
