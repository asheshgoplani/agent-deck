package tmux

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A no-server proof records that a tmux client on a socket just found no
// server listening there: tmux printed "no server running on <path>"
// (nothing accepts on the socket file) or "error connecting to <path> (No such
// file or directory)" (no socket file). A refusal is a proof only when no
// socket is bound at the path any more (a file an exited server left
// behind): on macOS a busy, live server refuses connects too (#3634), and
// that refusal is recorded as indeterminate instead (socketRefusedRecently,
// refused_socket.go). Every has-session on that socket would
// then exit non-zero, which the liveness probes (existsProbe,
// tmuxSessionExistsOnSocket) read as "gone". With the server gone, 200 stored
// sessions paid 400 has-session forks per `list --json` just to read the same
// answer 400 times. The proof answers those probes without a subprocess.
//
// The proof is only as strong as a has-session would have been at the same
// moment, and stays so:
//
//   - It is recorded only from a completed client's own stderr (never from a
//     timeout, a killed client or a protocol mismatch, which stay
//     indeterminate and keep their "assume alive" verdict).
//   - It is checked against the socket path on every use with one lstat: a
//     server that started since (in this process or any other) has created a
//     new socket file there, so the proof no longer matches and the caller
//     probes as before. No subprocess is needed to see a new server.
//   - It expires after noServerProofTTL, the age a status pass already trusts
//     one listing of a socket for (passSessionListMaxAge in internal/session).
//   - Session.Start, and any tmux command that can start a server
//     (new-session, start-server), drops the socket's proof first.
//   - It is keyed by the socket name plus TMUX_TMPDIR and TMUX, the
//     environment tmux resolves the socket path from.
//
// It never feeds a positive: a socket without a proof probes as before, and a
// cached session listing's negative is still not trusted (#755).
const noServerProofTTL = 250 * time.Millisecond

type noServerProof struct {
	path string
	at   time.Time
	// missing: tmux could not find the socket file. Otherwise the file exists
	// but refused the connection, and file identifies that stale file (device
	// and inode via os.SameFile, plus its modification time, so a new socket
	// that reuses the inode number still reads as different).
	missing bool
	file    fs.FileInfo
	// held: the refusal came from a socket some process still has bound at
	// path, a server that may be busy (#3634). Not a proof: liveness probes
	// read it as indeterminate.
	held bool
	// A negative refusal only applies to the evidence available when the
	// socket was checked. Keep its resolved key for cheap revalidation.
	key   string
	owner recordedServerPID
}

var (
	noServerProofMu sync.Mutex
	noServerProofs  = map[string]noServerProof{}
)

func noServerProofKey(socketName string) string {
	return strings.TrimSpace(socketName) + "\x00" + os.Getenv("TMUX_TMPDIR") + "\x00" + os.Getenv("TMUX")
}

// parseNoServerStderr returns the socket path a tmux client named when it
// found no server, and whether the socket file itself was missing. Only the
// exact one-line diagnostics tmux's client prints for ECONNREFUSED and ENOENT
// qualify; anything else (a mismatch, a permission error, a missing session
// on a live server) is not a proof.
func parseNoServerStderr(stderr string) (path string, missing, ok bool) {
	// Whitespace before the line ending can be part of the socket name.
	line := strings.TrimRight(stderr, "\r\n")
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return "", false, false
	}
	if rest, found := strings.CutPrefix(line, "no server running on "); found {
		path = rest
	} else if rest, found := strings.CutPrefix(line, "error connecting to "); found {
		p, cut := strings.CutSuffix(rest, " (No such file or directory)")
		if !cut {
			return "", false, false
		}
		path, missing = p, true
	} else {
		return "", false, false
	}
	if !filepath.IsAbs(path) {
		return "", false, false
	}
	return path, missing, true
}

// Only use a local, unambiguous label as evidence. Existing nested
// labels remain usable when their spelling needs no normalization.
func validProofSelector(name string) bool {
	name = strings.TrimSpace(name)
	return name == "" || (name != "." && filepath.IsLocal(name) && filepath.Clean(name) == name && !strings.ContainsRune(name, 0))
}

// Explicit tmux socket paths may live outside the default socket directory.
// An ambiguous spelling cannot establish either presence or absence.
func validSocketFilePath(path string) bool {
	return filepath.IsAbs(path) && path != "/" && filepath.Clean(path) == path
}

// socketFile returns the socket file at path, or nil when there is none.
func socketFile(path string) fs.FileInfo {
	if !validSocketFilePath(path) {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSocket == 0 {
		return nil
	}
	return info
}

func socketFileMissing(path string) bool {
	if !validSocketFilePath(path) {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// noteNoServer records a proof for socketName when err is a tmux client that
// ran to a non-zero exit with a no-server diagnostic on its captured stderr.
// Callers pass only errors from a completed, unexpired command. True means
// a potentially live server refused the probe. Keep the previous listing
// with its original timestamp instead of publishing an empty result.
func noteNoServer(socketName string, err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ProcessState == nil || !exitErr.Exited() {
		return false
	}
	return noteNoServerStderr(socketName, string(exitErr.Stderr))
}

// noteNoServerStderr is noteNoServer for a caller that captured stderr itself.
// The socket path is checked right after the client exited: a socket file
// that already looks different (a server came up meanwhile) records nothing.
func noteNoServerStderr(socketName, stderr string) bool {
	if !validProofSelector(socketName) {
		return false
	}
	path, missing, ok := parseNoServerStderr(stderr)
	if !ok {
		return false
	}
	proof := noServerProof{path: path, missing: missing}
	if missing {
		if !socketFileMissing(path) {
			return false
		}
	} else {
		if proof.file = socketFile(path); proof.file == nil {
			return false
		}
		proof.key = serverPIDKey(path)
		proof.owner = ownerAtKey(proof.key)
		proof.held = socketFileHeld(path)
	}
	key := noServerProofKey(socketName)
	noServerProofMu.Lock()
	proof.at = time.Now()
	noServerProofs[key] = proof
	noServerProofMu.Unlock()
	return proof.held
}

// freshNoServerRecord returns socketName's fresh record, re-checked against
// the socket file now. A record that no longer holds is dropped.
func freshNoServerRecord(socketName string) (noServerProof, bool) {
	key := noServerProofKey(socketName)
	noServerProofMu.Lock()
	defer noServerProofMu.Unlock()
	proof, ok := noServerProofs[key]
	if !ok {
		return noServerProof{}, false
	}
	if time.Since(proof.at) >= noServerProofTTL || !proof.stillHolds() {
		delete(noServerProofs, key)
		return noServerProof{}, false
	}
	return proof, true
}

// socketProvenServerless reports whether a fresh proof says socketName has no
// tmux server, re-checked against the socket file now. A refusal by a socket
// that is still bound (a server that may be busy, #3634) is not a proof: that
// record is socketRefusedRecently.
func socketProvenServerless(socketName string) bool {
	proof, ok := freshNoServerRecord(socketName)
	return ok && !proof.held
}

// socketRefusedRecently reports whether a client on socketName was just
// refused by a socket still bound at its path (same file, same mtime): the
// server may be busy (#3634). Liveness probes read it as indeterminate
// without asking tmux again.
func socketRefusedRecently(socketName string) bool {
	proof, ok := freshNoServerRecord(socketName)
	return ok && proof.held
}

// socketUnreachableRecently reports, without a subprocess, that a tmux client
// on socketName would not reach a server right now: no server, or a socket
// that just refused. Only callers that skip optional work (captures,
// pane-exit reads) use it; it says nothing about whether sessions are gone.
func socketUnreachableRecently(socketName string) bool {
	if _, ok := freshNoServerRecord(socketName); !ok {
		return false
	}
	if mismatched, fresh := cachedSocketMismatch(strings.TrimSpace(socketName)); fresh && mismatched {
		return false
	}
	return true
}

func (p noServerProof) stillHolds() bool {
	if p.missing {
		return socketFileMissing(p.path)
	}
	// Do not rerun connects or process checks in the per-row fast path.
	// New evidence invalidates the proof, so the caller probes again.
	if !p.held && (p.owner != ownerAtKey(p.key) || hasListedSessions(p.key)) {
		return false
	}
	now := socketFile(p.path)
	return now != nil && os.SameFile(now, p.file) && now.ModTime().Equal(p.file.ModTime())
}

// forgetNoServerProof drops socketName's proof: a server may start there now.
func forgetNoServerProof(socketName string) {
	key := noServerProofKey(socketName)
	noServerProofMu.Lock()
	delete(noServerProofs, key)
	noServerProofMu.Unlock()
}

// serverStartingCommands are the tmux commands (and aliases) that can start a
// server. Package level, so the #1694 new-session lint does not read this
// list as a spawn.
var serverStartingCommands = map[string]struct{}{
	"new-session": {}, "new": {}, "start-server": {}, "start": {},
}

// forgetNoServerProofIfStarting drops the proof before a tmux command that can
// start a server on socketName. A false match only costs the next probe.
func forgetNoServerProofIfStarting(socketName string, args []string) {
	for _, a := range args {
		if _, ok := serverStartingCommands[a]; ok {
			forgetNoServerProof(socketName)
			return
		}
	}
}

// hasSessionProvenGone reports, without a subprocess, that a has-session on
// socketName would exit non-zero because no server is listening, and that
// hasSessionProbeAssumesAlive would read that exit as "gone". A fresh cached
// protocol-mismatch verdict keeps its "assume alive" reading, so the proof
// stands aside for it.
func hasSessionProvenGone(socketName string) bool {
	if !socketProvenServerless(socketName) {
		return false
	}
	if mismatched, fresh := cachedSocketMismatch(strings.TrimSpace(socketName)); fresh && mismatched {
		return false
	}
	return true
}
