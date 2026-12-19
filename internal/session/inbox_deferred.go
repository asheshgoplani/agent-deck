package session

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Issue #3617 (round 4): a Claude turn edge the hook handler cannot prove to
// be the instance's own Claude ("unknown") drains nothing synchronously. That
// must be a visible, lossless delay, never a silent drop. While the
// instance's LAST Claude turn edge (UserPromptSubmit or Stop) was deferred,
// the hook handler keeps a marker in the hooks dir naming the reason, and:
//
//   - the TTL sweep never deletes that instance's inbox records;
//   - a wake line typed into that instance's own pane says the records are
//     waiting and names `agent-deck inbox drain --json <id>` instead of
//     "details are in this turn's context";
//   - `session show` and `status -v --json` report inbox_deferred_<reason>
//     with the cure.
//
// The marker is lifted only after a proven own turn edge's drains leave
// nothing pending (round 5): a drain takes what fits its budget, so while a
// backlog remains the marker stays with the reason owner_draining, and the
// sweep keeps sparing it. An unknown edge while the agent proven in this
// receipt generation is still alive (a child of a healthy session) marks
// nothing (owner_proven.go).

// InboxDeferredSuffix names the marker file in the hooks dir.
const InboxDeferredSuffix = ".inbox-deferred"

// maxInboxDeferredBytes bounds the read of the marker: a reason and a time.
const maxInboxDeferredBytes = 512

// InboxDeferredCure is the cure for a session whose own Claude could not be
// proven.
const InboxDeferredCure = "restart this session through Agent Deck"

// InboxDeferredOwnerDraining is the reason while the session's own Claude,
// proven again, is still delivering a backlog that waited.
const InboxDeferredOwnerDraining = "owner_draining"

// inboxDeferredDocs points at the deferral's docs, for a deferral a restart
// does not cure.
const inboxDeferredDocs = "if it stays, see docs/claude-status-hooks.md (Deferred inbox)"

// Cure is what clears this deferral.
func (d InboxDeferral) Cure() string {
	switch d.Reason {
	case InboxDeferredOwnerDraining:
		return "none needed: the session's own Claude delivers the rest on its next turns (or run the drain command)"
	}
	// A restart cures a hand-restarted or unrecorded Claude; it does not
	// cure every reason (an older Claude with no usable session record, a
	// CLAUDE_PROJECT_DIR leaked into the pane with the hook's own value).
	return InboxDeferredCure + "; " + inboxDeferredDocs
}

// InboxDeferral is the state the marker records.
type InboxDeferral struct {
	// Reason is the hook handler's snake_case reason (no_agent_marker,
	// not_the_launched_agent, ...).
	Reason string
	// Since is when the marker was first written for this reason.
	Since time.Time
}

// Code is the reported state: inbox_deferred_<reason>.
func (d InboxDeferral) Code() string { return "inbox_deferred_" + d.Reason }

// InboxDrainCommand is the command that delivers the waiting records by hand.
func InboxDrainCommand(instanceID string) string {
	return "agent-deck inbox drain --json " + instanceID
}

func inboxDeferredPath(instanceID string) string {
	return filepath.Join(GetHooksDir(), instanceID+InboxDeferredSuffix)
}

// sanitizeDeferredReason keeps a reason a short snake_case token.
func sanitizeDeferredReason(reason string) string {
	var b strings.Builder
	for _, r := range reason {
		if b.Len() >= 64 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// RecordInboxDeferred marks the instance's last Claude turn edge as deferred.
// An existing marker keeps its first time, also when the reason changes: the
// records have waited since then.
func RecordInboxDeferred(instanceID, reason string) error {
	if !validTurnOriginID(instanceID) {
		return nil
	}
	reason = sanitizeDeferredReason(reason)
	since := time.Now()
	if d, ok := LoadInboxDeferred(instanceID); ok {
		if d.Reason == reason {
			return nil
		}
		if !d.Since.IsZero() {
			since = d.Since
		}
	}
	if err := os.MkdirAll(GetHooksDir(), 0o700); err != nil {
		return err
	}
	content := reason + "\n" + strconv.FormatInt(since.Unix(), 10)
	return WriteHookMarker(inboxDeferredPath(instanceID), []byte(content))
}

// ClearInboxDeferred removes the marker: the instance's own Claude was proven.
func ClearInboxDeferred(instanceID string) {
	if !validTurnOriginID(instanceID) {
		return
	}
	_ = os.Remove(inboxDeferredPath(instanceID))
}

// LoadInboxDeferred reads the marker (no symlink followed, regular file,
// bounded).
func LoadInboxDeferred(instanceID string) (InboxDeferral, bool) {
	if !validTurnOriginID(instanceID) {
		return InboxDeferral{}, false
	}
	data, err := ReadHookMarker(inboxDeferredPath(instanceID), maxInboxDeferredBytes)
	if err != nil {
		return InboxDeferral{}, false
	}
	first, rest, _ := strings.Cut(string(data), "\n")
	reason := strings.TrimSpace(first)
	if reason == "" {
		return InboxDeferral{}, false
	}
	d := InboxDeferral{Reason: sanitizeDeferredReason(reason)}
	if sec, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil && sec > 0 {
		d.Since = time.Unix(sec, 0)
	}
	return d, true
}

// InboxDeferred reports whether the instance's last Claude turn edge was
// deferred.
func InboxDeferred(instanceID string) bool {
	_, ok := LoadInboxDeferred(instanceID)
	return ok
}

// deferredInboxFiles lists the inbox file names (as SweepInboxByTTL sees
// them) of every instance whose last turn edge was deferred.
func deferredInboxFiles() map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(GetHooksDir())
	if err != nil {
		return out
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, InboxDeferredSuffix) || strings.HasPrefix(name, ".") {
			continue
		}
		id := strings.TrimSuffix(name, InboxDeferredSuffix)
		if InboxDeferred(id) {
			out[sanitizeInboxName(id)+".jsonl"] = true
		}
	}
	return out
}
