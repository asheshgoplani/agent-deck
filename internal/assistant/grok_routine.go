package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/events"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// GrokRoutine credentials are supplied by the operator, never through MCP.
type GrokRoutine struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

func LoadGrokRoutine(path string) (GrokRoutine, error) {
	var h GrokRoutine
	info, err := os.Stat(path)
	if err != nil {
		return h, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 8192 {
		return h, errors.New("use a private (0600) webhook JSON file under 8 KiB")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return h, err
	}
	if json.Unmarshal(raw, &h) != nil || h.Key == "" || strings.ContainsAny(h.Key, "\r\n \t") {
		return h, errors.New("invalid routine key or JSON")
	}
	u, err := url.Parse(h.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return h, errors.New("expected an HTTPS routine URL")
	}
	return h, nil
}

// Record the start of a successful call so a fast turn that finished during
// the CLI invocation is eligible, but earlier events in the backlog are not.
func (s GrokState) markManaged(grant time.Time, id string, started time.Time) error {
	if !session.ValidRemoteSessionID(id) || grant.IsZero() {
		return errors.New("missing Grok grant or session identity")
	}
	return s.update(func(d *grokDisk) error {
		if !d.Grant.Started.Equal(grant) || !s.now().Before(d.Grant.Until) {
			return errInvalidGrant
		}
		if d.Grant.ManagedSince == nil {
			d.Grant.ManagedSince = make(map[string]int64)
		}
		if since, ok := d.Grant.ManagedSince[id]; !ok || started.UnixMilli() < since {
			d.Grant.ManagedSince[id] = started.UnixMilli()
		}
		return nil
	})
}

type routineEvent struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	Status  string `json:"status"`
	ts      int64
}

// Never marshal a bus frame to the webhook: it may contain the transcript,
// a title, question, command, completion summary or account information.
func (p GrokPolicy) notice(f events.Frame) (routineEvent, bool) {
	var ev session.TransitionNotificationEvent
	if (f.Kind != "session.finished" && f.Kind != "session.transition") || json.Unmarshal(f.Data, &ev) != nil ||
		ev.Profile != p.Profile || ev.SourceRemote != "" || ev.ChildSessionID != f.SessionID || !session.ValidRemoteSessionID(f.SessionID) ||
		(ev.DeadLetterReason != "" && ev.DeadLetterReason != "orphan") ||
		(ev.DeliveryResult == "dropped_no_target" && ev.DeadLetterReason != "orphan") {
		return routineEvent{}, false
	}
	status := ev.ToStatus
	if f.Kind == "session.finished" {
		status = "finished"
		if ev.DoneStatus == "fail" {
			status = "error"
		}
	} else if !session.ShouldNotifyTransition(ev.FromStatus, status) || (status != "idle" && status != "waiting" && status != "error") {
		return routineEvent{}, false
	}
	key := ev.TurnFingerprint
	if key == "" {
		key = ev.TurnUUID
	}
	if key == "" && !ev.OutputHashStale {
		key = ev.LastOutputHash
	}
	if key == "" {
		key = f.EventID
	}
	if key == "" {
		key = fmt.Sprint(f.Cursor)
	}
	return routineEvent{
		ID:      HashToken(p.instance() + "\x00" + f.SessionID + "\x00" + key + "\x00" + status),
		Session: f.SessionID, Status: status, ts: f.TS,
	}, true
}

// The event stream is profile-wide. Recheck current membership and opt-outs
// before each post (including retries), without touching tmux or the producer.
func (p GrokPolicy) managedNotices(batch []routineEvent, grant grokGrant, progress *routineProgress) ([]routineEvent, error) {
	store, err := session.NewLiveReadOnlyStorageWithProfile(p.Profile)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	rows, _, err := store.LoadLite()
	if err != nil {
		return nil, err
	}
	eligible := make(map[string]int64)
	for _, row := range rows {
		if row.NoTransitionNotify || row.SSHHost != "" || !row.ArchivedAt.IsZero() {
			continue
		}
		if row.GroupPath == "grok-bot-managed" {
			eligible[row.ID] = 0
		} else if since, ok := grant.ManagedSince[row.ID]; ok {
			eligible[row.ID] = since
		}
	}
	kept := batch[:0]
	for _, ev := range batch {
		since, ok := eligible[ev.Session]
		if !ok || ev.ts < since || slices.Contains(progress.Recent, ev.ID) {
			continue
		}
		kept = append(kept, ev)
		progress.Recent = append(progress.Recent, ev.ID)
	}
	if len(progress.Recent) > 512 {
		progress.Recent = progress.Recent[len(progress.Recent)-512:]
	}
	return kept, nil
}

type routineProgress struct {
	Grant  time.Time
	Cursor events.Cursor
	Recent []string
	Next   time.Time
}

func (p routineProgress) save(path string) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, b, 0o600)
}

func (h GrokRoutine) post(ctx context.Context, client *http.Client, instance string, batch []routineEvent) error {
	payload, err := json.Marshal(map[string]any{"instance": instance, "events": batch})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(payload))
	if err != nil {
		return errors.New("invalid routine URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.Key)
	res, err := client.Do(req)
	if err != nil {
		return errors.New("routine request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("routine returned HTTP %d", res.StatusCode)
	}
	return nil
}

// Supervise retries independently of MCP. The durable cursor is left behind
// unacknowledged batches; a crash after HTTP acceptance can repeat an event.
func (g *GrokServer) Supervise(ctx context.Context, h GrokRoutine) {
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	for ctx.Err() == nil {
		err := g.follow(ctx, h, client, time.Minute)
		if err != nil && ctx.Err() == nil {
			assistantLog.Warn("grok_routine_paused", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (g *GrokServer) follow(ctx context.Context, h GrokRoutine, client *http.Client, interval time.Duration) error {
	d, err := g.State.read()
	if err != nil {
		return err
	}
	if !g.State.now().Before(d.Grant.Until) {
		return nil
	}
	b, err := events.OpenReader(g.policy.Profile)
	if err != nil {
		return err
	}
	defer b.Close()
	path := g.State.path + ".events"
	var progress routineProgress
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &progress)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !progress.Grant.Equal(d.Grant.Started) {
		cursor, err := b.CursorBefore(d.Grant.Started)
		if err != nil {
			return err
		}
		progress = routineProgress{Grant: d.Grant.Started, Cursor: cursor, Next: progress.Next}
	}
	first, err := b.Oldest()
	if err != nil {
		return err
	}
	if first > progress.Cursor+1 {
		assistantLog.Warn("grok_routine_events_expired", "after", progress.Cursor, "oldest", first)
		progress.Cursor = first - 1
	}
	sub, err := b.Subscribe(ctx, progress.Cursor)
	if err != nil {
		return err
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var batch []routineEvent
	saved := progress
	for {
		frames := sub.Frames()
		if len(batch) >= 64 {
			frames = nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f, ok := <-frames:
			if !ok {
				return sub.Err()
			}
			progress.Cursor = f.Cursor
			if f.TS < progress.Grant.UnixMilli() {
				continue
			}
			ev, ok := g.policy.notice(f)
			if !ok || slices.Contains(progress.Recent, ev.ID) {
				continue
			}
			batch = append(batch, ev)
		case <-tick.C:
			current, err := g.State.read()
			if err != nil {
				return err
			}
			now := g.State.now()
			if !current.Grant.Started.Equal(progress.Grant) || !now.Before(current.Grant.Until) {
				return nil
			}
			if len(batch) > 0 {
				if now.Before(progress.Next) {
					continue
				}
				batch, err = g.policy.managedNotices(batch, current.Grant, &progress)
				if err != nil {
					return err
				}
			}
			if len(batch) > 0 {
				progress.Next = now.Add(interval)
				// Persist the throttle before sending, not the unacknowledged cursor.
				saved.Next = progress.Next
				if err := saved.save(path); err != nil {
					return err
				}
				if err := h.post(ctx, client, g.policy.instance(), batch); err != nil {
					return err
				}
				batch = nil
			}
			if progress.Cursor != saved.Cursor {
				if err := progress.save(path); err != nil {
					return err
				}
				saved = progress
			}
		}
	}
}
