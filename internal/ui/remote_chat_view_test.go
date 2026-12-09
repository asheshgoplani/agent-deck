package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// chatFakeRemote is an owner host for the Chat view tests. Every call is
// counted; Timeline answers tlErr, or blocks until its context ends when
// block is set (a slow link), else an empty page with a cursor. Follow
// and Send block until their context ends, so nothing is ever delivered
// and the outbox state stays what the test made it.
type chatFakeRemote struct {
	block    bool
	tlErr    error
	calls    atomic.Int32
	sends    atomic.Int32
	inFlight atomic.Int32
}

func (f *chatFakeRemote) enter() func() {
	f.calls.Add(1)
	f.inFlight.Add(1)
	return func() { f.inFlight.Add(-1) }
}

func (f *chatFakeRemote) Timeline(ctx context.Context, _, _ string, _ int) (remotechat.Page, error) {
	defer f.enter()()
	if f.tlErr != nil {
		return remotechat.Page{}, f.tlErr
	}
	if f.block {
		<-ctx.Done()
		return remotechat.Page{}, ctx.Err()
	}
	return remotechat.Page{Cursor: "c0"}, nil
}

func (f *chatFakeRemote) Follow(ctx context.Context, _, _ string, _ func(json.RawMessage) error) error {
	defer f.enter()()
	<-ctx.Done()
	return ctx.Err()
}

func (f *chatFakeRemote) Send(ctx context.Context, _, _, _ string) (remotechat.SendReply, error) {
	defer f.enter()()
	f.sends.Add(1)
	if errors.Is(f.tlErr, remotechat.ErrUnsupported) {
		// An old remote refuses at the help probe, before any send.
		return remotechat.SendReply{}, remotechat.ErrUnsupported
	}
	<-ctx.Done()
	return remotechat.SendReply{}, ctx.Err()
}

func (f *chatFakeRemote) SendStatus(ctx context.Context, _ string) (remotechat.RemoteStatus, error) {
	defer f.enter()()
	<-ctx.Done()
	return remotechat.RemoteStatus{}, ctx.Err()
}

// chatCountingRunner stands in for session.SSHRunner under the real
// remotechat.SSHRemote: it counts every ssh call and blocks each until its
// context ends, as an owner host that never answers would.
type chatCountingRunner struct {
	io, reads atomic.Int32
}

func (r *chatCountingRunner) RunIO(ctx context.Context, _ io.Reader, _, _ io.Writer, _ ...string) error {
	r.io.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func (r *chatCountingRunner) RunReadIO(ctx context.Context, _ io.Reader, _, _ io.Writer, _ []byte, _ bool, _ ...string) error {
	r.reads.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func (r *chatCountingRunner) total() int32 { return r.io.Load() + r.reads.Load() }

// chatTestOpts keep the engine quick without polling the fakes hard.
func chatTestOpts() remotechat.EngineOptions {
	return remotechat.EngineOptions{
		Poll: 20 * time.Millisecond, StatusPoll: 20 * time.Millisecond, Idle: 50 * time.Millisecond,
		BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		SendTimeout: time.Minute, ReadTimeout: time.Minute, Owner: "tui-chat-test",
	}
}

// buildRemoteChatHome is buildRemoteFocusHome on a HOME of its own (the
// chat store lives under the profile directory), with the dialer swapped
// for remote and the cursor on dev/run-1. Every engine is joined when the
// test ends.
func buildRemoteChatHome(t *testing.T, remote remotechat.Remote) (*Home, *atomic.Int32) {
	t.Helper()
	setXDGTestHome(t)
	h, _ := buildRemoteFocusHome(t)
	dials := &atomic.Int32{}
	h.remoteChatDial = func(name string) (remotechat.Remote, string, error) {
		dials.Add(1)
		return remote, "work", nil
	}
	h.remoteChatEngineOpts = chatTestOpts()
	t.Cleanup(h.closeRemoteChats)
	if !h.SelectRemoteSession("dev", "run-1") {
		t.Fatal("precondition: dev/run-1 not selectable")
	}
	return h, dials
}

func chatKeyMsg(s string) tea.KeyMsg {
	switch s {
	case "alt+c":
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}, Alt: true}
	case "ctrl+j":
		return tea.KeyMsg{Type: tea.KeyCtrlJ}
	}
	return todoKey(s)
}

func pressChat(t *testing.T, h *Home, keys ...string) (*Home, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var m tea.Model
		m, cmd = h.Update(chatKeyMsg(k))
		h = m.(*Home)
	}
	return h, cmd
}

func typeChat(t *testing.T, h *Home, text string) *Home {
	t.Helper()
	for _, r := range text {
		m, _ := h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		h = m.(*Home)
	}
	return h
}

func chatStore(t *testing.T, h *Home, session string) *remotechat.Store {
	t.Helper()
	dir, err := sessionProfileDir(h)
	if err != nil {
		t.Fatal(err)
	}
	s, err := remotechat.Open(dir, remotechat.Key{Remote: "dev", Profile: "work", Session: session})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sessionProfileDir(h *Home) (string, error) { return session.GetProfileDir(h.profile) }

func waitChat(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func chatEngineCount(h *Home) int {
	h.remoteChat.mu.Lock()
	defer h.remoteChat.mu.Unlock()
	return len(h.remoteChat.engines)
}

func chatEngine(t *testing.T, h *Home) *remotechat.Engine {
	t.Helper()
	engines := h.remoteChatEngines("dev", "run-1")
	if len(engines) != 1 {
		t.Fatalf("want one engine for dev/run-1, have %d", len(engines))
	}
	return engines[0]
}

// alt+c opens Chat on a remote session row; on a local row it opens
// nothing, dials nothing and says why.
func TestRemoteChat_AltCOpensOnRemoteRowsOnly(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remoteRow bool
	}{{"remote row", true}, {"local row", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h, dials := buildRemoteChatHome(t, &chatFakeRemote{block: true})
			if !tc.remoteRow {
				h.cursor = -1
				for i, it := range h.flatItems {
					if it.Type == session.ItemTypeSession {
						h.cursor = i
						break
					}
				}
				if h.cursor < 0 {
					t.Fatal("precondition: no local session row")
				}
			}
			h, _ = pressChat(t, h, "alt+c")
			if got := h.remoteChatView.IsVisible(); got != tc.remoteRow {
				t.Fatalf("chat visible = %v, want %v", got, tc.remoteRow)
			}
			if tc.remoteRow {
				if !h.hasModalVisible() || !strings.Contains(stripAnsi(h.View()), "Chat · run-1 on dev") {
					t.Fatalf("home does not show the chat:\n%s", stripAnsi(h.View()))
				}
				if dials.Load() != 1 || chatEngineCount(h) != 1 {
					t.Fatalf("dials = %d, engines = %d; want 1 and 1", dials.Load(), chatEngineCount(h))
				}
				return
			}
			if dials.Load() != 0 || chatEngineCount(h) != 0 {
				t.Fatalf("a local row dialed %d times and started %d engines", dials.Load(), chatEngineCount(h))
			}
			if h.err == nil || !strings.Contains(h.err.Error(), "remote sessions") {
				t.Fatalf("footer = %v, want the remote-only notice", h.err)
			}
		})
	}
}

// Enter on a remote row is still Terminal: it attaches and opens no chat.
func TestRemoteChat_EnterStillOpensTerminal(t *testing.T) {
	h, dials := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, cmd := pressChat(t, h, "enter")
	if h.remoteChatView.IsVisible() || dials.Load() != 0 {
		t.Fatal("Enter opened Chat")
	}
	if got := cmdOutcome(cmd); !strings.HasPrefix(got, "attach: ") {
		t.Fatalf("Enter = %s, want the Terminal attach", got)
	}
}

// Typing in the composer never reaches the remote: the only calls are the
// engine's first read, and the draft lands in the local store on close.
func TestRemoteChat_TypingMakesNoRemoteCalls(t *testing.T) {
	runner := &chatCountingRunner{}
	h, _ := buildRemoteChatHome(t, &remotechat.SSHRemote{Runner: runner})
	h, _ = pressChat(t, h, "alt+c")
	waitChat(t, "the engine's first read", func() bool { return runner.total() == 1 })
	h = typeChat(t, h, "hello there")
	h, _ = pressChat(t, h, "ctrl+j")
	h = typeChat(t, h, "second line")
	for i := 0; i < 3; i++ {
		_ = h.remoteChatView.HandleTick(remoteChatTickMsg{gen: h.remoteChatView.tickGen})
	}
	time.Sleep(100 * time.Millisecond) // two outbox idle rounds (chatTestOpts)
	if n := runner.total(); n != 1 || runner.io.Load() != 0 {
		t.Fatalf("typing made remote calls: %d reads, %d commands (want 1 read, 0 commands)", runner.reads.Load(), runner.io.Load())
	}
	store := chatStore(t, h, "run-1")
	h, _ = pressChat(t, h, "esc")
	if h.remoteChatView.IsVisible() {
		t.Fatal("esc did not close the chat")
	}
	if d, err := store.Draft(); err != nil || d != "hello there\nsecond line" {
		t.Fatalf("draft = %q, %v", d, err)
	}
	if runner.io.Load() != 0 {
		t.Fatal("closing the chat sent something")
	}
	// No message was on its way, so the engine closed with the view.
	h.remoteChat.closing.Wait()
	if chatEngineCount(h) != 0 {
		t.Fatal("an idle chat's engine outlived its view")
	}
}

// Enter writes a local intent, shows it as pending and clears the draft;
// the engine is kept after Esc because the message is still on its way.
func TestRemoteChat_EnterQueuesPendingMessage(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true) // hold dispatch so the state stays local
	h = typeChat(t, h, "deploy it")
	h, _ = pressChat(t, h, "enter")
	store := chatStore(t, h, "run-1")
	intents, err := store.List()
	if err != nil || len(intents) != 1 || intents[0].Text != "deploy it" || intents[0].State != remotechat.StateLocalUnsent {
		t.Fatalf("outbox = %+v, %v", intents, err)
	}
	view := stripAnsi(h.View())
	if !strings.Contains(view, "deploy it") || !strings.Contains(view, "[pending]") {
		t.Fatalf("the message is not shown as pending:\n%s", view)
	}
	if h.remoteChatView.input.Value() != "" {
		t.Fatal("the composer kept the sent text")
	}
	if d, _ := store.Draft(); d != "" {
		t.Fatalf("draft after send = %q", d)
	}
	h, _ = pressChat(t, h, "esc")
	if chatEngineCount(h) != 1 {
		t.Fatal("the engine closed with a message still to send")
	}
}

// Tab selects your messages: x cancels one not sent yet, e edits it.
func TestRemoteChat_EditAndCancelLocalMessage(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	h = typeChat(t, h, "first")
	h, _ = pressChat(t, h, "enter")
	h = typeChat(t, h, "draft text")
	h, _ = pressChat(t, h, "tab", "e")
	if h.remoteChatView.input.Value() != "first" {
		t.Fatalf("e loaded %q into the composer", h.remoteChatView.input.Value())
	}
	h = typeChat(t, h, " fixed")
	h, _ = pressChat(t, h, "enter")
	store := chatStore(t, h, "run-1")
	intents, _ := store.List()
	if len(intents) != 1 || intents[0].Text != "first fixed" {
		t.Fatalf("edit not saved: %+v", intents)
	}
	if h.remoteChatView.input.Value() != "draft text" {
		t.Fatalf("the draft was not put back after the edit: %q", h.remoteChatView.input.Value())
	}
	_, _ = pressChat(t, h, "tab", "x")
	if intents, _ := store.List(); len(intents) != 0 {
		t.Fatalf("x did not cancel: %+v", intents)
	}
}

// Remote rows are drawn without their terminal controls: no OSC, no
// colour or cursor sequence from the remote reaches the screen.
func TestRemoteChat_RenderStripsEscapeSequences(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	store := chatStore(t, h, "run-1")
	evil := `{"id":"a1","kind":"assistant","ts":"2026-12-09T10:00:00Z","body":"safe \u001b]8;;http://evil.example\u0007link\u001b]8;;\u0007 \u001b[5;31;44mblink\u001b[0m \u001b[2J\u001b[Hend"}`
	if err := store.Apply(remotechat.Page{Turns: []json.RawMessage{json.RawMessage(evil)}, Cursor: "c1", Reset: true}); err != nil {
		t.Fatal(err)
	}
	h.rebuildFlatItems()
	h.SelectRemoteSession("dev", "run-1")
	h.remoteSessions["dev"][0].Title = "run-1\x1b]0;pwned\x07"
	h.rebuildFlatItems()
	h.SelectRemoteSession("dev", "run-1")
	h, _ = pressChat(t, h, "alt+c")
	view := h.View()
	for _, bad := range []string{"\x1b]", "\x07", "\x1b[5;31;44m", "\x1b[2J", "evil.example", "pwned"} {
		if strings.Contains(view, bad) {
			t.Errorf("view contains %q", bad)
		}
	}
	plain := stripAnsi(view)
	for _, want := range []string{"safe", "link", "blink", "end"} {
		if !strings.Contains(plain, want) {
			t.Errorf("view lost the text %q:\n%s", want, plain)
		}
	}
}

// A chat that cannot work explains why and offers Terminal, never an
// empty chat: an unsupported harness (no engine at all) and a remote too
// old for Chat mode (the engine reports ErrUnsupported).
func TestRemoteChat_UnsupportedExplainsAndOffersTerminal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tool      string
		remote    *chatFakeRemote
		want      string
		wantDials int32
	}{
		{"unsupported harness", "shell", &chatFakeRemote{block: true}, `this session runs "shell"`, 0},
		{"old remote", "claude", &chatFakeRemote{tlErr: remotechat.ErrUnsupported}, "too old", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, dials := buildRemoteChatHome(t, tc.remote)
			h.remoteSessions["dev"][0].Tool = tc.tool
			h.rebuildFlatItems()
			h.SelectRemoteSession("dev", "run-1")
			h, _ = pressChat(t, h, "alt+c")
			if tc.wantDials > 0 {
				waitChat(t, "the unsupported status", func() bool { return chatEngine(t, h).Status().Unsupported })
				_ = h.remoteChatView.HandleTick(remoteChatTickMsg{gen: h.remoteChatView.tickGen})
			}
			view := stripAnsi(h.View())
			if !strings.Contains(view, tc.want) || !strings.Contains(view, "Press Enter to open Terminal") {
				t.Fatalf("no explanation:\n%s", view)
			}
			if dials.Load() != tc.wantDials {
				t.Fatalf("dials = %d, want %d", dials.Load(), tc.wantDials)
			}
			h, cmd := pressChat(t, h, "enter")
			if h.remoteChatView.IsVisible() {
				t.Fatal("Enter did not leave the chat")
			}
			if got := cmdOutcome(cmd); !strings.Contains(got, "attach: ") {
				t.Fatalf("Enter = %s, want the Terminal attach", got)
			}
		})
	}
}

// While this TUI attaches the session in Terminal, the chat's unsent
// messages wait; the attach's exit resumes them.
func TestRemoteChat_PausedWhileAttachedInTerminal(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	writeXDGTestConfig(t, homeDirFromEnv(t), "[remotes.dev]\nhost = \"alice@dev.example\"\nprofile = \"work\"\n")
	h, _ = pressChat(t, h, "alt+c", "esc")
	// Keep the engine: a message on its way.
	if _, err := chatStore(t, h, "run-1").Add("later"); err != nil {
		t.Fatal(err)
	}
	h, _ = pressChat(t, h, "alt+c")
	h, _ = pressChat(t, h, "esc")
	e := chatEngine(t, h)
	if cmd := h.attachRemoteSession("dev", "run-1"); cmd == nil {
		t.Fatal("no attach command")
	}
	if !e.Status().Paused {
		t.Fatal("the chat engine is not paused during the Terminal attach")
	}
	h.endRemoteChatAttachPause() // what the attach's exit runs
	if e.Status().Paused {
		t.Fatal("the chat engine stayed paused after the attach")
	}
	// An attach of another session leaves this chat alone.
	h.pauseRemoteChatForAttach("dev", "stop-1")
	if e.Status().Paused {
		t.Fatal("attaching another session paused this chat")
	}
	h.endRemoteChatAttachPause()
}

// homeDirFromEnv is the test's own HOME (setXDGTestHome).
func homeDirFromEnv(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("HOME")
	if dir == "" {
		t.Fatal("HOME is not set")
	}
	return dir
}

// Shutdown closes every chat engine and waits for it: no engine goroutine
// and no remote call outlives closeRemoteChats, even with calls blocked on
// a remote that never answers.
func TestRemoteChat_ShutdownJoinsEngines(t *testing.T) {
	remote := &chatFakeRemote{block: true}
	h, _ := buildRemoteChatHome(t, remote)
	h, _ = pressChat(t, h, "alt+c")
	h = typeChat(t, h, "on its way")
	h, _ = pressChat(t, h, "enter", "esc") // kept: a message is still on its way
	if chatEngineCount(h) != 1 {
		t.Fatal("precondition: the engine must be kept")
	}
	waitChat(t, "remote calls in flight", func() bool { return remote.inFlight.Load() >= 1 })
	done := make(chan struct{})
	go func() { h.closeRemoteChats(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closeRemoteChats did not return")
	}
	if n := remote.inFlight.Load(); n != 0 {
		t.Fatalf("%d remote calls still running after shutdown", n)
	}
	if chatEngineCount(h) != 0 {
		t.Fatal("engines left after shutdown")
	}
	calls := remote.calls.Load()
	time.Sleep(50 * time.Millisecond)
	if remote.calls.Load() != calls {
		t.Fatal("a remote call started after shutdown")
	}
}

// performFinalShutdown is what calls closeRemoteChats, before the remote
// channels close.
func TestRemoteChat_FinalShutdownClosesChats(t *testing.T) {
	src, err := os.ReadFile("home.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	body := funcBody(t, text, "func (h *Home) performFinalShutdown(")
	i, j := strings.Index(body, "h.closeRemoteChats()"), strings.Index(body, "session.CloseRemoteChannels()")
	if i < 0 || j < 0 || i > j {
		t.Fatal("performFinalShutdown must close the chat engines before the remote channels")
	}
}

// The embedded layout types into the remote pane too: the chat's unsent
// messages wait while the pane holds that session, and go once it is left.
func TestRemoteChat_PausedWhileEmbedded(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	writeXDGTestConfig(t, homeDirFromEnv(t), "[remotes.dev]\nhost = \"alice@dev.example\"\nprofile = \"work\"\n")
	h, _ = pressChat(t, h, "alt+c", "esc")
	if _, err := chatStore(t, h, "run-1").Add("later"); err != nil {
		t.Fatal(err)
	}
	h, _ = pressChat(t, h, "alt+c")
	h, _ = pressChat(t, h, "esc")
	e := chatEngine(t, h)
	h.embeddedLayout = true
	h.insertOpenKeySender = func(insertTargetRef) (insertKeySender, error) {
		return &fakeInsertKeySender{}, nil
	}
	if !h.SelectRemoteSession("dev", "run-1") || !h.enterEmbeddedMode() {
		t.Fatal("precondition: embed run-1")
	}
	if !e.Status().Paused {
		t.Fatal("the chat engine is not paused while its session is embedded")
	}
	h.exitInsertMode()
	if e.Status().Paused {
		t.Fatal("the chat engine stayed paused after leaving the embedded session")
	}
}

// A held message that stays claimed (an earlier claim may have queued it)
// can only leave the chat through d: it must not be refused as unfinished.
func TestRemoteChat_DismissHeldMessage(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	store := chatStore(t, h, "run-1")
	in, err := store.Add("refused twice")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // two claims: the hold keeps it claimed
		if _, err := store.Claim(in.ID, "other-tui", time.Minute); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := store.Release(in.ID, "other-tui", true); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := store.Hold(in.ID, "other-tui", "muted"); err != nil {
		t.Fatal(err)
	}
	h.remoteChatView.reload()
	_, _ = pressChat(t, h, "tab", "d")
	if intents, _ := store.List(); len(intents) != 0 {
		t.Fatalf("d did not dismiss the held message: %+v", intents)
	}
}
