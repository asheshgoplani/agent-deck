package cards

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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

// agentProcess scans processes of the same uid. It keys on the uid only,
// never the gid, and fails closed: if this process cannot read another
// same-uid process's environment (another gid, not dumpable), that process
// may be an agent, so the desk counts as shared. A /proc that shows no
// process but this one, outside the host PID namespace (a private PID
// namespace), cannot show the agents either, so it counts as shared too.
func (p uidProbe) agentProcess() (bool, string) {
	entries, err := os.ReadDir(p.procRoot)
	if err != nil {
		return true, "cannot list " + p.procRoot + ", so the desk counts as shared"
	}
	others := 0
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == p.self || !e.IsDir() {
			continue
		}
		dir := filepath.Join(p.procRoot, e.Name())
		info, err := os.Stat(dir)
		if gone(err) {
			continue
		}
		if err != nil {
			return true, fmt.Sprintf("cannot inspect process %d (%v), so the desk counts as shared", pid, err)
		}
		others++
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return true, "cannot read process owners in " + p.procRoot + ", so the desk counts as shared"
		}
		if int(st.Uid) != p.uid && !statusUID(filepath.Join(dir, "status"), p.uid) {
			continue
		}
		if comm, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil && bytes.HasPrefix(comm, []byte("tmux")) { // #nosec G304 -- /proc/<pid>/comm
			return true, fmt.Sprintf("process %d of this user is a tmux server or client", pid)
		}
		env, err := os.ReadFile(filepath.Join(dir, "environ")) // #nosec G304 -- /proc/<pid>/environ of the same uid
		if gone(err) {
			continue
		}
		if err != nil {
			return true, fmt.Sprintf("process %d of this user cannot be inspected (%s), so it may be an agent", pid, errText(err))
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
	if others == 0 && !p.initialPIDNamespace() {
		return true, "no other process is visible in " + p.procRoot + " (private PID namespace?), so agents cannot be ruled out"
	}
	return false, ""
}

// initPIDNamespace is the kernel's fixed inode of the initial PID namespace
// (PROC_PID_INIT_INO).
const initPIDNamespace = "pid:[4026531836]"

// initialPIDNamespace reports that /proc is the host's process table. There
// an empty scan means no other process of this user exists (for example on a
// separate account with hidepid); anywhere else it proves nothing.
func (p uidProbe) initialPIDNamespace() bool {
	ns, err := os.Readlink(filepath.Join(p.procRoot, "self", "ns", "pid"))
	return err == nil && ns == initPIDNamespace
}

// statusUID reports whether the Uid line of /proc/<pid>/status names uid as
// its real, effective, saved or filesystem uid. The /proc/<pid> directory of
// a process that is not dumpable is owned by root, so its owner alone would
// hide a same-uid process.
func statusUID(path string, uid int) bool {
	raw, err := os.ReadFile(path) // #nosec G304 -- /proc/<pid>/status
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			for _, f := range strings.Fields(rest) {
				if n, err := strconv.Atoi(f); err == nil && n == uid {
					return true
				}
			}
			return false
		}
	}
	return false
}

// gone reports a process that exited during the scan.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// Caller is the network peer of an agent request: the remote and local
// address of its loopback connection, as the web server saw them.
type Caller struct {
	Remote string
	Local  string
}

// LookupPeerUID returns the uid that owns the client end of the TCP
// connection remote -> local, from /proc/net/tcp and /proc/net/tcp6. It is
// exact: the kernel records the socket owner. Tests replace it.
var LookupPeerUID = func(remote, local string) (int, error) {
	if runtime.GOOS != "linux" {
		return 0, errors.New("peer lookup needs Linux")
	}
	return peerUIDFrom("/proc", remote, local)
}

var (
	errNoPeer     = errors.New("peer connection not found")
	errOrphanPeer = errors.New("the asking socket has no owner (closed already)")
)

func peerUIDFrom(procRoot, remote, local string) (int, error) {
	r, err := netip.ParseAddrPort(remote)
	if err != nil {
		return 0, err
	}
	l, err := netip.ParseAddrPort(local)
	if err != nil {
		return 0, err
	}
	r = netip.AddrPortFrom(r.Addr().Unmap(), r.Port())
	l = netip.AddrPortFrom(l.Addr().Unmap(), l.Port())
	for _, name := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(filepath.Join(procRoot, "net", name)) // #nosec G304 -- fixed /proc path
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 {
				continue
			}
			// The client end: its local address is our remote, and its
			// remote address is our local.
			src, ok1 := procAddr(f[1])
			dst, ok2 := procAddr(f[2])
			if !ok1 || !ok2 || src != r || dst != l {
				continue
			}
			uid, err := strconv.Atoi(f[7])
			if err != nil {
				return 0, err
			}
			inode, err := strconv.ParseUint(f[9], 10, 64)
			if err != nil {
				return 0, err
			}
			// A socket its owner has closed stays in the table as an
			// orphan: inode 0, uid 0. That says nothing about who asked, so
			// it is UNKNOWN. Uid 0 is believed only for a root service.
			if inode == 0 || (uid == 0 && os.Getuid() != 0) {
				return 0, errOrphanPeer
			}
			return uid, nil
		}
	}
	return 0, errNoPeer
}

// procAddr decodes "0100007F:1F90": the address as 32-bit words in host
// byte order, then the port in hex.
func procAddr(s string) (netip.AddrPort, bool) {
	host, port, ok := strings.Cut(s, ":")
	if !ok || (len(host) != 8 && len(host) != 32) {
		return netip.AddrPort{}, false
	}
	pn, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	b := make([]byte, len(host)/2)
	for i := 0; i < len(host); i += 8 {
		w, err := strconv.ParseUint(host[i:i+8], 16, 32)
		if err != nil {
			return netip.AddrPort{}, false
		}
		binary.NativeEndian.PutUint32(b[i/2:], uint32(w))
	}
	addr, ok := netip.AddrFromSlice(b)
	if !ok {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(pn)), true
}

// peerGuard refuses a secret card asked over a connection owned by this
// service's uid, or one whose owner cannot be found.
func (d *Desk) peerGuard(c Caller) error {
	if d.allowShared {
		return nil
	}
	lookup := d.peerUID
	if lookup == nil {
		lookup = LookupPeerUID
	}
	uid, err := lookup(c.Remote, c.Local)
	if err != nil {
		return &SharedUIDError{UID: os.Getuid(), Reason: "cannot tell which unix user asked for this card (" + errText(err) + ")"}
	}
	if uid == os.Getuid() {
		return &SharedUIDError{UID: os.Getuid(), Reason: "the process that asked for this card runs as this same user"}
	}
	return nil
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
	if d.sessionFile != "" {
		// Check the file now, so a bad file is not first noticed after the
		// owner has typed a secret. It is read again at every save.
		if key, err := readSessionFile(d.sessionFile); err != nil {
			notes = append(notes, "WARNING: cards: bitwarden_session_file "+d.sessionFile+" is missing or unsafe (it must be a regular file owned by this user, mode 0600, at most 4 KiB); Bitwarden saves will fail until it is fixed (docs/cards.md#bitwarden-session)")
		} else {
			clear(key)
		}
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
