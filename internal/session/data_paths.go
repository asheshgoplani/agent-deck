package session

import (
	"log/slog"
	"os"
	"path/filepath"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var eventLog = logging.ForComponent(logging.CompSession)

func dataPath(name string, markers ...string) (string, error) {
	if len(markers) == 0 {
		markers = []string{name}
	}
	return agentpaths.EffectiveDataPath(name, markers...)
}

func runtimeDataPath(name string) (string, error) {
	return dataPath(filepath.Join("runtime", name), "runtime")
}

func logDataPath(name string) (string, error) {
	return dataPath(filepath.Join("logs", name), "logs")
}

// tempAgentDeckPath is the last-resort location for state when the data dir
// cannot be resolved. It lives under a per-user private temp dir
// ("<TempDir>/.agent-deck-<uid>", 0700, owned by us, not a symlink; see
// agentpaths.SecureTempDir) instead of the shared "<TempDir>/.agent-deck"
// another local user could pre-create or symlink.
//
// With an active AGENT_DECK_HOME there is no fallback: the data dir is the
// home, and it fails to resolve only when the home failed its safety check.
// Moving the deck's state to a temp dir would run it against a different
// store, so refusedHomePath is returned instead.
func tempAgentDeckPath(parts ...string) string {
	if _, ok := agentpaths.HomeOverride(); ok {
		return refusedHomePath(parts...)
	}
	base, note := agentpaths.SecureTempDir(".agent-deck")
	if note != "" {
		eventLog.Warn("private_temp_dir_notice", slog.String("dir", base), slog.String("detail", note))
	}
	all := append([]string{base}, parts...)
	return filepath.Join(all...)
}

// TriageDir returns the directory used for watcher triage session results.
func TriageDir() (string, error) {
	return dataPath("triage", "triage")
}

// refusedHomePath stands in for a path under an active AGENT_DECK_HOME that
// failed its safety check (agentpaths.ValidateHome says why; main refuses to
// start on it). It lies under os.DevNull, which is not a directory, so every
// create, open or read through it fails and no state lands anywhere else.
func refusedHomePath(parts ...string) string {
	home, _ := agentpaths.HomeOverride()
	eventLog.Error("agent_deck_home_refused",
		slog.String("home", agentpaths.DisplayPath(home)),
		slog.String("path", filepath.Join(parts...)))
	all := append([]string{os.DevNull, "agent-deck-home-refused"}, parts...)
	return filepath.Join(all...)
}
