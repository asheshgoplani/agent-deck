package remotechat

// End-to-end checks of the issue's acceptance examples (#3404): the real
// SSHRemote, Store and Engine against ownerHost, a fake owner host behind
// the ssh Runner that keeps a transcript, a keyed send queue and delivery,
// and can drop the link or lose a reply. Examples 5 and 6 also have TUI
// parts (Chat/Terminal switching, the pause); those are covered by the
// RemoteChat tests in internal/ui.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const e2eSession = "run-1"

type hostEvent struct {
	frame string // row, update, remove
	row   map[string]any
	id    string
}

type hostSend struct {
	id, key, text, state, rowID string
}

// ownerHost answers the agent-deck commands SSHRemote runs.
type ownerHost struct {
	mu        sync.Mutex
	events    []hostEvent // the cursor "c<N>" is complete through events[:N]
	sends     []*hostSend
	byKey     map[string]*hostSend
	submitted map[string]int // text -> times it was queued as a new send
	offline   bool
	loseReply int  // the next n sends are queued, then the link drops
	oldHelp   bool // the remote predates --idempotency-key
	clock     int
	t         *testing.T
}

func newOwnerHost(t *testing.T) *ownerHost {
	return &ownerHost{byKey: map[string]*hostSend{}, submitted: map[string]int{}, t: t}
}

var errLinkDown = errors.New("ssh: connect to host owner: connection refused")

func (h *ownerHost) ts() string {
	h.clock++
	return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC).Add(time.Duration(h.clock) * time.Second).Format(time.RFC3339)
}

// say adds an agent row (the agent answered).
func (h *ownerHost) say(id, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, hostEvent{frame: "row", row: map[string]any{"id": id, "kind": "assistant", "ts": h.ts(), "body": body}})
}

func (h *ownerHost) correct(id, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, hostEvent{frame: "update", row: map[string]any{"id": id, "body": body}})
}

func (h *ownerHost) remove(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, hostEvent{frame: "remove", id: id})
}

// deliver types every queued send into the session: each becomes a user row.
func (h *ownerHost) deliver() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.sends {
		if s.state == "queued" {
			s.state, s.rowID = "landed", "u-"+s.id
			h.events = append(h.events, hostEvent{frame: "row", row: map[string]any{"id": s.rowID, "kind": "user", "ts": h.ts(), "body": s.text}})
		}
	}
}

func (h *ownerHost) setOffline(v bool) {
	h.mu.Lock()
	h.offline = v
	h.mu.Unlock()
}

func (h *ownerHost) timesSubmitted(text string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.submitted[text]
}

// rows replays events[:n] into the transcript, oldest first.
func (h *ownerHost) rowsLocked(n int) []map[string]any {
	var out []map[string]any
	for _, e := range h.events[:n] {
		switch e.frame {
		case "row":
			r := map[string]any{}
			for k, v := range e.row {
				r[k] = v
			}
			out = append(out, r)
		case "update":
			for _, r := range out {
				if r["id"] == e.row["id"] {
					for k, v := range e.row {
						r[k] = v
					}
				}
			}
		case "remove":
			for i, r := range out {
				if r["id"] == e.id {
					out = append(out[:i], out[i+1:]...)
					break
				}
			}
		}
	}
	return out
}

func flag(args []string, name string) (string, bool) {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
			return v, true
		}
	}
	return "", false
}

func cursorN(c string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(c, "c"))
	return n
}

func (h *ownerHost) RunIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	in := ""
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		in = string(b)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return errLinkDown
	}
	switch {
	case len(args) >= 3 && args[0] == "session" && args[1] == "send" && args[2] == "--help":
		if h.oldHelp {
			_, _ = io.WriteString(stdout, "Usage: agent-deck session send <id> <message> [options]\n  -json\n")
			return nil
		}
		_, _ = io.WriteString(stdout, keyHelp)
		return nil
	case len(args) >= 2 && args[0] == "session" && args[1] == "send":
		key, _ := flag(args, "idempotency-key")
		sum, _ := flag(args, "message-sha256")
		in = strings.TrimRight(in, "\r\n") // as --message-file=- reads it
		got := sha256.Sum256([]byte(in))
		if sum != hex.EncodeToString(got[:]) {
			_, _ = io.WriteString(stdout, `{"success":false,"error":"message does not match --message-sha256"}`)
			return exitCode(h.t, 2)
		}
		s := h.byKey[key]
		replay := s != nil
		if s == nil {
			s = &hostSend{id: fmt.Sprintf("s-%d", len(h.sends)+1), key: key, text: in, state: "queued"}
			h.sends = append(h.sends, s)
			h.byKey[key] = s
			h.submitted[in]++
		} else if s.text != in {
			_, _ = io.WriteString(stdout, `{"success":false,"error":"idempotency key already used for a different send"}`)
			return exitCode(h.t, 1)
		}
		if h.loseReply > 0 {
			h.loseReply--
			return errors.New("ssh: connection reset by peer")
		}
		ans, _ := json.Marshal(map[string]any{"success": true, "send_id": s.id, "state": s.state, "idempotent_replay": replay, "message": s.text})
		_, _ = stdout.Write(ans)
		return nil
	case len(args) >= 4 && args[0] == "session" && args[1] == "send-status":
		var s *hostSend
		for _, x := range h.sends {
			if x.id == args[3] {
				s = x
			}
		}
		if s == nil {
			_, _ = io.WriteString(stdout, `{"success":false,"error":"unknown send","code":"NOT_FOUND"}`)
			return exitCode(h.t, 2)
		}
		st := map[string]any{"state": s.state, "landed_row_id": s.rowID, "settled": s.state == "landed"}
		if s.state == "landed" {
			st["verdict"] = "delivered"
		}
		ans, _ := json.Marshal(st)
		_, _ = stdout.Write(ans)
		return nil
	}
	return fmt.Errorf("ownerHost: unexpected command %q", args)
}

func (h *ownerHost) RunReadIO(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, _ []byte, follow bool, args ...string) error {
	if !follow {
		return h.timeline(stdout, args)
	}
	after, _ := flag(args, "after")
	n := cursorN(after)
	stop := make(chan struct{})
	go func() { // the follow wrapper ends when its stdin does
		_, _ = io.Copy(io.Discard, stdin)
		close(stop)
	}()
	for {
		h.mu.Lock()
		if h.offline {
			h.mu.Unlock()
			return errLinkDown
		}
		if n > len(h.events) {
			h.mu.Unlock()
			_, _ = io.WriteString(stdout, `{"frame":"resync_required","reason":"cursor_unknown"}`+"\n")
			return nil
		}
		var lines []string
		for ; n < len(h.events); n++ {
			e := h.events[n]
			f := map[string]any{"frame": e.frame, "cursor": "c" + strconv.Itoa(n+1)}
			if e.frame == "remove" {
				f["id"] = e.id
			} else {
				f["row"] = e.row
			}
			b, _ := json.Marshal(f)
			lines = append(lines, string(b))
		}
		h.mu.Unlock()
		for _, l := range lines {
			if _, err := io.WriteString(stdout, l+"\n"); err != nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return nil
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (h *ownerHost) timeline(stdout io.Writer, args []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline {
		return errLinkDown
	}
	tl := map[string]any{"schema": "agent-deck.recall.rows/v2", "session": map[string]any{"id": args[len(args)-1]}}
	end := len(h.events)
	if since, ok := flag(args, "since"); ok {
		n := cursorN(since)
		if n > end {
			_, _ = io.WriteString(stdout, `{"error":"cursor unknown","code":"RESYNC_REQUIRED"}`)
			return exitCode(h.t, 1)
		}
		var turns, updates []map[string]any
		var removed []string
		for _, e := range h.events[n:end] {
			switch e.frame {
			case "row":
				turns = append(turns, e.row)
			case "update":
				updates = append(updates, e.row)
			case "remove":
				removed = append(removed, e.id)
			}
		}
		tl["turns"], tl["updates"], tl["removed"] = turns, updates, removed
	} else {
		rows := h.rowsLocked(end)
		tail, _ := strconv.Atoi(func() string { v, _ := flag(args, "tail"); return v }())
		if tail > 0 && len(rows) > tail {
			rows = rows[len(rows)-tail:]
		}
		tl["turns"] = rows
	}
	tl["next_cursor"] = "c" + strconv.Itoa(end)
	b, _ := json.Marshal(tl)
	_, _ = stdout.Write(b)
	return nil
}

// e2eChat is one TUI's view of the chat: a store on profileDir and its engine.
type e2eChat struct {
	store  *Store
	engine *Engine
}

func openE2E(t *testing.T, profileDir string, h *ownerHost, owner string) *e2eChat {
	t.Helper()
	s, err := Open(profileDir, Key{Remote: "dev", Profile: "default", Session: e2eSession})
	if err != nil {
		t.Fatal(err)
	}
	o := fastOpts()
	o.Owner = owner
	c := &e2eChat{store: s, engine: Start(s, &SSHRemote{Runner: h}, o)}
	t.Cleanup(c.engine.Close)
	return c
}

// messages is what the Chat view shows: rows and outbox merged.
func (c *e2eChat) messages(t *testing.T) []Message {
	t.Helper()
	rows, _, updated, err := c.store.Cache()
	if err != nil {
		t.Fatal(err)
	}
	intents, err := c.store.List()
	if err != nil {
		t.Fatal(err)
	}
	return Merge(rows, intents, updated)
}

func bodies(t *testing.T, msgs []Message) []string {
	t.Helper()
	var out []string
	for _, m := range msgs {
		if m.Row == nil {
			out = append(out, "pending:"+m.Intent.Text)
			continue
		}
		var r struct{ Body string }
		_ = json.Unmarshal(m.Row, &r)
		out = append(out, r.Body)
	}
	return out
}

func waitBodies(t *testing.T, c *e2eChat, want ...string) {
	t.Helper()
	w := strings.Join(want, " | ")
	var got string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got = strings.Join(bodies(t, c.messages(t)), " | "); got == w {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("messages = %q, want %q", got, w)
}

// Examples 1 and 2: offline, the cached history and a multiline draft are
// there after a restart, a message can be queued, and it goes on its own
// (once) when the link is back.
func TestE2EOfflineRestartQueuesAndDeliversOnce(t *testing.T) {
	h := newOwnerHost(t)
	h.say("a1", "hello from the agent")
	profileDir := t.TempDir()
	c := openE2E(t, profileDir, h, "tui-1")
	waitBodies(t, c, "hello from the agent")
	if err := c.store.SaveDraft("line one\nline two"); err != nil {
		t.Fatal(err)
	}
	c.engine.Close()

	h.setOffline(true)
	c = openE2E(t, profileDir, h, "tui-1") // the TUI restarted, still offline
	if d, _ := c.store.Draft(); d != "line one\nline two" {
		t.Fatalf("draft after restart = %q", d)
	}
	if _, err := c.store.Add("queued offline"); err != nil {
		t.Fatal(err)
	}
	c.engine.Kick()
	waitFor(t, "offline", func() bool { return c.engine.Status().Offline })
	waitBodies(t, c, "hello from the agent", "pending:queued offline")
	c.engine.Close()

	c = openE2E(t, profileDir, h, "tui-1") // restarted again, still offline
	if in, _ := c.store.List(); len(in) != 1 || in[0].State == StateUncertain {
		t.Fatalf("outbox after an offline restart = %+v", in)
	}
	h.setOffline(false)
	c.engine.Kick()
	waitFor(t, "handed off", func() bool {
		in, _ := c.store.List()
		return len(in) == 1 && in[0].State == StateHandedOff
	})
	h.deliver()
	waitBodies(t, c, "hello from the agent", "queued offline")
	if n := h.timesSubmitted("queued offline"); n != 1 {
		t.Fatalf("submitted %d times, want 1", n)
	}
}

// Example 3: the reply to a send is lost (the link drops after the remote
// queued it): the retry under the same key gets the first send back, and
// two TUIs on one chat send each message once.
func TestE2ELostReplyAndTwoTUIsSendOnce(t *testing.T) {
	h := newOwnerHost(t)
	h.loseReply = 2
	profileDir := t.TempDir()
	c1 := openE2E(t, profileDir, h, "tui-1")
	c2 := openE2E(t, profileDir, h, "tui-2")
	for _, m := range []string{"first", "second", "third"} {
		if _, err := c1.store.Add(m); err != nil {
			t.Fatal(err)
		}
		c1.engine.Kick()
		c2.engine.Kick()
	}
	waitFor(t, "all handed off", func() bool {
		in, _ := c1.store.List()
		for _, x := range in {
			if x.State != StateHandedOff {
				return false
			}
		}
		return len(in) == 3
	})
	h.deliver()
	waitBodies(t, c2, "first", "second", "third")
	for _, m := range []string{"first", "second", "third"} {
		if n := h.timesSubmitted(m); n != 1 {
			t.Fatalf("%q submitted %d times, want 1", m, n)
		}
	}
}

// Example 4: syncing again (and reading from scratch after a restart)
// does not duplicate messages, a sent message and its transcript row are
// one message, and corrections and deletions apply.
func TestE2ESyncMergesCorrectsAndDeletes(t *testing.T) {
	h := newOwnerHost(t)
	h.say("a1", "draft answer")
	h.say("a2", "to be withdrawn")
	profileDir := t.TempDir()
	c := openE2E(t, profileDir, h, "tui-1")
	waitBodies(t, c, "draft answer", "to be withdrawn")
	if _, err := c.store.Add("my question"); err != nil {
		t.Fatal(err)
	}
	c.engine.Kick()
	waitFor(t, "handed off", func() bool {
		in, _ := c.store.List()
		return len(in) == 1 && in[0].State == StateHandedOff
	})
	h.deliver()
	h.correct("a1", "final answer")
	h.remove("a2")
	h.say("a3", "reply")
	waitBodies(t, c, "final answer", "my question", "reply")
	c.engine.Close()

	c = openE2E(t, profileDir, h, "tui-1")
	c.engine.Kick()
	h.say("a4", "later")
	waitBodies(t, c, "final answer", "my question", "reply", "later")
	if err := c.store.ClearCache(); err != nil { // a cleared cache reads again from scratch
		t.Fatal(err)
	}
	c.engine.Kick()
	waitBodies(t, c, "final answer", "my question", "reply", "later")
}

// Example 6: an old remote and a lost link each show as a status, and the
// message waits (editable) instead of being dropped or sent unprotected.
func TestE2EOldRemoteAndOfflineAreExplicit(t *testing.T) {
	h := newOwnerHost(t)
	h.oldHelp = true
	profileDir := t.TempDir()
	c := openE2E(t, profileDir, h, "tui-1")
	in, err := c.store.Add("wait for the update")
	if err != nil {
		t.Fatal(err)
	}
	c.engine.Kick()
	waitFor(t, "unsupported", func() bool { return c.engine.Status().Unsupported })
	c.engine.SetPaused(true)
	// A pass that began before the pause may still try it once more: the
	// probe gives it back at once, so it is editable again right after.
	waitFor(t, "the waiting message is editable", func() bool {
		_, err := c.store.Edit(in.ID, "wait for the update, edited")
		return err == nil
	})
	if n := h.timesSubmitted("wait for the update"); n != 0 {
		t.Fatalf("sent %d times to an old remote", n)
	}
	h.mu.Lock()
	h.oldHelp, h.offline = false, true
	h.mu.Unlock()
	c.engine.SetPaused(false)
	waitFor(t, "offline", func() bool { return c.engine.Status().Offline })
	h.setOffline(false)
	c.engine.Kick()
	waitFor(t, "sent once back online", func() bool { return h.timesSubmitted("wait for the update, edited") == 1 })
}
