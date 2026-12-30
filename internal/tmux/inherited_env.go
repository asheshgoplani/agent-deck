package tmux

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// ServerEnvironment returns the environment socketName's tmux server hands to
// a new pane. running is false for a socket without a server, and the
// environment is then this process's own: the server it starts gets that.
func ServerEnvironment(socketName string) (env map[string]string, running bool, err error) {
	out, err := runBoundedOutput(socketName, "show-environment", "-g")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if _, _, none := parseNoServerStderr(string(exitErr.Stderr)); none {
				return childenv.Map(spawnEnv()), false, nil
			}
		}
		return nil, false, err
	}
	return childenv.Map(strings.Split(string(out), "\n")), true, nil
}

// OwnEnvironment returns the variables set for this tmux session itself
// (set-environment -t). They override the server's in a respawned pane. It is
// empty when the session does not exist.
func (s *Session) OwnEnvironment() map[string]string {
	if s == nil {
		return nil
	}
	out, err := runBoundedOutput(s.SocketName, "show-environment", "-t", "="+s.Name)
	if err != nil {
		return nil
	}
	return childenv.Map(strings.Split(string(out), "\n"))
}

// dropInheritedArgs is the `env -u NAME ...` argv in front of the pane's
// process, or nil.
func (s *Session) dropInheritedArgs() []string {
	if len(s.DropInherited) == 0 {
		return nil
	}
	args := []string{"env"}
	for _, name := range s.DropInherited {
		args = append(args, "-u", name)
	}
	return args
}

func (s *Session) withInheritNotice(command string) string {
	if s.InheritNotice == "" {
		return command
	}
	// Joined with "&&" for the cd that cwdAssertCommand puts in front.
	return "{ printf '%s\\n' " + shellescape.Quote(s.InheritNotice) + " >&2 || :; } && " + command
}

// spawnEnv is the environment of a client that may start a tmux server: this
// process's own, plus childenv.OriginVar when it runs in one of agent-deck's
// services or sessions and nothing in it says so.
func spawnEnv() []string {
	// A server keeps its first client's environment. Only the session's
	// new-session -e may carry the deck root, never the server.
	env := childenv.ForSelfReexec(agentpaths.HomeEnv)
	origin := ""
	switch {
	case childenv.Leftover(childenv.Map(env)):
	case childenv.InService():
		origin = "service"
	case inAgentDeckPane():
		origin = "session"
	}
	if origin != "" {
		env = append(env, childenv.OriginVar+"="+origin)
	}
	return env
}

// StartedByAgentDeck reports whether this process runs in one of agent-deck's
// sessions or services, so its environment is not the user's own.
func StartedByAgentDeck() bool { return childenv.Leftover(childenv.Map(spawnEnv())) }

// inAgentDeckPane reports whether this process runs in a pane of an agent-deck
// session. Some of those start without any AGENTDECK_ variable (a shell session
// with a command), so tmux is asked for the name.
func inAgentDeckPane() bool {
	socket, pane := socketPathFromTmuxEnv(os.Getenv("TMUX")), os.Getenv("TMUX_PANE")
	if socket == "" || pane == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, BinaryForSocketPath(socket), "-S", socket, "display-message", "-p", "-t", pane, "#{session_name}") // #nosec G204,G702 -- tmux or the user's configured binary, separate argv, no shell
	cmd.WaitDelay = tmuxSubprocessWaitDelay
	out, err := cmd.Output()
	return err == nil && strings.HasPrefix(string(out), SessionPrefix)
}
