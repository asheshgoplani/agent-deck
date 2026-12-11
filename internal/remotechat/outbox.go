package remotechat

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

var chatLog = logging.ForComponent("remotechat")

// Intent states. An intent moves local-unsent → claimed → handed-off, or
// from claimed to uncertain. Remote delivery states after the hand-off are
// mirrored in RemoteState, not in State.
const (
	// StateLocalUnsent: written here only. The text may still be edited or
	// the intent cancelled.
	StateLocalUnsent = "local-unsent"
	// StateClaimed: one dispatcher holds it (Owner until LeaseUntil) and
	// may have called the remote. From here the text never changes, since
	// the remote may hold a send under this intent's key.
	StateClaimed = "claimed"
	// StateHandedOff: the remote queued it and answered SendID.
	StateHandedOff = "handed-off"
	// StateUncertain: a claim expired without a send_id and the key is too
	// old for a safe keyed retry (KeyWindow). The message may or may not
	// have reached the remote; it is never sent again on its own.
	StateUncertain = "uncertain"
)

// KeyWindow is how long after the first claim a keyed retry is still safe:
// the remote keeps a send's key while it keeps the record
// (sendqueue.RetainFinished, 7 days). A margin of one hour covers clock skew.
const KeyWindow = 7*24*time.Hour - time.Hour

// MaxLease bounds a claim's lease, so a claim taken just inside KeyWindow
// cannot reach past it.
const MaxLease = 10 * time.Minute

// sendIDRE is what a remote send_id looks like. It rides on the remote
// command line later (`session send-status <send_id>`), so nothing else is
// stored.
var sendIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Remote send states that end a send (sendqueue's landed, failed,
// cancelled).
// expired is recorded locally when the remote no longer keeps the send.
var remoteFinal = map[string]bool{"landed": true, "failed": true, "cancelled": true, StateExpired: true}

// Errors returned by outbox operations.
var (
	ErrNotFound     = errors.New("remotechat: no such intent")
	ErrNotEditable  = errors.New("remotechat: the intent was already dispatched")
	ErrClaimed      = errors.New("remotechat: the intent is claimed by another dispatcher")
	ErrNotClaimable = errors.New("remotechat: the intent cannot be claimed")
	ErrUncertain    = errors.New("remotechat: the claim expired too long ago for a safe retry")
	ErrSendID       = errors.New("remotechat: the intent was handed off under another send_id")
)

// Intent is one message the user sent from the Chat view. Its ID is also
// the idempotency key of the remote send (`session send --queue
// --idempotency-key <ID>`), so retrying a claim never queues it twice.
type Intent struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	// Owner and LeaseUntil are the dispatcher holding a claim.
	Owner      string `json:"owner,omitempty"`
	LeaseUntil string `json:"lease_until,omitempty"`
	// FirstClaimAt is when the key was first used against the remote.
	FirstClaimAt string `json:"first_claim_at,omitempty"`
	Claims       int    `json:"claims,omitempty"`
	// SendID is the remote's queued send, set at the hand-off.
	SendID string `json:"send_id,omitempty"`
	// RemoteState, Verdict, Reason and LandedRowID mirror the remote's
	// `session send-status` after the hand-off.
	RemoteState string `json:"remote_state,omitempty"`
	Verdict     string `json:"verdict,omitempty"`
	Reason      string `json:"reason,omitempty"`
	LandedRowID string `json:"landed_row_id,omitempty"`
	// Settled mirrors the remote's settled flag: a typed, submitted or
	// uncertain send whose text was not proven in the transcript; the
	// remote never types it again, so it is final here too.
	Settled bool `json:"settled,omitempty"`
	// LandedSeenAt is when this store first saw LandedRowID (local clock).
	LandedSeenAt string `json:"landed_seen_at,omitempty"`
	// Held is why the remote refused the send before queueing it (the
	// session is gone, a flag was refused). ClaimNext skips a held intent
	// until Edit or Retry clears it, so it does not block later messages.
	Held string `json:"held,omitempty"`
}

// Final reports whether nothing more will happen to the intent: the remote
// ended its send, or it is uncertain.
func (in *Intent) Final() bool {
	return in.State == StateUncertain || (in.State == StateHandedOff && (remoteFinal[in.RemoteState] || in.Settled))
}

// intentIDRE is what an intent id looks like: a valid send idempotency key
// and a plain file name.
var intentIDRE = regexp.MustCompile(`^rc-[0-9]{8}T[0-9]{6}-[0-9a-f]{12}$`)

func newIntentID(now time.Time) (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("remotechat: make an intent id: %w", err)
	}
	return "rc-" + now.UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b[:]), nil
}

func (s *Store) intentPath(id string) (string, error) {
	if !intentIDRE.MatchString(id) {
		return "", fmt.Errorf("%w: invalid id %q", ErrNotFound, id)
	}
	return filepath.Join(s.dir, "outbox", id+".json"), nil
}

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339Nano) }

func parseStamp(v string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

func (s *Store) load(id string) (*Intent, error) {
	path, err := s.intentPath(id)
	if err != nil {
		return nil, err
	}
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	var in Intent
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("remotechat: parse intent %s: %v: %w", id, err, errCorrupt)
	}
	if in.ID != id {
		return nil, fmt.Errorf("remotechat: intent file %s names %q: %w", id, in.ID, errCorrupt)
	}
	return &in, nil
}

func (s *Store) save(in *Intent) error {
	path, err := s.intentPath(in.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return fmt.Errorf("remotechat: encode intent %s: %w", in.ID, err)
	}
	return writeFile(path, append(b, '\n'))
}

// errUnchanged tells update that fn changed nothing: no write, and
// UpdatedAt (which Prune ages by) keeps its value.
var errUnchanged = errors.New("unchanged")

// update runs fn on intent id under the chat lock and saves the result.
func (s *Store) update(id string, fn func(in *Intent) error) (*Intent, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	in, err := s.load(id)
	if err != nil {
		return nil, err
	}
	if err := fn(in); errors.Is(err, errUnchanged) {
		return in, nil
	} else if err != nil {
		return in, err
	}
	in.UpdatedAt = s.stamp()
	if err := s.save(in); err != nil {
		return nil, err
	}
	return in, nil
}

// Add writes a new local-unsent intent for text. Nothing is sent.
func (s *Store) Add(text string) (*Intent, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("remotechat: empty message")
	}
	if len(text) > maxDraftBytes {
		return nil, fmt.Errorf("remotechat: message is larger than %d bytes", maxDraftBytes)
	}
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	now := s.now()
	id, err := newIntentID(now)
	if err != nil {
		return nil, err
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	in := &Intent{ID: id, Text: text, State: StateLocalUnsent, CreatedAt: stamp, UpdatedAt: stamp}
	if err := s.save(in); err != nil {
		return nil, err
	}
	return in, nil
}

// Get returns intent id.
func (s *Store) Get(id string) (*Intent, error) {
	if err := s.checkTree(); err != nil {
		return nil, err
	}
	return s.load(id)
}

// List returns every intent, oldest first. A corrupt intent file (one that
// will never parse) is skipped; any other read error fails the list, so a
// passing error never lets a later message overtake an earlier one.
func (s *Store) List() ([]Intent, error) {
	if err := s.checkTree(); err != nil {
		return nil, err
	}
	return s.list(false)
}

// list is List; quarantine (lock held) renames a corrupt intent file to
// <id>.json.corrupt, kept for the user, so it stops being read.
func (s *Store) list(quarantine bool) ([]Intent, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "outbox"))
	if err != nil {
		return nil, fmt.Errorf("remotechat: list the outbox: %w", err)
	}
	var out []Intent
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !intentIDRE.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		in, err := s.load(id)
		if errors.Is(err, ErrNotFound) {
			continue // removed between ReadDir and the read
		}
		if errors.Is(err, errCorrupt) {
			// One corrupt file must not stop the rest of the outbox.
			if quarantine {
				p, _ := s.intentPath(id)
				if rerr := os.Rename(p, p+".corrupt"); rerr == nil {
					chatLog.Warn("remotechat_intent_quarantined", slog.String("id", id), slog.String("error", err.Error()))
				}
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, *in)
	}
	sortIntents(out)
	return out, nil
}

func sortIntents(v []Intent) {
	sort.SliceStable(v, func(i, j int) bool {
		ti, tj := parseStamp(v[i].CreatedAt), parseStamp(v[j].CreatedAt)
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return v[i].ID < v[j].ID
	})
}

// Edit replaces the text of a local-unsent intent.
func (s *Store) Edit(id, text string) (*Intent, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("remotechat: empty message")
	}
	if len(text) > maxDraftBytes {
		return nil, fmt.Errorf("remotechat: message is larger than %d bytes", maxDraftBytes)
	}
	return s.update(id, func(in *Intent) error {
		if in.State != StateLocalUnsent {
			return ErrNotEditable
		}
		in.Text, in.Held = text, ""
		return nil
	})
}

// Cancel removes a local-unsent intent. A claimed or later intent may be on
// the remote already; cancelling it is the remote queue's job.
func (s *Store) Cancel(id string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	in, err := s.load(id)
	if err != nil {
		return err
	}
	if in.State != StateLocalUnsent {
		return ErrNotEditable
	}
	path, _ := s.intentPath(id)
	return removeFile(path)
}

// Dismiss removes a final intent (see Intent.Final) from the outbox.
func (s *Store) Dismiss(id string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	in, err := s.load(id)
	if err != nil {
		return err
	}
	if !in.Final() && in.Held == "" {
		// A held intent can be dismissed too: the user gives up on it.
		return fmt.Errorf("remotechat: intent %s is not final", id)
	}
	path, _ := s.intentPath(id)
	return removeFile(path)
}

// claimable decides what Claim does with in at now: claim it, or refuse
// with an error. An expired claim whose key is past KeyWindow becomes
// uncertain (changed true, error ErrUncertain).
func claimable(in *Intent, owner string, now time.Time, lease time.Duration) (changed bool, err error) {
	switch in.State {
	case StateLocalUnsent:
		return false, nil
	case StateClaimed:
		if in.Owner != "" && in.Owner != owner && now.Before(parseStamp(in.LeaseUntil)) {
			return false, ErrClaimed
		}
		// The whole new lease must end inside the key window: a send made
		// near its end must still find the key on the remote.
		if first := parseStamp(in.FirstClaimAt); !first.IsZero() && now.Add(lease).Sub(first) > KeyWindow {
			in.State, in.Owner, in.LeaseUntil = StateUncertain, "", ""
			in.Reason = "claim expired without a send_id and the key is too old to retry"
			return true, ErrUncertain
		}
		return false, nil
	}
	return false, ErrNotClaimable
}

// Claim gives intent id to dispatcher owner until now+lease. It succeeds
// for a local-unsent intent, for one already claimed by owner, and for one
// whose claim expired; the flock makes it atomic across processes, so two
// TUIs never both hold it. The caller then sends it under its ID as the
// idempotency key and calls HandOff, or Release when the remote could not
// be reached.
func (s *Store) Claim(id, owner string, lease time.Duration) (*Intent, error) {
	if owner == "" || lease <= 0 || lease > MaxLease {
		return nil, fmt.Errorf("remotechat: a claim needs an owner and a lease of at most %s", MaxLease)
	}
	now := s.now()
	var uncertain bool
	in, err := s.update(id, func(in *Intent) error {
		changed, err := claimable(in, owner, now, lease)
		if changed {
			uncertain = true
			return nil
		}
		if err != nil {
			return err
		}
		in.State, in.Owner = StateClaimed, owner
		in.LeaseUntil = now.Add(lease).UTC().Format(time.RFC3339Nano)
		if in.FirstClaimAt == "" {
			in.FirstClaimAt = now.UTC().Format(time.RFC3339Nano)
		}
		in.Claims++
		return nil
	})
	if err == nil && uncertain {
		return in, ErrUncertain
	}
	return in, err
}

// ClaimNext claims the oldest intent still to be sent, keeping the order
// the user wrote them in: when the oldest pending intent is claimed by
// another live dispatcher, nothing is claimed (nil, nil). It returns nil,
// nil when there is nothing to send. Expired claims past KeyWindow become
// uncertain on the way and are skipped.
func (s *Store) ClaimNext(owner string, lease time.Duration) (*Intent, error) {
	if owner == "" || lease <= 0 || lease > MaxLease {
		return nil, fmt.Errorf("remotechat: a claim needs an owner and a lease of at most %s", MaxLease)
	}
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	list, err := s.listLocked()
	if err != nil {
		return nil, err
	}
	now := s.now()
	for i := range list {
		in := &list[i]
		if (in.State != StateLocalUnsent && in.State != StateClaimed) || in.Held != "" {
			continue
		}
		changed, err := claimable(in, owner, now, lease)
		if changed {
			in.UpdatedAt = s.stamp()
			if err := s.save(in); err != nil {
				return nil, err
			}
			continue
		}
		if errors.Is(err, ErrClaimed) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		in.State, in.Owner = StateClaimed, owner
		in.LeaseUntil = now.Add(lease).UTC().Format(time.RFC3339Nano)
		if in.FirstClaimAt == "" {
			in.FirstClaimAt = now.UTC().Format(time.RFC3339Nano)
		}
		in.Claims++
		in.UpdatedAt = s.stamp()
		if err := s.save(in); err != nil {
			return nil, err
		}
		return in, nil
	}
	return nil, nil
}

// listLocked is List for a caller that holds the lock (which checked the
// tree); corrupt files are set aside.
func (s *Store) listLocked() ([]Intent, error) { return s.list(true) }

// Release ends owner's claim without a send_id. maybeSent says whether
// the remote may have received the send (the call failed on the link or
// timed out). Then the intent stays claimed with an expired lease, so any
// dispatcher retries it under the same key and its text stays fixed.
// When the dispatcher knows nothing reached the remote (it refused before
// sending) and this was the intent's only claim, the intent is
// local-unsent again: editable and cancellable.
func (s *Store) Release(id, owner string, maybeSent bool) (*Intent, error) {
	return s.update(id, func(in *Intent) error {
		if in.State != StateClaimed || in.Owner != owner {
			return ErrNotClaimable
		}
		in.Owner, in.LeaseUntil = "", ""
		if !maybeSent && in.Claims == 1 {
			in.State, in.FirstClaimAt, in.Claims = StateLocalUnsent, "", 0
		}
		return nil
	})
}

// HandOff records the remote's send_id. Any claimed intent accepts it: the
// remote answers every claimant of one key with the same send_id. A
// repeat with the same send_id is a no-op; another send_id is refused.
func (s *Store) HandOff(id, sendID string) (*Intent, error) {
	if !sendIDRE.MatchString(sendID) {
		return nil, fmt.Errorf("remotechat: invalid send_id %q", sendID)
	}
	return s.update(id, func(in *Intent) error {
		switch {
		case in.State == StateHandedOff && in.SendID == sendID:
			return errUnchanged
		case in.State == StateHandedOff:
			return ErrSendID
		case in.State != StateClaimed && in.State != StateUncertain:
			return ErrNotClaimable
		}
		// An uncertain intent that a late answer resolves is handed off:
		// the send_id proves the remote holds it.
		in.State, in.SendID, in.Owner, in.LeaseUntil, in.Reason = StateHandedOff, sendID, "", "", ""
		return nil
	})
}

// RemoteStatus is the part of the remote's `session send-status` the
// outbox mirrors.
type RemoteStatus struct {
	State       string `json:"state"`
	Verdict     string `json:"verdict"`
	Reason      string `json:"reason"`
	LandedRowID string `json:"landed_row_id"`
	Settled     bool   `json:"settled"`
}

// StateExpired is the remote state recorded when the remote no longer
// keeps a send (its send-status answers NOT_FOUND after retention).
const StateExpired = "expired"

// Hold ends owner's claim after the remote refused the send before
// queueing anything, and records why. The intent is skipped by ClaimNext
// until Edit or Retry. When this was its only claim it is local-unsent
// again (editable, cancellable); after an earlier claim, which may have
// queued it, it stays claimed and keeps its text.
func (s *Store) Hold(id, owner, reason string) (*Intent, error) {
	if reason == "" {
		reason = "refused by the remote"
	}
	return s.update(id, func(in *Intent) error {
		if in.State != StateClaimed || in.Owner != owner {
			return ErrNotClaimable
		}
		in.Owner, in.LeaseUntil, in.Held = "", "", cutText(reason, maxRemoteText)
		if in.Claims == 1 {
			in.State, in.FirstClaimAt, in.Claims = StateLocalUnsent, "", 0
		}
		return nil
	})
}

// MarkUncertain ends owner's claim as uncertain: the remote holds another
// send under this intent's key, so whether this text reached it cannot be
// known and it is never sent again. Dismiss removes it.
func (s *Store) MarkUncertain(id, owner, reason string) (*Intent, error) {
	return s.update(id, func(in *Intent) error {
		if in.State != StateClaimed || in.Owner != owner {
			return ErrNotClaimable
		}
		in.State, in.Owner, in.LeaseUntil, in.Held = StateUncertain, "", "", ""
		in.Reason = cutText(termtext.CleanField(reason), maxRemoteText)
		return nil
	})
}

// Retry clears Held, so the next ClaimNext sends the intent again.
func (s *Store) Retry(id string) (*Intent, error) {
	return s.update(id, func(in *Intent) error {
		if in.Held == "" {
			return errUnchanged
		}
		in.Held = ""
		return nil
	})
}

// Mirror records the remote state of a handed-off intent. Once the remote
// state is final it no longer changes.
func (s *Store) Mirror(id string, st RemoteStatus) (*Intent, error) {
	return s.update(id, func(in *Intent) error {
		if in.State != StateHandedOff {
			return ErrNotClaimable
		}
		if remoteFinal[in.RemoteState] {
			return errUnchanged
		}
		before := *in
		// Remote text: cleaned of terminal controls before it is stored.
		in.RemoteState = cutText(termtext.CleanField(st.State), 64)
		in.Verdict = cutText(termtext.CleanField(st.Verdict), maxRemoteText)
		in.Reason = cutText(termtext.CleanField(st.Reason), maxRemoteText)
		if st.LandedRowID != "" && len(st.LandedRowID) <= 512 && in.LandedRowID != st.LandedRowID {
			in.LandedRowID = st.LandedRowID
			in.LandedSeenAt = s.stamp()
		}
		in.Settled = st.Settled
		if *in == before {
			return errUnchanged
		}
		return nil
	})
}

// Prune removes final intents last updated more than retain ago.
func (s *Store) Prune(retain time.Duration) (int, error) {
	unlock, err := s.lock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	list, err := s.listLocked()
	if err != nil {
		return 0, err
	}
	cutoff := s.now().Add(-retain)
	n := 0
	for i := range list {
		in := &list[i]
		if !in.Final() || !parseStamp(in.UpdatedAt).Before(cutoff) {
			continue
		}
		path, _ := s.intentPath(in.ID)
		if err := removeFile(path); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
