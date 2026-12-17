package cards

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// DetectSharedUID reports whether the card service shares its unix user with
// agent sessions, and why. Every process with the same uid can read this
// process's environment, its helpers' environments and the user's keychain,
// so secret cards are refused there. Tests replace it with a fake; the
// default probes the host.
var DetectSharedUID = func() (bool, string) { return hostProbe().detect() }

// SharedUID runs the current probe.
func SharedUID() (bool, string) { return DetectSharedUID() }

// agentMarkers are environment variables that only agent sessions, their
// tmux panes or card requesters carry.
var agentMarkers = []string{"AGENTDECK_CARD_TOKEN", "AGENTDECK_INSTANCE_ID", "TMUX_PANE"}

type uidProbe struct {
	uid      int
	self     int
	procRoot string
	tmuxDir  string
	getenv   func(string) string
	goos     string
}

func hostProbe() uidProbe {
	tmuxDir := os.Getenv("TMUX_TMPDIR")
	if tmuxDir == "" {
		tmuxDir = "/tmp"
	}
	return uidProbe{uid: os.Getuid(), self: os.Getpid(), procRoot: "/proc", tmuxDir: tmuxDir, getenv: os.Getenv, goos: runtime.GOOS}
}

// detect fails closed: a desk it cannot inspect counts as shared.
func (p uidProbe) detect() (bool, string) {
	if p.getenv("TMUX") != "" {
		return true, "the card service itself runs inside tmux (TMUX is set)"
	}
	for _, key := range agentMarkers {
		if p.getenv(key) != "" {
			return true, "the card service was started from an agent session (" + key + " is set)"
		}
	}
	if why := p.liveTmuxSocket(); why != "" {
		return true, why
	}
	if p.goos != "linux" {
		return true, "cannot inspect other processes of this user on " + p.goos + ", so the desk counts as shared"
	}
	return p.agentProcess()
}

// liveTmuxSocket finds a tmux server of this uid that accepts connections.
// A stale socket file from a stopped server does not count.
func (p uidProbe) liveTmuxSocket() string {
	dir := filepath.Join(p.tmuxDir, "tmux-"+strconv.Itoa(p.uid))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.Type()&os.ModeSocket == 0 {
			continue
		}
		path := filepath.Join(dir, e.Name())
		conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return "a tmux server of this user is running (" + path + ")"
		}
	}
	return ""
}

// agentProcess scans processes of the same uid. If this process can read
// another process's environment, that process can read ours too.
func (p uidProbe) agentProcess() (bool, string) {
	entries, err := os.ReadDir(p.procRoot)
	if err != nil {
		return true, "cannot list " + p.procRoot + ", so the desk counts as shared"
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == p.self || !e.IsDir() {
			continue
		}
		info, err := os.Stat(filepath.Join(p.procRoot, e.Name()))
		if err != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != p.uid {
			continue
		}
		env, err := os.ReadFile(filepath.Join(p.procRoot, e.Name(), "environ")) // #nosec G304 -- /proc/<pid>/environ of the same uid
		if err != nil {
			continue
		}
		for _, entry := range bytes.Split(env, []byte{0}) {
			for _, key := range agentMarkers {
				if bytes.HasPrefix(entry, []byte(key+"=")) {
					clear(env)
					return true, fmt.Sprintf("process %d of this user has %s", pid, key)
				}
			}
		}
		clear(env)
	}
	return false, ""
}

// SharedUIDError explains why a secret card was refused. Its text reaches
// the asking CLI unchanged.
type SharedUIDError struct {
	UID    int
	Reason string
}

func (e *SharedUIDError) Error() string {
	return fmt.Sprintf("secret cards refused: this card service runs as the same unix user (uid %d) as agent sessions (%s), "+
		"so any agent could read the vault session or the keychain entry back. "+
		"Run the card service in its own account: see docs/cards.md#separate-account", e.UID, e.Reason)
}

// OptOutKey is the cards.toml key that allows secret cards on a shared desk.
const OptOutKey = "i_understand_agents_can_read_secrets_on_this_desk"

// secretGuard returns nil when secret cards may run now.
func (d *Desk) secretGuard() error {
	if d.allowShared {
		return nil
	}
	if shared, why := d.probe(); shared {
		return &SharedUIDError{UID: os.Getuid(), Reason: why}
	}
	return nil
}

// StartupNotes are the lines the web service prints when cards are on.
func (d *Desk) StartupNotes() []string {
	notes := []string{"cards: on. Agents can open cards; only the paired phone can answer them (docs/cards.md)."}
	shared, why := d.probe()
	if d.allowShared {
		notes = append(notes, fmt.Sprintf("WARNING: cards: %s = true in cards.toml. Secret cards are ALLOWED even when agents run as this unix user (uid %d). "+
			"Any such agent can read the Bitwarden session or the keychain entry back. Remove the key and use a separate account (docs/cards.md#separate-account).",
			OptOutKey, os.Getuid()))
	}
	if shared {
		if !d.allowShared {
			notes = append(notes, "cards: shared-uid desk: secret cards are refused; approve and pick-one only ("+why+")")
		} else {
			notes = append(notes, "WARNING: cards: shared-uid desk detected ("+why+")")
		}
	}
	return notes
}
