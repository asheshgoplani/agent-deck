package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"golang.org/x/time/rate"
)

// Config defines runtime options for the web server.
type Config struct {
	ListenAddr   string
	Profile      string
	ReadOnly     bool
	WebMutations bool // When false, POST/PATCH/DELETE endpoints return 403
	Token        string
	AllowedHosts []string // Additional exact Host values, optionally including a port.
	// InsecureBind explicitly acknowledges binding a non-loopback address
	// with no auth token (an unauthenticated RCE surface). Without it the
	// server refuses to start in that configuration. See bind.go / report #1.
	InsecureBind bool
	// TrustedDomains lists hosts (already normalized by
	// session.NormalizeTrustedDomains) whose links open from the web
	// terminal without a confirm. Issue #1682.
	TrustedDomains []string
	// ConfirmLinkOpen gates the web terminal's link-open confirm for hosts
	// that are NOT trusted. nil means "confirm" — the safe default, so a
	// Config built without this field never silently disables the prompt.
	ConfirmLinkOpen *bool
	// OSC52Clipboard is `[web] osc52_clipboard` (WUI-1): "off", "gesture" or
	// "on". Empty or anything else is served as "gesture", so a Config built
	// without it never lets pane output write the clipboard unprompted.
	OSC52Clipboard string
	// FileLinkRoots are the absolute `[web] file_link_roots` directories
	// GET /api/files may read (issue #2676). Empty turns the route off.
	FileLinkRoots []string
	// PhoneView is the effective [web] phone_view (or --phone-view): the
	// browser switches to the phone layout on a phone-sized screen.
	PhoneView bool
	// ChatSend is [web] chat_send: the Chat tab may send messages
	// (POST /api/sessions/{id}/send). It needs WebMutations as well.
	ChatSend bool
	// RemoteControl is [web] remote_control: enables remote session creation
	// catalogs, lifecycle mutations, and interactive remote SSH-PTY WebSockets.
	// Default false so configured remotes remain read-only unless opted in.
	RemoteControl       bool
	MenuData            MenuDataLoader
	PushVAPIDPublicKey  string
	PushVAPIDPrivateKey string
	PushVAPIDSubject    string
	PushTestInterval    time.Duration
	RemoteFleet         RemoteFleetLoader
	// SignedInDevicesFile keeps the devices that recently signed in across
	// restarts (SignedInDevicesPath). Empty: kept in memory only.
	SignedInDevicesFile string
}

// confirmLinkOpen resolves Config.ConfirmLinkOpen, defaulting to true so an
// omitted field keeps the confirm prompt rather than removing it.
func (c Config) confirmLinkOpen() bool {
	return c.ConfirmLinkOpen == nil || *c.ConfirmLinkOpen
}

// osc52Clipboard resolves Config.OSC52Clipboard to the mode the browser
// enforces, defaulting to "gesture".
func (c Config) osc52Clipboard() string {
	switch c.OSC52Clipboard {
	case "off", "on":
		return c.OSC52Clipboard
	default:
		return "gesture"
	}
}

// Server wraps an HTTP server for Agent Deck web mode.
type Server struct {
	stateServerFields
	remoteForwardFields
	staticTreeState

	cfg         Config
	httpServer  *http.Server
	menuData    MenuDataLoader
	push        pushServiceAPI
	pushTickets pushTicketStore // Deny tickets of approval pushes (push_approval.go)
	baseCtx     context.Context
	cancelBase  context.CancelFunc
	hookWatcher *session.StatusFileWatcher
	onListening func()

	// listenerMu guards listener: the address Listen bound ahead of Start,
	// nil until then and once Start or Shutdown took it.
	listenerMu sync.Mutex
	listener   net.Listener
	// boundAddr is the address Listen (or Start without Listen) really
	// bound, kept after Start takes the listener; nil before a bind.
	boundAddr net.Addr

	menuSubscribersMu sync.Mutex
	menuSubscribers   map[chan struct{}]struct{}

	// timelineStreams counts open /timeline/stream handlers, capped at
	// timelineStreamMax; each handler decrements it when it returns.
	timelineStreams atomic.Int64
	timelineSlotsMu sync.Mutex
	timelineSlots   []*timelineSlot

	costStore *costs.Store
	// statsSource builds the `agent-deck stats` record for GET /api/stats;
	// nil turns the route's answer into 503.
	statsSource StatsSource
	mutator     SessionMutator
	skills      SkillsService
	mcpMgr      MCPManager
	remoteFleet RemoteFleetLoader
	// remoteTimelineRunner opens a remote's runner for the remote timeline
	// route; nil means the configured SSH runner. Tests inject a fake.
	remoteTimelineRunner func(name string) (remoteTimelineRunner, error)
	// remoteSessionRunner opens a remote's SSH runner for remote catalog,
	// session creation, lookup, and web terminal attach; nil means the
	// configured SSH runner. Tests inject a fake.
	remoteSessionRunner func(name string) (remoteSessionRunner, error)
	// statusWorkerStarts is when GET send-status last started each
	// session's delivery worker (handlers_session_send.go).
	statusWorkerMu     sync.Mutex
	statusWorkerStarts map[string]time.Time
	// remoteTimelineSlots caps in-flight remote timeline reads per remote.
	remoteTimelineMu    sync.Mutex
	remoteTimelineSlots map[string]chan struct{}
	// remoteCreateSlots and remoteTerminalSlots cap concurrent remote creates
	// and live SSH-PTY web terminals per remote.
	remoteOpMu          sync.Mutex
	remoteCreateSlots   map[string]chan struct{}
	remoteTerminalSlots map[string]chan struct{}
	// terminalWSWG tracks active hijacked terminal WebSocket handlers so
	// Shutdown can wait for bridge teardown and worker joins before returning.
	terminalWSWG sync.WaitGroup
	// wsLimits holds per-server remote terminal WebSocket caps (overridable
	// per Server instance in tests without mutating package globals).
	wsLimits        remoteWSLimits
	mutationLimiter *rate.Limiter
	systemStats     *systemStatsCache
	// accountUsage feeds the "accounts" block of /api/system/stats (the web
	// footer's usage meter). nil leaves the block out; tests inject a fake.
	accountUsage accountUsageLoader

	// hookStatusLoader returns the latest hook payload for every instance
	// whose hook file is present on disk. Defaults to defaultLoadHookStatuses
	// (which reads ~/.agent-deck/hooks/) but is injectable for tests.
	hookStatusLoader func() map[string]*session.HookStatus

	// annotationLoader returns recall hints/tags per instance for a
	// profile (snapshot_annotations.go). Injectable for tests; nil disables.
	annotationLoader annotationLoader
	annotationReader *stateDBAnnotationReader

	// assistant serves /mcp, /api/assistant/v1/ and the /connect form
	// (handlers_assistant.go). nil until SetAssistantService.
	assistant *assistantWiring

	// inFlight counts requests inside a handler, excluding the event
	// streams (see trackInFlight). It is what Idle reports for the
	// headless self-restart.
	inFlight atomic.Int64

	// authThrottle locks a device after repeated failed owner auth
	// (auth_throttle.go).
	authThrottle *authThrottle
	// authLockNotice is called when a shared failed-auth lock starts
	// (SetAuthLockNotice).
	authLockNotice atomic.Pointer[func(string)]

	// weakTokenProxied is set once a weak owner token was in use while a
	// request came through a local proxy (weak_token_notice.go).
	weakTokenProxied atomic.Bool

	// updateInfoLoader reads the local update-check cache for
	// /api/settings (update.CachedUpdateInfo; never the network).
	// remoteVersionLoader reads the cached remote versions for
	// /api/remotes (session.LoadRemoteVersions; never SSH). changelog
	// overrides the embedded CHANGELOG.md for /api/whats-new. Tests inject
	// all three.
	updateInfoLoader    func(current string) (*update.UpdateInfo, error)
	remoteVersionLoader func() map[string]session.RemoteVersionState
	changelog           func() string
}

// NewServer creates a new web server with base routes and middleware.
func NewServer(cfg Config) *Server {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8420"
	}

	menuData := cfg.MenuData
	if menuData == nil {
		menuData = NewSessionDataService(cfg.Profile)
	}

	mutationLimiter := rate.NewLimiter(rate.Limit(20), 40) // 20 req/s, burst 40
	if cfg.Profile == "fixture" {
		// Playwright e2e hammers mutations across 400+ serial cases on one
		// process; production limits would flake skills/mcps/session specs.
		mutationLimiter = rate.NewLimiter(rate.Inf, 0)
	}
	s := &Server{
		cfg:              cfg,
		menuData:         menuData,
		remoteFleet:      cfg.RemoteFleet,
		menuSubscribers:  make(map[chan struct{}]struct{}),
		mutationLimiter:  mutationLimiter,
		hookStatusLoader: defaultLoadHookStatuses,
		annotationReader: &stateDBAnnotationReader{},
		authThrottle:     newAuthThrottle(),
		systemStats:      &systemStatsCache{},
		accountUsage:     defaultAccountUsageLoader(),

		updateInfoLoader:    update.CachedUpdateInfo,
		remoteVersionLoader: session.LoadRemoteVersions,
		wsLimits:            defaultRemoteWSLimits(),
	}
	s.annotationLoader = s.annotationReader.load
	s.authThrottle.onSharedLock = s.noteSharedLock
	if cfg.Token != "" && cfg.SignedInDevicesFile != "" {
		s.authThrottle.store = &signedInStore{path: cfg.SignedInDevicesFile}
		s.authThrottle.known = s.authThrottle.store.load()
	}
	if s.remoteFleet == nil {
		s.remoteFleet = session.NewRemoteFleetScanner()
	}
	s.baseCtx, s.cancelBase = context.WithCancel(context.Background())
	webLog := logging.ForComponent(logging.CompWeb)
	if pushSvc, err := newPushService(cfg, menuData); err != nil {
		webLog.Warn("push_disabled", slog.String("error", err.Error()))
	} else {
		s.push = pushSvc
		if ps, ok := pushSvc.(*pushService); ok {
			ps.approvals = s
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/s/", s.handleIndex)
	mux.HandleFunc("/g/", s.handleIndex)
	mux.HandleFunc("/manifest.webmanifest", s.handleManifest)
	mux.HandleFunc("/sw.js", s.handleServiceWorker)
	mux.Handle("/static/", gzipAndCacheStatic(http.StripPrefix("/static/", s.staticFileServer())))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		resp := map[string]any{
			"ok":   true,
			"time": time.Now().UTC().Format(time.RFC3339),
		}
		// Report #6: only disclose profile/version/mode detail to authorized
		// callers. When no token is configured (default loopback dev) every
		// request is authorized, so behavior is unchanged for normal users.
		if s.authorizeRequest(r) {
			resp["profile"] = cfg.Profile
			resp["readOnly"] = cfg.ReadOnly
			resp["webMutations"] = cfg.WebMutations
			resp["version"] = buildVersion()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/api/menu", s.handleMenu)
	mux.HandleFunc("/api/session/", s.handleSessionByID)
	mux.HandleFunc("/api/sessions", s.handleSessionsCollection)
	mux.HandleFunc("/api/remotes", s.handleRemotes)
	mux.HandleFunc("/api/remotes/", s.handleRemoteSessionRoute)
	// /api/sessions/undelete is a collection-level action (Chrome-style
	// ctrl+z undo). Register before the subtree pattern so Go 1.22+
	// ServeMux precedence routes it cleanly instead of treating
	// "undelete" as a sessionID.
	mux.HandleFunc("POST /api/sessions/undelete", s.handleSessionUndelete)
	mux.HandleFunc("/api/sessions/archived", s.handleArchivedSessions)
	mux.HandleFunc("/api/sessions/", s.handleSessionByAction)
	mux.HandleFunc("/api/groups", s.handleGroupsCollection)
	mux.HandleFunc("/api/groups/", s.handleGroupByPath)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/whats-new", s.handleWhatsNew)
	mux.HandleFunc("/api/path-suggestions", s.handlePathSuggestions)
	mux.HandleFunc("/api/profiles", s.handleProfiles)
	mux.HandleFunc("/api/push/config", s.handlePushConfig)
	mux.HandleFunc("/api/push/subscribe", s.handlePushSubscribe)
	mux.HandleFunc("/api/push/unsubscribe", s.handlePushUnsubscribe)
	mux.HandleFunc("/api/push/presence", s.handlePushPresence)
	mux.HandleFunc("/api/push/answer", s.handlePushAnswer)
	mux.HandleFunc("/events/menu", s.handleMenuEvents)
	mux.HandleFunc("/events/state", s.handleStateEvents)
	mux.HandleFunc("/ws/session/", s.handleSessionWS)
	mux.HandleFunc("/ws/remotes/", s.handleRemoteSessionWS)

	// Feature routes (command center, costs, system, skills, MCPs) register
	// themselves from their handlers_<feature>.go files; see routes.go.
	s.mountFeatureRoutes(mux)

	handler := frameProtect(s.allowHosts(s.noteProxiedRequests(s.throttleAuth(s.tokenCookie(s.trackInFlight(withRecover(s.csrfProtect(mux))))))))

	s.httpServer = &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		BaseContext:       func(_ net.Listener) context.Context { return s.baseCtx },
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	return s
}

// Addr returns the listen address.
func (s *Server) Addr() string {
	return s.httpServer.Addr
}

// Handler returns the configured HTTP handler (used by tests).
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// SetOnListening sets fn to run once Start has bound the listen address,
// before it serves requests. It is not called when binding fails.
func (s *Server) SetOnListening(fn func()) {
	s.onListening = fn
}

// Listen binds the listen address without serving yet, so a caller can
// tell the owner where the server is (the /?token= link) only once the port
// is really its own. Start then serves on that listener; Shutdown closes it
// when Start never ran. Calling Start without Listen binds as before.
func (s *Server) Listen() error {
	if err := s.checkBindSecurity(); err != nil {
		return err
	}
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	if s.listener != nil {
		return errors.New("web server already listening")
	}
	ln, err := net.Listen("tcp", s.listenAddr())
	if err != nil {
		return err
	}
	s.listener = ln
	s.boundAddr = ln.Addr()
	return nil
}

// BoundAddr is the address Listen bound: the real IP and port, which can
// differ from the configured host (net.Listen binds "localhost" to one
// address only, 127.0.0.1 first). nil before a successful bind.
func (s *Server) BoundAddr() net.Addr {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	return s.boundAddr
}

// takeListener returns the listener Listen bound, if any, and forgets it.
func (s *Server) takeListener() net.Listener {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	ln := s.listener
	s.listener = nil
	return ln
}

// listenAddr is the address to bind (http.Server's default when empty).
func (s *Server) listenAddr() string {
	if s.httpServer.Addr == "" {
		return ":http"
	}
	return s.httpServer.Addr
}

// Start starts the HTTP server and blocks until shutdown or error.
// Returns nil on graceful shutdown.
func (s *Server) Start() error {
	// Defense-in-depth: refuse to bind an unauthenticated non-loopback
	// address even if a caller bypassed the CLI flag check. See report #1.
	if err := s.checkBindSecurity(); err != nil {
		return err
	}
	if s.remoteFleet != nil {
		s.remoteFleet.Start(s.baseCtx)
	}
	// Probe CLIs for model lists in the background, so /api/settings never
	// waits on one (#2664).
	session.WarmModelCatalog()

	webLog := logging.ForComponent(logging.CompWeb)
	if watcher, err := session.NewStatusFileWatcher(func() {
		s.notifyMenuChanged()
		if s.push != nil {
			s.push.TriggerSync()
		}
	}); err != nil {
		webLog.Warn("hooks_watcher_disabled", slog.String("error", err.Error()))
	} else {
		s.hookWatcher = watcher
		go watcher.Start()
	}

	if s.push != nil {
		s.push.Start(s.baseCtx)
	}
	s.startVoiceProducer()
	s.startRemoteStatusForward(s.remoteFwdNames, s.remoteFwdRunner)
	err := s.listenAndServe()
	s.stopRemoteStatusForward()
	s.stopVoiceProducer()
	if s.hookWatcher != nil {
		s.hookWatcher.Stop()
		s.hookWatcher = nil
	}
	if s.annotationReader != nil {
		s.annotationReader.close()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		if s.cancelBase != nil {
			s.cancelBase()
		}
		return err
	}
	return nil
}

// listenAndServe is http.Server.ListenAndServe with the onListening hook
// between binding and serving. It serves on the listener Listen bound, if
// any.
func (s *Server) listenAndServe() error {
	ln := s.takeListener()
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", s.listenAddr()); err != nil {
			return err
		}
		// Start without Listen: record the bound address before serving,
		// as Listen does, so the Host allowlist knows it (WT5-1).
		s.listenerMu.Lock()
		s.boundAddr = ln.Addr()
		s.listenerMu.Unlock()
	}
	if s.onListening != nil {
		s.onListening()
	}
	return s.httpServer.Serve(ln)
}

// pendingDeleteFinalizer is implemented by a mutator whose deletes stay
// undoable for a while (ui.WebMutator): once the server stops they can no
// longer be undone, so Shutdown finalizes them.
type pendingDeleteFinalizer interface {
	FinalizePendingDeletes()
}

// pendingDeleteFinalizeTimeout caps the undoable-delete sweep in Shutdown:
// an inbox file under lock contention can hold it for seconds, and whatever
// is not swept by then keeps its pending record for the next start's
// reconcile.
var pendingDeleteFinalizeTimeout = 5 * time.Second

// finalizePendingDeletesBounded runs f.FinalizePendingDeletes and waits at
// most timeout for it.
func finalizePendingDeletesBounded(f pendingDeleteFinalizer, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.FinalizePendingDeletes()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// Shutdown gracefully stops the server. Deletes still undoable through the
// mutator are finalized once the listener is down.
func (s *Server) Shutdown(ctx context.Context) error {
	if f, ok := s.mutator.(pendingDeleteFinalizer); ok {
		defer finalizePendingDeletesBounded(f, pendingDeleteFinalizeTimeout)
	}
	// The voice producer says "off" (reason stopped) before the server
	// goes: a follower must never keep "listening" from a stopped producer.
	s.stopVoiceProducer()
	if s.cancelBase != nil {
		// Signal long-lived handlers (SSE/WS) to stop promptly.
		s.cancelBase()
	}
	if s.hookWatcher != nil {
		s.hookWatcher.Stop()
		s.hookWatcher = nil
	}

	// A listener Listen bound but Start never served: http.Server does not
	// know it, so close it here.
	if ln := s.takeListener(); ln != nil {
		_ = ln.Close()
	}

	err := s.httpServer.Shutdown(ctx)
	if err != nil {
		// Long-lived connections may still block graceful shutdown. Force close
		// as a fallback so Ctrl+C exits promptly.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			if closeErr := s.httpServer.Close(); closeErr != nil {
				return fmt.Errorf("graceful shutdown timed out and force close failed: %w", closeErr)
			}
			err = nil
		}
	}

	// http.Server.Shutdown does not track hijacked WebSocket connections.
	// cancelBase above signaled active terminal handlers to close; join them
	// here (bounded by ctx) so bridge cleanup and worker goroutines finish
	// before Shutdown returns (AGENTS.md rule 4).
	wsDone := make(chan struct{})
	go func() {
		s.terminalWSWG.Wait()
		close(wsDone)
	}()
	select {
	case <-wsDone:
	case <-ctx.Done():
		if err == nil {
			err = ctx.Err()
		}
	}

	return err
}

// streamPathPrefixes are the long-lived responses that never count as
// in-flight work: the browser's EventSource reconnects on its own the
// moment the connection drops, so an open event stream must not keep a
// headless server from restarting into a new build. A terminal WebSocket
// (/ws/session/) is not on this list: someone is typing into it.
var streamPathPrefixes = []string{"/events/", "/api/costs/stream"}

func isStreamPath(path string) bool {
	for _, p := range streamPathPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	// GET /api/sessions/{id}/timeline/stream, one session's follow frames.
	return strings.HasPrefix(path, "/api/sessions/") && strings.HasSuffix(path, "/timeline/stream")
}

// trackInFlight counts requests from handler entry to exit so Idle can
// tell when it is safe to hand the process over.
func (s *Server) trackInFlight(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isStreamPath(r.URL.Path) {
			s.inFlight.Add(1)
			defer s.inFlight.Add(-1)
		}
		next.ServeHTTP(w, r)
	})
}

// Idle reports whether no request (event streams excluded) is being
// served right now. `web --no-tui` uses it as the self-restart gate.
func (s *Server) Idle() bool {
	return s.inFlight.Load() == 0
}

func withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logging.ForComponent(logging.CompWeb).Error("panic",
					slog.String("recover", fmt.Sprintf("%v", rec)),
					slog.String("path", r.URL.Path))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) String() string {
	return fmt.Sprintf("web-server(addr=%s, profile=%s, readOnly=%t)", s.cfg.ListenAddr, s.cfg.Profile, s.cfg.ReadOnly)
}

func (s *Server) subscribeMenuChanges() chan struct{} {
	ch := make(chan struct{}, 1)
	s.menuSubscribersMu.Lock()
	s.menuSubscribers[ch] = struct{}{}
	s.menuSubscribersMu.Unlock()
	return ch
}

func (s *Server) unsubscribeMenuChanges(ch chan struct{}) {
	if ch == nil {
		return
	}
	s.menuSubscribersMu.Lock()
	if _, ok := s.menuSubscribers[ch]; ok {
		delete(s.menuSubscribers, ch)
		close(ch)
	}
	s.menuSubscribersMu.Unlock()
}

func (s *Server) SetCostStore(store *costs.Store) {
	s.costStore = store
}

// SetMutator injects the session mutator implementation (typically *ui.WebMutator).
func (s *Server) SetMutator(m SessionMutator) {
	s.mutator = m
}

// SetSkillsService injects an alternate SkillsService (used by tests).
// When nil, handlers fall back to defaultSkillsService.
func (s *Server) SetSkillsService(svc SkillsService) {
	s.skills = svc
}

// HasMutator reports whether a SessionMutator has been wired. Mutating
// endpoints (POST/PATCH/DELETE) return 503 NOT_IMPLEMENTED when this is
// false, even if WebMutations is true. Exposed for regression tests on the
// `agent-deck web` bootstrap path.
func (s *Server) HasMutator() bool {
	return s.mutator != nil
}

func (s *Server) notifyMenuChanged() {
	// A restore may preserve timestamps. Honor the watcher before waking
	// subscribers, even if the next stat would reuse the old names.
	hookListing.Invalidate()
	conductorListing.Invalidate()

	// Clear the fallback cache before a subscriber loads the changed menu.
	// Headless mode has no TUI publisher, so the next load reads storage.
	if mmd, ok := s.menuData.(*MemoryMenuData); ok {
		mmd.InvalidateCache()
	}

	s.menuSubscribersMu.Lock()
	for ch := range s.menuSubscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.menuSubscribersMu.Unlock()
}

// checkMutationsAllowed writes a 403 response and returns false when the
// server is read-only or web mutations are disabled.
func (s *Server) checkMutationsAllowed(w http.ResponseWriter) bool {
	if s.cfg.ReadOnly || !s.cfg.WebMutations {
		writeAPIError(w, http.StatusForbidden, ErrCodeForbidden, "web mutations are disabled")
		return false
	}
	return true
}

// checkMutationRateLimit writes a 429 response and returns false when the rate limit is exceeded.
func (s *Server) checkMutationRateLimit(w http.ResponseWriter) bool {
	if !s.mutationLimiter.Allow() {
		writeAPIError(w, http.StatusTooManyRequests, ErrCodeRateLimited, "too many requests")
		return false
	}
	return true
}
