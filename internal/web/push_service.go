package web

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

const (
	pushSubscriptionsFileName = "web_push_subscriptions.json"
	defaultPushPollInterval   = 3 * time.Second
)

type pushSubscription struct {
	Endpoint       string               `json:"endpoint"`
	ExpirationTime any                  `json:"expirationTime,omitempty"`
	Keys           pushSubscriptionKeys `json:"keys"`
	ClientFocused  *bool                `json:"clientFocused,omitempty"`
	FocusUpdatedAt time.Time            `json:"focusUpdatedAt,omitempty"`
}

type pushSubscriptionKeys struct {
	P256DH string `json:"p256dh"`
	Auth   string `json:"auth"`
}

func (s pushSubscription) normalize() pushSubscription {
	s.Endpoint = strings.TrimSpace(s.Endpoint)
	s.Keys.P256DH = strings.TrimSpace(s.Keys.P256DH)
	s.Keys.Auth = strings.TrimSpace(s.Keys.Auth)
	return s
}

func (s pushSubscription) validate() error {
	sub := s.normalize()
	if sub.Endpoint == "" {
		return fmt.Errorf("endpoint is required")
	}
	if err := validatePushEndpoint(sub.Endpoint); err != nil {
		return err
	}
	if sub.Keys.P256DH == "" {
		return fmt.Errorf("keys.p256dh is required")
	}
	if sub.Keys.Auth == "" {
		return fmt.Errorf("keys.auth is required")
	}
	return nil
}

type pushSubscriptionFile struct {
	UpdatedAt     time.Time          `json:"updatedAt"`
	Subscriptions []pushSubscription `json:"subscriptions"`
}

type pushSubscriptionStore interface {
	List(ctx context.Context) ([]pushSubscription, error)
	Upsert(ctx context.Context, sub pushSubscription) error
	UpdateFocusByEndpoint(ctx context.Context, endpoint string, focused bool) error
	RemoveByEndpoint(ctx context.Context, endpoint string) error
	Count(ctx context.Context) (int, error)
}

type pushSubscriptionFileStore struct {
	path string
	mu   sync.Mutex
}

func newPushSubscriptionFileStore(profile string) (*pushSubscriptionFileStore, error) {
	// #1790/#1822 F1: route through the guarded resolver — this store's
	// path lives under the profile dir and callers below persist to it
	// (creating the dir as needed), so a bare GetEffectiveProfile would
	// bypass the #1790 guard for a CLAUDE_CONFIG_DIR-inferred profile that
	// doesn't exist yet.
	resolvedProfile, err := session.ResolveProfileForStorage(profile)
	if err != nil {
		return nil, fmt.Errorf("resolve profile: %w", err)
	}
	profileDir, err := session.GetProfileDir(resolvedProfile)
	if err != nil {
		return nil, fmt.Errorf("resolve profile dir: %w", err)
	}
	return &pushSubscriptionFileStore{
		path: filepath.Join(profileDir, pushSubscriptionsFileName),
	}, nil
}

func (s *pushSubscriptionFileStore) List(_ context.Context) ([]pushSubscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.readLocked()
	if err != nil {
		return nil, err
	}
	out := make([]pushSubscription, len(data.Subscriptions))
	copy(out, data.Subscriptions)
	return out, nil
}

func (s *pushSubscriptionFileStore) Count(ctx context.Context) (int, error) {
	subs, err := s.List(ctx)
	if err != nil {
		return 0, err
	}
	return len(subs), nil
}

func (s *pushSubscriptionFileStore) Upsert(_ context.Context, sub pushSubscription) error {
	sub = sub.normalize()
	if err := sub.validate(); err != nil {
		return err
	}
	if sub.ClientFocused != nil && sub.FocusUpdatedAt.IsZero() {
		sub.FocusUpdatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.readLocked()
	if err != nil {
		return err
	}

	updated := false
	for i := range data.Subscriptions {
		if data.Subscriptions[i].Endpoint != sub.Endpoint {
			continue
		}
		// Preserve last known focus state unless caller explicitly sends one.
		if sub.ClientFocused == nil && data.Subscriptions[i].ClientFocused != nil {
			sub.ClientFocused = data.Subscriptions[i].ClientFocused
			sub.FocusUpdatedAt = data.Subscriptions[i].FocusUpdatedAt
		}
		data.Subscriptions[i] = sub
		updated = true
		break
	}
	if !updated {
		data.Subscriptions = append(data.Subscriptions, sub)
	}
	data.UpdatedAt = time.Now().UTC()

	return s.writeLocked(data)
}

func (s *pushSubscriptionFileStore) UpdateFocusByEndpoint(_ context.Context, endpoint string, focused bool) error {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return fmt.Errorf("endpoint is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.readLocked()
	if err != nil {
		return err
	}

	found := false
	for i := range data.Subscriptions {
		if data.Subscriptions[i].Endpoint != endpoint {
			continue
		}
		focusedCopy := focused
		data.Subscriptions[i].ClientFocused = &focusedCopy
		data.Subscriptions[i].FocusUpdatedAt = time.Now().UTC()
		found = true
		break
	}
	if !found {
		return nil
	}

	data.UpdatedAt = time.Now().UTC()
	return s.writeLocked(data)
}

func (s *pushSubscriptionFileStore) RemoveByEndpoint(_ context.Context, endpoint string) error {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := s.readLocked()
	if err != nil {
		return err
	}

	filtered := make([]pushSubscription, 0, len(data.Subscriptions))
	for _, sub := range data.Subscriptions {
		if sub.Endpoint == endpoint {
			continue
		}
		filtered = append(filtered, sub)
	}

	data.Subscriptions = filtered
	data.UpdatedAt = time.Now().UTC()
	return s.writeLocked(data)
}

func (s *pushSubscriptionFileStore) readLocked() (*pushSubscriptionFile, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &pushSubscriptionFile{
				UpdatedAt:     time.Now().UTC(),
				Subscriptions: []pushSubscription{},
			}, nil
		}
		return nil, fmt.Errorf("read push subscriptions: %w", err)
	}

	var file struct {
		UpdatedAt     time.Time         `json:"updatedAt"`
		Subscriptions []json.RawMessage `json:"subscriptions"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse push subscriptions: %w", err)
	}
	data := pushSubscriptionFile{UpdatedAt: file.UpdatedAt, Subscriptions: []pushSubscription{}}
	for i, entry := range file.Subscriptions {
		if sub, ok := loadStoredPushSubscription(i, entry); ok {
			data.Subscriptions = append(data.Subscriptions, sub)
		}
	}
	return &data, nil
}

// loadStoredPushSubscription re-validates one stored entry on load (defence
// in depth behind the dial check). A file written by an older release, or
// edited by hand, can hold an entry that does not decode or whose endpoint
// the subscribe-time rules refuse; that entry is logged and left out, and
// the next write drops it from the file. The others still load.
func loadStoredPushSubscription(index int, entry json.RawMessage) (pushSubscription, bool) {
	var sub pushSubscription
	if err := json.Unmarshal(entry, &sub); err != nil {
		pushLog.Warn("push_subscription_dropped_on_load",
			slog.Int("index", index),
			slog.String("reason", "entry does not decode"))
		return pushSubscription{}, false
	}
	if err := storedPushSubscriptionCheck(sub); err != nil {
		pushLog.Warn("push_subscription_dropped_on_load",
			slog.Int("index", index),
			slog.String("endpoint", endpointForLog(sub.Endpoint)),
			slog.String("reason", err.Error()))
		return pushSubscription{}, false
	}
	return sub, true
}

func (s *pushSubscriptionFileStore) writeLocked(data *pushSubscriptionFile) error {
	if data == nil {
		data = &pushSubscriptionFile{Subscriptions: []pushSubscription{}}
	}
	if data.Subscriptions == nil {
		data.Subscriptions = []pushSubscription{}
	}

	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("mkdir push subscription dir: %w", err)
	}

	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal push subscriptions: %w", err)
	}

	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write temp push subscriptions: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename push subscriptions: %w", err)
	}
	return nil
}

type webPushSender interface {
	Send(payload []byte, sub pushSubscription) (int, error)
}

// pushSendTimeout bounds one push gateway request. webpush-go falls back to
// an http.Client with no timeout, and notifySubscribers sends serially, so a
// gateway that never answers would block every later subscriber.
const pushSendTimeout = 10 * time.Second

// pushHTTPClient refuses non-public addresses at dial time
// (push_endpoint_guard.go).
var pushHTTPClient = newPushHTTPClient()

type vapidPushSender struct {
	subject    string
	publicKey  string
	privateKey string
}

func (s *vapidPushSender) Send(payload []byte, sub pushSubscription) (int, error) {
	sub = sub.normalize()
	resp, err := webpush.SendNotification(payload, &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: webpush.Keys{
			P256dh: sub.Keys.P256DH,
			Auth:   sub.Keys.Auth,
		},
	}, &webpush.Options{
		Subscriber:      s.subject,
		VAPIDPublicKey:  s.publicKey,
		VAPIDPrivateKey: s.privateKey,
		TTL:             3600,
		HTTPClient:      pushHTTPClient,
	})
	if resp != nil {
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}

	status := 0
	if resp != nil {
		status = resp.StatusCode
	}

	if err != nil {
		return status, err
	}
	if status >= 400 {
		return status, fmt.Errorf("push gateway status %d", status)
	}
	return status, nil
}

type pushTransition struct {
	Profile string
	Session *MenuSession
	Status  string
}

type pushMessage struct {
	Title      string `json:"title"`
	Body       string `json:"body"`
	Tag        string `json:"tag,omitempty"`
	Renotify   bool   `json:"renotify,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	Session    string `json:"session,omitempty"`
	Status     string `json:"status,omitempty"`
	Profile    string `json:"profile,omitempty"`
	Path       string `json:"path,omitempty"`
	Timestamp  string `json:"timestamp"`
	RequireInt bool   `json:"requireInteraction,omitempty"`
	// Approval is set when the session waits at an approval prompt
	// (push_approval.go). It never carries the request text.
	Approval *pushApproval `json:"approval,omitempty"`
}

// pushApprovalSource reads the pane of a session that turned waiting for the
// approval its push carries (the Server, push_approval.go).
type pushApprovalSource interface {
	pushApprovals(ms *MenuSession, endpoints []string) map[string]*pushApproval
	refreshPushApprovals()
}

type pushServiceAPI interface {
	Start(ctx context.Context)
	TriggerSync()
	Enabled() bool
	PublicKey() string
	Subject() string
	SubscriptionCount(ctx context.Context) (int, error)
	UpsertSubscription(ctx context.Context, sub pushSubscription) error
	UpdateSubscriptionFocus(ctx context.Context, endpoint string, focused bool) error
	RemoveSubscriptionByEndpoint(ctx context.Context, endpoint string) error
}

type pushService struct {
	enabled bool

	publicKey  string
	privateKey string
	subject    string
	profile    string
	token      string

	menuData  MenuDataLoader
	store     pushSubscriptionStore
	sender    webPushSender
	approvals pushApprovalSource

	pollInterval time.Duration
	testEvery    time.Duration

	startOnce sync.Once
	triggerCh chan struct{}

	mu          sync.Mutex
	initialized bool
	lastStatus  map[string]string
}

func newPushService(cfg Config, menuData MenuDataLoader) (pushServiceAPI, error) {
	publicKey := strings.TrimSpace(cfg.PushVAPIDPublicKey)
	privateKey := strings.TrimSpace(cfg.PushVAPIDPrivateKey)

	if publicKey == "" && privateKey == "" {
		return nil, nil
	}
	if publicKey == "" || privateKey == "" {
		return nil, fmt.Errorf("both push vapid public and private keys are required")
	}

	subject := strings.TrimSpace(cfg.PushVAPIDSubject)
	if subject == "" {
		subject = "mailto:agentdeck@localhost"
	}

	store, err := newPushSubscriptionFileStore(cfg.Profile)
	if err != nil {
		return nil, err
	}
	// [web] push_deny_prefixes: opt-in extra ranges, such as a NAT64
	// network-specific prefix. `agent-deck web` warns about bad entries.
	denyPrefixes, _ := ParsePushDenyPrefixes(session.GetWebPushDenyPrefixes())
	setPushExtraDenyPrefixes(denyPrefixes)

	return &pushService{
		enabled:      true,
		publicKey:    publicKey,
		privateKey:   privateKey,
		subject:      subject,
		profile:      session.GetEffectiveProfile(cfg.Profile),
		token:        strings.TrimSpace(cfg.Token),
		menuData:     menuData,
		store:        store,
		sender:       &vapidPushSender{subject: subject, publicKey: publicKey, privateKey: privateKey},
		pollInterval: defaultPushPollInterval,
		testEvery:    cfg.PushTestInterval,
		triggerCh:    make(chan struct{}, 1),
		lastStatus:   make(map[string]string),
	}, nil
}

func (p *pushService) Start(ctx context.Context) {
	if p == nil || !p.enabled {
		return
	}
	p.startOnce.Do(func() {
		go p.run(ctx)
	})
}

func (p *pushService) TriggerSync() {
	if p == nil || !p.enabled {
		return
	}
	select {
	case p.triggerCh <- struct{}{}:
	default:
	}
}

func (p *pushService) Enabled() bool {
	return p != nil && p.enabled
}

func (p *pushService) PublicKey() string {
	if p == nil {
		return ""
	}
	return p.publicKey
}

func (p *pushService) Subject() string {
	if p == nil {
		return ""
	}
	return p.subject
}

func (p *pushService) SubscriptionCount(ctx context.Context) (int, error) {
	if p == nil || p.store == nil {
		return 0, nil
	}
	return p.store.Count(ctx)
}

func (p *pushService) UpsertSubscription(ctx context.Context, sub pushSubscription) error {
	if p == nil || !p.enabled || p.store == nil {
		return fmt.Errorf("push service is not configured")
	}
	return p.store.Upsert(ctx, sub)
}

func (p *pushService) RemoveSubscriptionByEndpoint(ctx context.Context, endpoint string) error {
	if p == nil || !p.enabled || p.store == nil {
		return fmt.Errorf("push service is not configured")
	}
	return p.store.RemoveByEndpoint(ctx, endpoint)
}

func (p *pushService) UpdateSubscriptionFocus(ctx context.Context, endpoint string, focused bool) error {
	if p == nil || !p.enabled || p.store == nil {
		return fmt.Errorf("push service is not configured")
	}
	return p.store.UpdateFocusByEndpoint(ctx, endpoint, focused)
}

var pushLog = logging.ForComponent(logging.CompWeb)

func (p *pushService) run(ctx context.Context) {
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()

	var testTicker *time.Ticker
	var testTick <-chan time.Time
	if p.testEvery > 0 {
		testTicker = time.NewTicker(p.testEvery)
		testTick = testTicker.C
		pushLog.Info("push_test_enabled", slog.String("interval", p.testEvery.String()))
		defer testTicker.Stop()
	}

	// Prime baseline to avoid startup notification flood.
	p.syncOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.syncOnce(ctx)
		case <-p.triggerCh:
			p.syncOnce(ctx)
		case <-testTick:
			p.sendTestPush(ctx)
		}
	}
}

func (p *pushService) syncOnce(ctx context.Context) {
	if p.approvals != nil {
		p.approvals.refreshPushApprovals()
	}
	snapshot, err := p.menuData.LoadMenuSnapshot()
	if err != nil {
		pushLog.Error("push_snapshot_load_failed", slog.String("error", err.Error()))
		return
	}

	current := make(map[string]string)
	sessions := make(map[string]*MenuSession)
	for _, item := range snapshot.Items {
		if item.Type != MenuItemTypeSession || item.Session == nil {
			continue
		}
		sessionCopy := *item.Session
		current[item.Session.ID] = strings.ToLower(string(item.Session.Status))
		sessions[item.Session.ID] = &sessionCopy
	}

	transitions := make([]pushTransition, 0)

	p.mu.Lock()
	if !p.initialized {
		p.lastStatus = current
		p.initialized = true
		p.mu.Unlock()
		return
	}

	for sessionID, status := range current {
		prev := strings.ToLower(strings.TrimSpace(p.lastStatus[sessionID]))
		if prev == status {
			continue
		}
		if status != "waiting" && status != "error" && status != "idle" {
			continue
		}

		sessionMeta := sessions[sessionID]
		if sessionMeta == nil {
			continue
		}
		transitions = append(transitions, pushTransition{
			Profile: snapshot.Profile,
			Session: sessionMeta,
			Status:  status,
		})
		pushLog.Debug("push_transition",
			slog.String("session", sessionID),
			slog.String("profile", snapshot.Profile),
			slog.String("from", prev),
			slog.String("to", status))
	}

	p.lastStatus = current
	p.mu.Unlock()

	for _, tr := range transitions {
		p.notifySubscribers(ctx, tr)
	}
}

func (p *pushService) notifySubscribers(ctx context.Context, tr pushTransition) {
	if p == nil || p.store == nil || p.sender == nil || tr.Session == nil {
		return
	}

	subs, err := p.store.List(ctx)
	if err != nil {
		pushLog.Error("push_list_subscriptions_failed", slog.String("error", err.Error()))
		return
	}
	if len(subs) == 0 {
		return
	}
	pushLog.Debug("push_notifying",
		slog.String("session", tr.Session.ID),
		slog.String("status", tr.Status),
		slog.Int("subscribers", len(subs)))

	msg := pushMessage{
		Title:      pushTitleForStatus(tr),
		Body:       pushBodyForStatus(tr),
		Tag:        fmt.Sprintf("agentdeck-%s-%s", tr.Session.ID, tr.Status),
		Renotify:   true,
		SessionID:  tr.Session.ID,
		Session:    tr.Session.Title,
		Status:     tr.Status,
		Profile:    tr.Profile,
		Path:       p.routePath("/s/" + url.PathEscape(tr.Session.ID)),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		RequireInt: tr.Status == "error",
	}

	targets := make([]pushSubscription, 0, len(subs))
	for _, sub := range subs {
		if !p.sendableSubscription(ctx, sub) {
			continue
		}
		if !shouldNotifySubscription(sub, tr) {
			pushLog.Debug("push_skipped",
				slog.String("endpoint", endpointForLog(sub.Endpoint)),
				slog.String("session", tr.Session.ID),
				slog.String("status", tr.Status),
				slog.String("reason", "focused_state"),
				slog.String("state", focusStateForLog(sub)))
			continue
		}
		targets = append(targets, sub)
	}
	if len(targets) == 0 {
		return
	}

	var approvals map[string]*pushApproval
	if p.approvals != nil && tr.Status == "waiting" {
		endpoints := make([]string, 0, len(targets))
		for _, sub := range targets {
			endpoints = append(endpoints, sub.Endpoint)
		}
		approvals = p.approvals.pushApprovals(tr.Session, endpoints)
	}

	baseBody, baseRequire := msg.Body, msg.RequireInt
	for _, sub := range targets {
		msg.Approval, msg.Body, msg.RequireInt = approvals[sub.Endpoint], baseBody, baseRequire
		if msg.Approval != nil {
			msg.Body = pushApprovalBody(msg.Approval)
			msg.RequireInt = true
		}
		payload, err := json.Marshal(msg)
		if err != nil {
			pushLog.Error("push_marshal_failed", slog.String("error", err.Error()))
			return
		}
		statusCode, err := p.sender.Send(payload, sub)
		if err == nil {
			pushLog.Debug("push_sent",
				slog.String("endpoint", endpointForLog(sub.Endpoint)),
				slog.Int("http_status", statusCode),
				slog.String("session", tr.Session.ID),
				slog.String("status_change", tr.Status))
			continue
		}

		pushLog.Error("push_send_failed",
			slog.String("endpoint", endpointForLog(sub.Endpoint)),
			slog.Int("http_status", statusCode),
			slog.String("session", tr.Session.ID),
			slog.String("status_change", tr.Status),
			slog.String("error", pushErrorForLog(err, statusCode)))
		if statusCode == http.StatusGone || statusCode == http.StatusNotFound {
			_ = p.store.RemoveByEndpoint(ctx, sub.Endpoint)
		}
	}
}

// storedPushSubscriptionCheck is the send-time check; a test that sends to
// an httptest server on loopback swaps it along with pushDialAllowed.
var storedPushSubscriptionCheck = pushSubscription.validate

// sendableSubscription re-checks a stored subscription before a send. A
// file written by an older release, before endpoints were validated at
// subscribe time, can hold an http, loopback or private endpoint; such an
// entry is never sent to and is removed from the store.
func (p *pushService) sendableSubscription(ctx context.Context, sub pushSubscription) bool {
	err := storedPushSubscriptionCheck(sub)
	if err == nil {
		return true
	}
	pushLog.Warn("push_subscription_dropped",
		slog.String("endpoint", endpointForLog(sub.Endpoint)),
		slog.String("reason", err.Error()))
	_ = p.store.RemoveByEndpoint(ctx, sub.Endpoint)
	return false
}

func (p *pushService) sendTestPush(ctx context.Context) {
	if p == nil || p.store == nil || p.sender == nil {
		return
	}

	subs, err := p.store.List(ctx)
	if err != nil {
		pushLog.Error("push_test_list_failed", slog.String("error", err.Error()))
		return
	}
	if len(subs) == 0 {
		pushLog.Debug("push_test_skipped_no_subs")
		return
	}

	now := time.Now().UTC()
	msg := pushMessage{
		Title:     "Agent Deck: Push Test",
		Body:      fmt.Sprintf("Periodic test notification (%s)", now.Format(time.RFC3339)),
		Tag:       fmt.Sprintf("agentdeck-test-%d", now.UnixNano()),
		Renotify:  true,
		Status:    "test",
		Path:      p.routePath("/"),
		Timestamp: now.Format(time.RFC3339),
	}

	payload, err := json.Marshal(msg)
	if err != nil {
		pushLog.Error("push_test_marshal_failed", slog.String("error", err.Error()))
		return
	}

	pushLog.Debug("push_test_sending", slog.Int("subscribers", len(subs)))
	for _, sub := range subs {
		if !p.sendableSubscription(ctx, sub) {
			continue
		}
		if !shouldNotifySubscription(sub, pushTransition{Status: "test"}) {
			pushLog.Debug("push_test_skipped",
				slog.String("endpoint", endpointForLog(sub.Endpoint)),
				slog.String("reason", "focused_state"),
				slog.String("state", focusStateForLog(sub)))
			continue
		}
		statusCode, err := p.sender.Send(payload, sub)
		if err == nil {
			pushLog.Debug("push_test_sent",
				slog.String("endpoint", endpointForLog(sub.Endpoint)),
				slog.Int("http_status", statusCode))
			continue
		}

		pushLog.Error("push_test_send_failed",
			slog.String("endpoint", endpointForLog(sub.Endpoint)),
			slog.Int("http_status", statusCode),
			slog.String("error", pushErrorForLog(err, statusCode)))
		if statusCode == http.StatusGone || statusCode == http.StatusNotFound {
			_ = p.store.RemoveByEndpoint(ctx, sub.Endpoint)
		}
	}
}

func pushTitleForStatus(tr pushTransition) string {
	sessionName := ""
	if tr.Session != nil {
		sessionName = strings.TrimSpace(tr.Session.Title)
		if sessionName == "" {
			sessionName = strings.TrimSpace(tr.Session.ID)
		}
	}
	if sessionName == "" {
		sessionName = "Session"
	}

	if tr.Status == "error" {
		return fmt.Sprintf("Agent Deck: %s (error)", sessionName)
	}
	if tr.Status == "idle" {
		return fmt.Sprintf("Agent Deck: %s (idle)", sessionName)
	}
	return fmt.Sprintf("Agent Deck: %s (waiting)", sessionName)
}

// pushApprovalBody is lock-screen text: the kind of prompt, never its text.
func pushApprovalBody(approval *pushApproval) string {
	tool := "Codex"
	if approval.Kind == pushApprovalKindClaude {
		tool = "Claude"
	}
	// Some clients only support a tap, even when the push offers Deny.
	return tool + " wants approval. Open the app to review."
}

func pushBodyForStatus(tr pushTransition) string {
	sessionName := strings.TrimSpace(tr.Session.Title)
	if sessionName == "" {
		sessionName = tr.Session.ID
	}
	if tr.Status == "" {
		return fmt.Sprintf("%s changed status.", sessionName)
	}
	return fmt.Sprintf("%s changed to %s.", sessionName, tr.Status)
}

func shouldNotifySubscription(sub pushSubscription, tr pushTransition) bool {
	_ = tr
	if sub.ClientFocused == nil {
		return false
	}
	return !*sub.ClientFocused
}

// endpointForLog returns only the push service host of a subscription
// endpoint. The endpoint path is the subscription's capability token, so an
// endpoint that does not parse as a URL with a host is replaced entirely by
// logging.RedactedURL rather than logged in part.
func endpointForLog(endpoint string) string {
	if strings.TrimSpace(endpoint) == "" {
		return ""
	}
	u, err := url.Parse(endpoint)
	if err == nil && u.Host != "" {
		return u.Host
	}
	return logging.RedactedURL
}

// pushErrorForLog returns the text to log for a failed push send. It never
// contains any part of the error text: the endpoint path is the
// subscription's capability token, and transport errors can repeat it in any
// encoding, in nested causes or in their Op and Net fields. The text is built
// only from the HTTP status code (status=none when there is none) and fixed
// words: the error classes found in the chain (pushErrorClasses) and, for a
// *url.Error or *net.OpError, its Op and Net when they are known constants
// (pushLogOps), otherwise "other".
func pushErrorForLog(err error, statusCode int) string {
	if err == nil {
		return ""
	}
	status := "none"
	if statusCode > 0 {
		status = strconv.Itoa(statusCode)
	}
	var (
		classes        []string
		urlOp, netOp   string
		netName        string
		hasURL, hasNet bool
	)
	add := func(c string) {
		for _, have := range classes {
			if have == c {
				return
			}
		}
		classes = append(classes, c)
	}
	walkPushError(err, func(e error) {
		switch v := e.(type) {
		case *url.Error:
			if !hasURL {
				hasURL, urlOp = true, pushLogWord(v.Op, pushLogURLOps)
			}
		case *net.OpError:
			if !hasNet {
				hasNet = true
				netOp = pushLogWord(v.Op, pushLogNetOps)
				netName = pushLogWord(v.Net, pushLogNetworks)
			}
		}
	})
	if hasURL {
		add("url_error")
	}
	if hasNet {
		add("net_error")
	}
	for _, c := range pushErrorClasses(err) {
		add(c)
	}
	class := "other"
	if len(classes) > 0 {
		class = strings.Join(classes, ",")
	}
	out := "push send failed: status=" + status + " class=" + class
	if hasURL {
		out += " url_op=" + urlOp
	}
	if hasNet {
		out += " net_op=" + netOp + " net=" + netName
	}
	return out
}

// pushErrorClasses returns the fixed class names that apply to err, in a
// fixed order.
func pushErrorClasses(err error) []string {
	var (
		dns, tlsErr, timeout bool
	)
	walkPushError(err, func(e error) {
		switch e.(type) {
		case *net.DNSError:
			dns = true
		case tls.RecordHeaderError, *tls.RecordHeaderError, tls.AlertError, *tls.AlertError, *tls.CertificateVerificationError,
			x509.UnknownAuthorityError, *x509.UnknownAuthorityError,
			x509.HostnameError, *x509.HostnameError,
			x509.CertificateInvalidError, *x509.CertificateInvalidError:
			tlsErr = true
		}
		if t, ok := e.(interface{ Timeout() bool }); ok && t.Timeout() {
			timeout = true
		}
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		timeout = true
	}
	var out []string
	if dns {
		out = append(out, "dns")
	}
	if tlsErr {
		out = append(out, "tls")
	}
	if timeout {
		out = append(out, "timeout")
	}
	if errors.Is(err, context.Canceled) {
		out = append(out, "canceled")
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		out = append(out, "connection_refused")
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		out = append(out, "connection_reset")
	}
	if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) {
		out = append(out, "unreachable")
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		out = append(out, "eof")
	}
	return out
}

// walkPushError calls fn for err and every error it wraps, through
// Unwrap() error and Unwrap() []error, visiting at most 64 errors.
func walkPushError(err error, fn func(error)) {
	queue := []error{err}
	for seen := 0; len(queue) > 0 && seen < 64; seen++ {
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		fn(e)
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, u.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, u.Unwrap()...)
		}
	}
}

// Known values of url.Error.Op, net.OpError.Op and net.OpError.Net. Any other
// value is logged as "other".
var (
	pushLogURLOps = []string{
		"Get", "Head", "Post", "Put", "Patch", "Delete", "Connect", "Options", "Trace",
		"parse",
	}
	pushLogNetOps   = []string{"dial", "read", "write", "close", "accept", "listen", "proxyconnect", "remote error"}
	pushLogNetworks = []string{"tcp", "tcp4", "tcp6", "udp", "udp4", "udp6", "ip", "ip4", "ip6", "unix", "unixgram", "unixpacket"}
)

// pushLogWord returns s when it is exactly one of allowed, otherwise "other".
func pushLogWord(s string, allowed []string) string {
	for _, a := range allowed {
		if s == a {
			return a
		}
	}
	return "other"
}

func focusStateForLog(sub pushSubscription) string {
	if sub.ClientFocused == nil {
		return "unknown"
	}
	if *sub.ClientFocused {
		return "focused"
	}
	return "unfocused"
}

func (p *pushService) routePath(basePath string) string {
	basePath = strings.TrimSpace(basePath)
	if basePath == "" {
		basePath = "/"
	}
	if p == nil || strings.TrimSpace(p.token) == "" {
		return basePath
	}

	u := &url.URL{Path: basePath}
	query := u.Query()
	query.Set("token", p.token)
	u.RawQuery = query.Encode()
	return u.String()
}
