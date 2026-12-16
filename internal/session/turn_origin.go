package session

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
// is "unknown") may therefore SET it, failing safe, but never wipe one
// another conversation set. The file keeps the session id of the prompt
// that set it, so:
//
//   - an unattended prompt always records (origin, session id);
//   - an attended prompt or a Stop clears it when the hook is the owner, or
//     when it carries the same non-empty session id that set it;
//   - a SessionStart (asynchronous, so it may run after the first prompt of
//     the session it starts) clears only an origin left by ANOTHER session,
//     and only for the owner: it never clears the marker of the turn it
//     raced.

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
	}
	return werr
}

// ClearTurnOrigin marks the session's turn as over (Stop), unconditionally.
func ClearTurnOrigin(instanceID string) {
	if !validTurnOriginID(instanceID) {
		return
	}
	_ = os.Remove(turnOriginPath(instanceID))
}

// EndTurnOrigin is the Stop (or attended prompt) clear: the owner clears
// unconditionally; any other hook only an origin its own session id set.
func EndTurnOrigin(instanceID, sessionID string, owner bool) {
	if owner {
		ClearTurnOrigin(instanceID)
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if _, setBy, ok := loadTurnOriginFile(instanceID); ok && sessionID != "" && setBy == sessionID {
		ClearTurnOrigin(instanceID)
	}
}

// ClearTurnOriginOnSessionStart is the SessionStart clear: only the owner,
// and only an origin another session id (or a legacy file without one) set.
func ClearTurnOriginOnSessionStart(instanceID, sessionID string, owner bool) {
	if !owner {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if _, setBy, ok := loadTurnOriginFile(instanceID); ok && (setBy == "" || setBy != sessionID) {
		ClearTurnOrigin(instanceID)
	}
}

// LoadTurnOrigin returns the origin of the session's current turn ("" when
// attended or unknown).
func LoadTurnOrigin(instanceID string) string {
	origin, _, _ := loadTurnOriginFile(instanceID)
	return origin
}

// loadTurnOriginFile reads the origin and the session id that set it. The
// file is read without following a symlink and only when it is a regular
// file of bounded size.
func loadTurnOriginFile(instanceID string) (origin, sessionID string, ok bool) {
	if !validTurnOriginID(instanceID) {
		return "", "", false
	}
	data, err := ReadHookMarker(turnOriginPath(instanceID), maxTurnOriginBytes)
	if err != nil {
		return "", "", false
	}
	first, rest, _ := strings.Cut(string(data), "\n")
	origin = strings.TrimSpace(first)
	if origin == "" {
		return "", "", false
	}
	return origin, strings.TrimSpace(rest), true
}

// IsOrderTurnOrigin reports whether origin is a standing-order turn.
func IsOrderTurnOrigin(origin string) bool {
	return strings.HasPrefix(origin, TurnOriginOrderPrefix)
}
