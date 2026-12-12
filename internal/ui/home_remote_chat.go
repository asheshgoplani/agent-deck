package ui

import (
	"fmt"
	"log/slog"
	"slices"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/recall/query"
	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Chat mode for remote sessions (#3404 stage 4): hotkeyRemoteChat on a
// remote session row opens RemoteChatView; Enter still opens Terminal.
//
// Engine lifecycle. Home runs at most one remotechat.Engine per chat
// (remote, remote profile, session), started when the chat is opened and
// kept in remoteChats. Closing the view closes the engine unless the
// outbox still has a message on its way (not final and not held): that
// engine keeps dispatching and tracking until the TUI quits, so a message
// written just before Esc still goes out. Reopening the chat reuses it.
// An engine closed with the view is closed on a goroutine tracked by
// remoteChatClosing; closeRemoteChats (performFinalShutdown) closes every
// engine left and waits for those goroutines, so no engine goroutine
// outlives the TUI (review rule 4). Engine.Close itself joins the
// engine's own goroutines.
type remoteChatState struct {
	mu      sync.Mutex
	engines map[remotechat.Key]*remoteChatEntry
	closing sync.WaitGroup
	// attachEngines are the engines paused for a Terminal attach (see
	// pauseRemoteChatForAttach).
	attachEngines []*remotechat.Engine
	// shut is set by closeRemoteChats: no engine starts after it.
	shut bool
}

type remoteChatEntry struct {
	store  *remotechat.Store
	engine *remotechat.Engine
}

// remoteChatDialer resolves a remote name to what the engine talks to and
// the remote's profile. Tests replace it on Home.
type remoteChatDialer func(remoteName string) (remotechat.Remote, string, error)

// dialRemoteChat is the real dialer: the remote's SSH runner (the same one
// Terminal attach uses) under the remote's configured profile.
func dialRemoteChat(remoteName string) (remotechat.Remote, string, error) {
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		return nil, "", err
	}
	return &remotechat.SSHRemote{Runner: runner}, runner.Profile, nil
}

// remoteChatHarnessSupported reports whether the remote can read this
// session's conversation rows (Claude, Codex and Pi transcripts).
func remoteChatHarnessSupported(tool string) bool {
	return query.SupportsDirectRows(session.RowsHarness(tool))
}

// openRemoteChat opens Chat for a remote session row. Anything that keeps
// Chat from working (an unsupported harness, a remote that cannot be
// resolved, a store that cannot be opened) still opens the view, with an
// explanation and Enter for Terminal, never an empty chat.
func (h *Home) openRemoteChat(remoteName string, rs *session.RemoteSessionInfo) tea.Cmd {
	if rs == nil {
		return nil
	}
	if h.remoteChatView == nil {
		h.remoteChatView = NewRemoteChatView()
	}
	v := h.remoteChatView
	v.SetSize(h.width, h.height)
	v.SetCloseKey(h.actionKey(hotkeyRemoteChat))
	title := rs.Title
	if !remoteChatHarnessSupported(rs.Tool) {
		why := fmt.Sprintf("Chat mode reads Claude, Codex and Pi conversations; this session runs %q.", rs.Tool)
		return v.Show(remoteName, rs.ID, title, nil, nil, why)
	}
	entry, err := h.remoteChatEntryFor(remoteName, rs.ID)
	if err != nil {
		return v.Show(remoteName, rs.ID, title, nil, nil, "Chat mode cannot open this session: "+err.Error())
	}
	return v.Show(remoteName, rs.ID, title, entry.store, entry.engine, "")
}

// remoteChatEntryFor returns the running engine for the chat, starting it
// (and opening its store under this TUI's resolved profile) when needed.
func (h *Home) remoteChatEntryFor(remoteName, sessionID string) (*remoteChatEntry, error) {
	dial := h.remoteChatDial
	if dial == nil {
		dial = dialRemoteChat
	}
	remote, remoteProfile, err := dial(remoteName)
	if err != nil {
		return nil, fmt.Errorf("resolving remote %q: %w", remoteName, err)
	}
	key := remotechat.Key{Remote: remoteName, Profile: remoteProfile, Session: sessionID}
	if err := key.Validate(); err != nil {
		return nil, err
	}
	rc := &h.remoteChat
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.shut {
		return nil, fmt.Errorf("the TUI is shutting down")
	}
	if e := rc.engines[key]; e != nil {
		return e, nil
	}
	// h.profile is the profile this TUI already resolved (storage.Profile).
	profileDir, err := session.GetProfileDir(h.profile)
	if err != nil {
		return nil, fmt.Errorf("resolving the profile directory: %w", err)
	}
	// [remote] chat_cache_rows and chat_retain_days; the defaults when the
	// config cannot be read.
	var settings session.RemoteAttachSettings
	if cfg, err := session.LoadUserConfig(); err == nil && cfg != nil {
		settings = cfg.Remote
	}
	store, err := remotechat.Open(profileDir, key, remotechat.WithMaxRows(settings.ChatCacheRowsOrDefault()))
	if err != nil {
		return nil, fmt.Errorf("opening the local chat store: %w", err)
	}
	opts := h.remoteChatEngineOpts
	if opts.Retain == 0 {
		opts.Retain = settings.ChatRetainOrDefault()
	}
	e := &remoteChatEntry{store: store, engine: remotechat.Start(store, remote, opts)}
	if rc.engines == nil {
		rc.engines = map[remotechat.Key]*remoteChatEntry{}
	}
	rc.engines[key] = e
	return e, nil
}

// releaseRemoteChat runs after the view closed on key: the engine is closed
// unless a message is still on its way (see the lifecycle note above).
func (h *Home) releaseRemoteChat(key remotechat.Key) {
	rc := &h.remoteChat
	rc.mu.Lock()
	e := rc.engines[key]
	if e == nil {
		rc.mu.Unlock()
		return
	}
	if remoteChatHasOutgoing(e.store) {
		rc.mu.Unlock()
		return
	}
	delete(rc.engines, key)
	rc.closing.Add(1)
	rc.mu.Unlock()
	go func() {
		defer rc.closing.Done()
		e.engine.Close()
	}()
}

// remoteChatHasOutgoing reports a message the engine still has to send or
// track. Held messages wait for the user, not the engine.
func remoteChatHasOutgoing(store *remotechat.Store) bool {
	intents, err := store.List()
	if err != nil {
		return true // unsure: keep the engine; shutdown closes it
	}
	for i := range intents {
		if !intents[i].Final() && intents[i].Held == "" {
			return true
		}
	}
	return false
}

// closeRemoteChats closes every chat engine and waits for the ones being
// closed in the background. Called from performFinalShutdown.
func (h *Home) closeRemoteChats() {
	rc := &h.remoteChat
	rc.mu.Lock()
	engines := rc.engines
	rc.engines, rc.shut = nil, true
	rc.mu.Unlock()
	for _, e := range engines {
		rc.closing.Add(1)
		go func(e *remoteChatEntry) {
			defer rc.closing.Done()
			e.engine.Close()
		}(e)
	}
	rc.closing.Wait()
}

// remoteChatEngines returns the engines of chats on the session (any
// remote profile).
func (h *Home) remoteChatEngines(remoteName, sessionID string) []*remotechat.Engine {
	rc := &h.remoteChat
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var out []*remotechat.Engine
	for k, e := range rc.engines {
		if k.Remote == remoteName && k.Session == sessionID {
			out = append(out, e.engine)
		}
	}
	return out
}

// pauseRemoteChatForAttach holds the dispatch of unsent Chat messages to a
// session while this TUI attaches it in Terminal, so a queued message is
// never typed into the pane the user is typing in. endRemoteChatAttachPause
// (the attach's exit) resumes them.
func (h *Home) pauseRemoteChatForAttach(remoteName, sessionID string) {
	engines := h.remoteChatEngines(remoteName, sessionID)
	for _, e := range engines {
		setChatEnginePaused(e, true)
	}
	// End an earlier pause, except for the engines paused again here: a
	// resume in between would let them send for a moment.
	rc := &h.remoteChat
	rc.mu.Lock()
	prev := rc.attachEngines
	rc.attachEngines = engines
	rc.mu.Unlock()
	for _, e := range prev {
		if !slices.Contains(engines, e) {
			setChatEnginePaused(e, false)
		}
	}
}

// setChatEnginePaused pauses or resumes one engine (a seam for tests).
var setChatEnginePaused = func(e *remotechat.Engine, p bool) { e.SetPaused(p) }

// endRemoteChatAttachPause ends the pause pauseRemoteChatForAttach took.
func (h *Home) endRemoteChatAttachPause() {
	rc := &h.remoteChat
	rc.mu.Lock()
	engines := rc.attachEngines
	rc.attachEngines = nil
	rc.mu.Unlock()
	for _, e := range engines {
		setChatEnginePaused(e, false)
	}
}

// handleRemoteChatKey routes a key to the open Chat view and, when the key
// closed it, releases the engine or opens Terminal.
func (h *Home) handleRemoteChatKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	v := h.remoteChatView
	key := v.Key()
	remoteName, sessionID := v.remoteName, v.sessionID
	var cmd tea.Cmd
	h.remoteChatView, cmd = v.Update(msg)
	closed, openTerminal := h.remoteChatView.TakeClosed()
	if !closed {
		return h, cmd
	}
	if key != (remotechat.Key{}) {
		h.releaseRemoteChat(key)
	}
	if openTerminal {
		if rs, ok := h.remoteSessionInfo(remoteName, sessionID); ok {
			return h, tea.Batch(cmd, h.openRemoteSessionRow(remoteName, &rs))
		}
		h.setNotice("'%s' is no longer listed on %s", sessionID, remoteName)
	}
	return h, cmd
}

// remoteChatShutdownDraft returns, for performFinalShutdown, a func that
// saves the open view's unsaved composer text (nil when there is none).
func (h *Home) remoteChatShutdownDraft() func() {
	store, text, ok := h.remoteChatView.pendingDraft()
	if !ok {
		return nil
	}
	return func() {
		if err := store.SaveDraft(text); err != nil {
			uiLog.Warn("remote_chat_draft_save_failed", slog.String("error", err.Error()))
		}
	}
}
