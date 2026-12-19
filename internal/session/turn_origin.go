package session

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Turn origin: who started the turn a session is in right now. The hook
// handler records it on UserPromptSubmit and clears it on Stop, so it is
// set only while an unattended turn runs. Two rules read it:
//
//   - a turn started by a standing order may not add or change orders
//     ("jobs can't make jobs": `agent-deck orders add` refuses), and
//   - a permission prompt in an order or heartbeat turn is denied at once,
//     with a NEED for the owner, instead of waiting for nobody.
//
// A turn the owner started (typed, a chat bridge, anything else) records
// nothing, so a missing file always means "attended".

// Turn origins.
const (
	TurnOriginHeartbeat   = "heartbeat"
	TurnOriginOrderPrefix = "order:"
)

const turnOriginSuffix = ".turn-origin"

// orderWakeRe matches the first line of a standing-order wake
// ("[ORDER <name>] ..."; internal/orders.WakePrefix).
var orderWakeRe = regexp.MustCompile(`^\[ORDER ([a-z0-9][a-z0-9_-]{0,62})\]`)

// TurnOriginForPrompt classifies a prompt: "order:<name>", "heartbeat" or ""
// for an attended turn. A leading send envelope line is skipped, and so is a
// leading <pasted_content …> wrapper, by the same rule parseSendEnvelope
// applies: Claude Code may store a multi-line prompt (every order wake) as a
// paste (issue #3131). The wrapper may sit outside or inside the envelope.
func TurnOriginForPrompt(prompt string) string {
	p, ok := unwrapLeadingPastedContent(prompt)
	if !ok {
		return ""
	}
	if HasSendEnvelope(p) {
		if _, rest, found := strings.Cut(p, "\n"); found {
			if p, ok = unwrapLeadingPastedContent(rest); !ok {
				return ""
			}
		}
	}
	if m := orderWakeRe.FindStringSubmatch(p); m != nil {
		return TurnOriginOrderPrefix + m[1]
	}
	if IsConductorHeartbeatMessage(p) {
		return TurnOriginHeartbeat
	}
	return ""
}

func turnOriginPath(instanceID string) string {
	return filepath.Join(GetHooksDir(), instanceID+turnOriginSuffix)
}

func validTurnOriginID(instanceID string) bool {
	return instanceID != "" && filepath.Base(instanceID) == instanceID && !strings.Contains(instanceID, "..")
}

// RecordTurnOrigin stores the origin of the turn this prompt starts, or
// clears it when the prompt is attended. It records no session id: the hook
// handler uses RecordTurnOriginFor.
func RecordTurnOrigin(instanceID, prompt string) error {
	return RecordTurnOriginFor(instanceID, "", prompt, true)
}

// maxTurnOriginBytes bounds the read of a turn-origin file: an origin line
// and a session id line.
const maxTurnOriginBytes = 1024

// Issue #3617: the turn origin is a safety marker. While it names an order
// or a heartbeat, a permission prompt is denied instead of taking the DSP
// allow path, and `agent-deck orders add` refuses. A hook the handler cannot
// prove to be the session's own Claude (owner=false: the ownership verdict
// is "unknown") may therefore SET it, failing safe, but never take over or
// wipe one it did not set (round 5, exact):
//
//   - the owner's unattended prompt always records (origin, session id),
//     replacing whatever was there;
//   - an unknown hook's unattended prompt records only when NO origin is
//     set (an atomic no-replace link, so it never overwrites one, even in a
//     race). Its origin carries a fresh per-set token, which the hook also
//     leaves in the claim file (<id>.turn-origin-claim: session id + token);
//   - an attended prompt or a Stop clears the origin when the hook is the
//     owner; an unknown hook clears it only when the origin carries a token
//     and the claim names the same token and the hook's own non-empty
//     session id: an origin the owner set (no token) or another hook set
//     (another claim) is never cleared by it, and a stale claim matches no
//     later origin;
//   - a SessionStart (asynchronous, so it may run after the first prompt of
//     the session it starts) clears only an origin left by ANOTHER session,
//     and only for the owner: it never clears the marker of the turn it
//     raced.

const turnOriginClaimSuffix = ".turn-origin-claim"

// Round 6: every set and clear of the origin runs under one per-instance
// lock (<id>.turn-origin.lock in the hooks dir: the in-process mutex plus a
// flock, AcquireConfigFileLockTimeout), so an unknown hook's
// compare-and-delete (its session id and per-set token, checked against the
// claim) and the delete itself are one step: an origin the owner renames
// into place meanwhile is never the one removed. The wait is bounded
// (turnOriginLockWait). When it runs out, the owner goes on without the
// lock (its set must not be lost), an unknown hook's set still links
// (no-replace, it can overwrite nothing), and an unknown hook's clear does
// nothing: fail-safe.
const turnOriginLockWait = 2 * time.Second

// lockTurnOrigin takes the instance's turn-origin lock; release is never
// nil. ok is false when the bounded wait ran out.
func lockTurnOrigin(instanceID string) (release func(), ok bool) {
	if err := os.MkdirAll(GetHooksDir(), 0o700); err != nil {
		return func() {}, false
	}
	l, err := AcquireConfigFileLockTimeout(turnOriginPath(instanceID), turnOriginLockWait)
	if err != nil {
		return func() {}, false
	}
	return l.Release, true
}

func turnOriginClaimPath(instanceID string) string {
	return filepath.Join(GetHooksDir(), instanceID+turnOriginClaimSuffix)
}

// RecordTurnOriginFor stores the origin of the turn this prompt starts, with
// the prompt's session id. An attended prompt clears the origin, subject to
// the ownership rule above.
func RecordTurnOriginFor(instanceID, sessionID, prompt string, owner bool) error {
	if !validTurnOriginID(instanceID) {
		return nil
	}
	sessionID = strings.TrimSpace(sessionID)
	origin := TurnOriginForPrompt(prompt)
	if origin == "" {
		EndTurnOrigin(instanceID, sessionID, owner)
		return nil
	}
	if strings.ContainsAny(sessionID, "\r\n") || len(sessionID) > 256 {
		sessionID = ""
	}
	if err := os.MkdirAll(GetHooksDir(), 0o700); err != nil {
		return err
	}
	release, _ := lockTurnOrigin(instanceID)
	defer release()
	if !owner {
		return setUnknownTurnOrigin(instanceID, origin, sessionID)
	}
	content := origin
	if sessionID != "" {
		content += "\n" + sessionID
	}
	path := turnOriginPath(instanceID)
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(content)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
	} else {
		_ = os.Remove(turnOriginClaimPath(instanceID))
	}
	return werr
}

// setUnknownTurnOrigin is an unknown hook's set: only when no origin is
// set, never replacing one, with a fresh per-set token.
func setUnknownTurnOrigin(instanceID, origin, sessionID string) error {
	if _, _, _, ok := loadTurnOriginFile(instanceID); ok {
		return nil // already unattended: the fail-safe holds, keep it
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(raw[:])
	path := turnOriginPath(instanceID)
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.WriteString(origin + "\n" + sessionID + "\n" + token)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	// link(2) never replaces an existing entry: an origin set meanwhile
	// (by the owner or another hook) wins.
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	if sessionID == "" {
		return nil // nothing to clear it by: only the owner clears it
	}
	return WriteHookMarker(turnOriginClaimPath(instanceID), []byte(sessionID+"\n"+token))
}

// ClearTurnOrigin marks the session's turn as over (Stop), unconditionally.
func ClearTurnOrigin(instanceID string) {
	if !validTurnOriginID(instanceID) {
		return
	}
	release, _ := lockTurnOrigin(instanceID)
	defer release()
	clearTurnOriginLocked(instanceID)
}

func clearTurnOriginLocked(instanceID string) {
	_ = os.Remove(turnOriginPath(instanceID))
	_ = os.Remove(turnOriginClaimPath(instanceID))
}

// EndTurnOrigin is the Stop (or attended prompt) clear: the owner clears
// unconditionally; any other hook only an origin it set itself (its session
// id and the per-set token in the claim), compared and deleted under the
// turn-origin lock.
func EndTurnOrigin(instanceID, sessionID string, owner bool) {
	if owner {
		ClearTurnOrigin(instanceID)
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if !validTurnOriginID(instanceID) || sessionID == "" {
		return
	}
	release, locked := lockTurnOrigin(instanceID)
	defer release()
	if !locked {
		return // fail-safe: an unknown hook never clears unlocked
	}
	_, setBy, token, ok := loadTurnOriginFile(instanceID)
	if !ok || sessionID == "" || setBy != sessionID || token == "" {
		return
	}
	data, err := ReadHookMarker(turnOriginClaimPath(instanceID), maxTurnOriginBytes)
	if err != nil {
		return
	}
	claimSID, claimToken, _ := strings.Cut(string(data), "\n")
	if strings.TrimSpace(claimSID) == sessionID && strings.TrimSpace(claimToken) == token {
		clearTurnOriginLocked(instanceID)
	}
}

// ClearTurnOriginOnSessionStart is the SessionStart clear: only the owner,
// and only an origin another session id (or a legacy file without one) set.
func ClearTurnOriginOnSessionStart(instanceID, sessionID string, owner bool) {
	if !owner {
		return
	}
	if !validTurnOriginID(instanceID) {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	release, _ := lockTurnOrigin(instanceID)
	defer release()
	if _, setBy, _, ok := loadTurnOriginFile(instanceID); ok && (setBy == "" || setBy != sessionID) {
		clearTurnOriginLocked(instanceID)
	}
}

// LoadTurnOrigin returns the origin of the session's current turn ("" when
// attended or unknown).
func LoadTurnOrigin(instanceID string) string {
	origin, _, _, _ := loadTurnOriginFile(instanceID)
	return origin
}

// loadTurnOriginFile reads the origin, the session id that set it and the
// per-set token of an unknown hook's set ("" for the owner's). The file is
// read without following a symlink and only when it is a regular file of
// bounded size.
func loadTurnOriginFile(instanceID string) (origin, sessionID, token string, ok bool) {
	if !validTurnOriginID(instanceID) {
		return "", "", "", false
	}
	data, err := ReadHookMarker(turnOriginPath(instanceID), maxTurnOriginBytes)
	if err != nil {
		return "", "", "", false
	}
	lines := strings.SplitN(string(data), "\n", 3)
	origin = strings.TrimSpace(lines[0])
	if origin == "" {
		return "", "", "", false
	}
	if len(lines) > 1 {
		sessionID = strings.TrimSpace(lines[1])
	}
	if len(lines) > 2 {
		token = strings.TrimSpace(lines[2])
	}
	return origin, sessionID, token, true
}

// IsOrderTurnOrigin reports whether origin is a standing-order turn.
func IsOrderTurnOrigin(origin string) bool {
	return strings.HasPrefix(origin, TurnOriginOrderPrefix)
}
