package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Viewer targeting (#3653): show a session in the one terminal where the
// user is reading another session, and leave every other terminal alone.
// `agent-deck switch X --viewer` and `session focus --attach` share it.

// Outcomes of a viewer switch.
const (
	viewerStatusSwitched = "switched"
	viewerStatusNoViewer = "no_viewer"

	// viewerViaTerminal: the viewer's own tmux client was switched (same
	// server) or replaced by an attach of the target (other server).
	viewerViaTerminal = "terminal"
	// viewerViaTUI: the viewer is the agent-deck TUI's attach client.
	viewerViaTUI = "tui"
)

// viewerViewTimeout bounds the list-clients calls of one viewer switch.
const viewerViewTimeout = 3 * time.Second

// viewerDriver is what a viewer switch needs from tmux, injected so the
// decision is testable with fake clients.
type viewerDriver interface {
	// viewersOf lists the people attached to session on socket, or, when
	// session is "", everyone attached anywhere on socket.
	viewersOf(socket, session string) ([]tmux.Viewer, error)
	switchClient(socket, client, target string) error
	detachClient(socket, client string) error
	replaceClient(socket, client string, argv []string) error
	ack(sessionID string)
}

// tmuxViewerDriver is the production viewerDriver.
type tmuxViewerDriver struct{}

func (tmuxViewerDriver) viewersOf(socket, sessionName string) ([]tmux.Viewer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), viewerViewTimeout)
	defer cancel()
	if sessionName == "" {
		return tmux.ListServerViewersWithPID(ctx, socket)
	}
	return tmux.ListViewersWithPID(ctx, socket, sessionName)
}

func (tmuxViewerDriver) switchClient(socket, client, target string) error {
	return tmux.SwitchClient(socket, client, target)
}

func (tmuxViewerDriver) detachClient(socket, client string) error {
	return tmux.DetachClient(socket, client)
}

func (tmuxViewerDriver) replaceClient(socket, client string, argv []string) error {
	return tmux.ReplaceClient(socket, client, argv)
}

func (tmuxViewerDriver) ack(sessionID string) {
	// Best effort, as in SwitchAttachedClients: it only syncs the TUI's
	// cursor and notification bar.
	_ = tmux.WriteAckSignal(sessionID)
}

// viewerSwitchRequest names the viewer to look for and the session to show.
type viewerSwitchRequest struct {
	// ViewerSocket and ViewerSession say whose viewer moves: the tmux
	// session S on its server. ViewerSession "" means the most recently
	// active client anywhere on ViewerSocket.
	ViewerSocket  string
	ViewerSession string
	// ViewerStopped: S is not running, so nobody can be viewing it.
	ViewerStopped bool

	// The target X: its agent-deck id, tmux server and tmux session.
	TargetID      string
	TargetSocket  string
	TargetSession string

	// User is the account whose terminals may be moved.
	User string

	// TUI is the client the agent-deck TUI is paused in (session.TUIAttach),
	// when it recorded one.
	TUI    session.TUIAttach
	HasTUI bool

	// WriteAttachRequest stores the focus_request that makes a resumed TUI
	// attach the target.
	WriteAttachRequest func() error
	// AttachArgv is the command a plain terminal runs to show the target
	// when it sits on another tmux server.
	AttachArgv []string
}

// viewerSwitchOutcome is what a viewer switch did.
type viewerSwitchOutcome struct {
	Status string `json:"status"`
	Via    string `json:"via"`
	// Client is the moved terminal's tty.
	Client string `json:"client,omitempty"`
}

// switchViewer moves the most recently active terminal of req.User that
// views req.ViewerSession to the target, and no other terminal:
//
//   - nobody (of this user) views it: nothing moves, status no_viewer;
//   - same tmux server: `switch-client -c <that client>`, plus the ack
//     signal so a TUI paused in that client follows;
//   - other server and the client is the TUI's: write the attach request,
//     then detach that one client, so the TUI resumes and attaches the
//     target on its own server (its existing attach path);
//   - other server, a plain terminal: `detach-client -E` replaces that
//     client with an attach of the target.
func switchViewer(req viewerSwitchRequest, drv viewerDriver) (viewerSwitchOutcome, error) {
	if req.TargetSession == "" {
		return viewerSwitchOutcome{}, errors.New("the target session has no tmux session")
	}
	if req.ViewerStopped {
		return viewerSwitchOutcome{Status: viewerStatusNoViewer, Via: switchViaNone}, nil
	}
	viewers, err := drv.viewersOf(req.ViewerSocket, req.ViewerSession)
	if err != nil {
		return viewerSwitchOutcome{}, fmt.Errorf("listing the terminals viewing the session: %w", err)
	}
	v, ok := tmux.PickViewer(viewers, req.User)
	if !ok {
		return viewerSwitchOutcome{Status: viewerStatusNoViewer, Via: switchViaNone}, nil
	}
	out := viewerSwitchOutcome{Status: viewerStatusSwitched, Via: viewerViaTerminal, Client: v.TTY}
	if out.Client == "" {
		out.Client = v.Name
	}
	isTUI := req.HasTUI && v.PID > 0 && req.TUI.ClientPID == v.PID &&
		sameTmuxSocket(req.TUI.Socket, req.ViewerSocket)
	if isTUI {
		out.Via = viewerViaTUI
	}

	if sameTmuxSocket(req.ViewerSocket, req.TargetSocket) {
		if err := drv.switchClient(req.ViewerSocket, v.Name, req.TargetSession); err != nil {
			return viewerSwitchOutcome{}, err
		}
		drv.ack(req.TargetID)
		return out, nil
	}

	if isTUI {
		if req.WriteAttachRequest == nil {
			return viewerSwitchOutcome{}, errors.New("no way to ask the TUI to attach the target")
		}
		if err := req.WriteAttachRequest(); err != nil {
			return viewerSwitchOutcome{}, err
		}
		if err := drv.detachClient(req.ViewerSocket, v.Name); err != nil {
			return viewerSwitchOutcome{}, fmt.Errorf("the TUI was asked to open the session, but its tmux client %s could not be detached, so it opens when you return to the session list: %w", out.Client, err)
		}
		return out, nil
	}

	if len(req.AttachArgv) == 0 {
		return viewerSwitchOutcome{}, errors.New("no attach command for a terminal on another tmux server")
	}
	if err := drv.replaceClient(req.ViewerSocket, v.Name, req.AttachArgv); err != nil {
		return viewerSwitchOutcome{}, err
	}
	return out, nil
}

// sameTmuxSocket compares two agent-deck socket names ("" = default server).
func sameTmuxSocket(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// currentUserName is the account whose terminals a viewer switch may move.
func currentUserName() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("looking up the current user: %w", err)
	}
	return u.Username, nil
}

// viewerAttachArgv is the command a terminal on another tmux server runs to
// show id: this binary's own `session attach`, in the same profile.
func viewerAttachArgv(profile, id string) []string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = "agent-deck"
	}
	return []string{exe, "-p", profile, "session", "attach", id}
}

// errViewerTargetNotRunning: the target has no live tmux session to show.
var errViewerTargetNotRunning = errors.New("session is not running")

// buildViewerSwitchRequest fills a request for showing target in the
// terminal viewing viewerOf (nil: the most recently active terminal on the
// target's own tmux server).
func buildViewerSwitchRequest(db *statedb.StateDB, profile string, viewerOf, target *session.Instance, nowNano int64) (viewerSwitchRequest, error) {
	if target == nil {
		return viewerSwitchRequest{}, errors.New("no target session")
	}
	if !target.Exists() {
		return viewerSwitchRequest{}, fmt.Errorf("%w: %q; start it with: agent-deck session start %s", errViewerTargetNotRunning, target.Title, target.ID)
	}
	ts := target.GetTmuxSession()
	if ts == nil || ts.Name == "" {
		return viewerSwitchRequest{}, fmt.Errorf("no tmux session for %q", target.Title)
	}
	me, err := currentUserName()
	if err != nil {
		return viewerSwitchRequest{}, err
	}
	req := viewerSwitchRequest{
		ViewerSocket:  target.TmuxSocketName,
		TargetID:      target.ID,
		TargetSocket:  target.TmuxSocketName,
		TargetSession: ts.Name,
		User:          me,
		AttachArgv:    viewerAttachArgv(profile, target.ID),
	}
	if viewerOf != nil {
		req.ViewerSocket = viewerOf.TmuxSocketName
		// A stopped S has no tmux session and so no viewers ("" would mean
		// anyone on the server).
		vts := viewerOf.GetTmuxSession()
		if vts == nil || vts.Name == "" || !viewerOf.Exists() {
			req.ViewerStopped = true
		} else {
			req.ViewerSession = vts.Name
		}
	}
	if db != nil {
		req.TUI, req.HasTUI = session.ReadTUIAttach(db)
		id := target.ID
		req.WriteAttachRequest = func() error { return session.WriteFocusRequestAttach(db, id, nowNano, true) }
	}
	return req, nil
}
