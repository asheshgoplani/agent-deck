package session

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// openCodeAPIPollTimeout bounds one status poll of the local OpenCode 2
// service. A miss falls through to the event stream and the pane.
const openCodeAPIPollTimeout = 800 * time.Millisecond

// openCodeAPIStatusTTL is how long a poll result is reused. A status sweep
// is every couple of seconds; asking the service on every sweep would block
// that pass on two loopback GETs per OpenCode 2 session.
const openCodeAPIStatusTTL = 5 * time.Second

var openCodeAPIPollClient = &http.Client{
	Timeout: openCodeAPIPollTimeout,
	// The password is only for the loopback URL resolveOpenCodeService
	// returned. A redirect must not carry it anywhere else.
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// openCodeAPIStatusMemo reuses one poll per bound session. Guarded by its own
// mutex: the poll runs outside Instance.mu, and a later sweep may read it
// while that poll stores.
type openCodeAPIStatusMemo struct {
	mu        sync.Mutex
	sessionID string
	at        time.Time
	running   bool
	ok        bool
}

func (m *openCodeAPIStatusMemo) lookup(sessionID string, ttl time.Duration) (running, ok, fresh bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionID != sessionID || m.at.IsZero() || time.Since(m.at) >= ttl {
		return false, false, false
	}
	return m.running, m.ok, true
}

func (m *openCodeAPIStatusMemo) store(sessionID string, running, ok bool) {
	m.mu.Lock()
	m.sessionID = sessionID
	m.at = time.Now()
	m.running = running
	m.ok = ok
	m.mu.Unlock()
}

// openCodeAPISessionRunning reports whether the OpenCode 2 API says sessionID
// is working. A session is running when it is in GET /api/session/active, or
// GET /api/experimental/job lists a running job for it (a background shell
// included). ok is false when the service cannot be asked, so the caller
// keeps the event stream and the pane.
//
// The poll is skipped unless this is a local OpenCode 2 binary and
// [opencode].disable_sse_status is unset, the same gates as OpenCodeSSETarget.
// The service URL comes from resolveOpenCodeService, so the password is sent
// only when service.json describes that URL. A result is reused for
// openCodeAPIStatusTTL.
func (i *Instance) openCodeAPISessionRunning(sessionID string) (running, ok bool) {
	if sessionID == "" || i == nil {
		return false, false
	}
	if !i.openCodeAPIStatusAllowed() {
		return false, false
	}
	if running, ok, fresh := i.openCodeAPIMemo.lookup(sessionID, openCodeAPIStatusTTL); fresh {
		return running, ok
	}
	svc, err := i.resolveOpenCodeService()
	if err != nil || svc.URL == "" {
		if err != nil {
			sessionLog.Debug("opencode_api_status_unavailable",
				slog.String("instance_id", i.ID),
				slog.String("opencode_session", sessionID),
				slog.String("error", err.Error()))
		}
		i.openCodeAPIMemo.store(sessionID, false, false)
		return false, false
	}
	running, ok = openCodeAPIQuery(svc, sessionID)
	i.openCodeAPIMemo.store(sessionID, running, ok)
	return running, ok
}

// refreshOpenCodeBindingLocked is the pane path's OpenCode session-id refresh.
// The running-job branch returns before that path, so a long job would
// otherwise keep a stale bound id. Caller holds i.mu. The lookup runs outside
// the lock, the same way the metadata block does.
func (i *Instance) refreshOpenCodeBindingLocked(syncMetadata bool) {
	if !syncMetadata || i == nil || i.Tool != "opencode" {
		return
	}
	const interval = 2 * time.Second
	if !i.lastSessionMetaSync.IsZero() && time.Since(i.lastSessionMetaSync) < interval {
		return
	}
	i.lastSessionMetaSync = time.Now()
	i.mu.Unlock()
	i.UpdateOpenCodeSession()
	i.mu.Lock()
}

// openCodeAPIStatusAllowed is the OpenCodeSSETarget gate for the shared
// service: local OpenCode 2, and not [opencode].disable_sse_status. SSH and
// sandbox are already excluded by openCodeRejectsV1LaunchFlags.
func (i *Instance) openCodeAPIStatusAllowed() bool {
	if i == nil || !i.openCodeRejectsV1LaunchFlags() {
		return false
	}
	config, err := LoadUserConfig()
	if err == nil && config != nil && config.OpenCode.DisableSSEStatus {
		return false
	}
	return true
}

func openCodeAPIQuery(svc openCodeService, sessionID string) (running, ok bool) {
	if sessionID == "" || svc.URL == "" {
		return false, false
	}
	type listed struct {
		ids map[string]bool
		ok  bool
	}
	activeCh := make(chan listed, 1)
	jobsCh := make(chan listed, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), openCodeAPIPollTimeout)
		defer cancel()
		ids, ok := openCodeAPIActive(ctx, svc)
		activeCh <- listed{ids, ok}
	}()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), openCodeAPIPollTimeout)
		defer cancel()
		ids, ok := openCodeAPIJobs(ctx, svc)
		jobsCh <- listed{ids, ok}
	}()
	active := <-activeCh
	jobs := <-jobsCh
	if !active.ok && !jobs.ok {
		return false, false
	}
	return active.ids[sessionID] || jobs.ids[sessionID], true
}

func openCodeAPIActive(ctx context.Context, svc openCodeService) (map[string]bool, bool) {
	var body struct {
		Data map[string]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	if !openCodeAPIGet(ctx, svc, "/api/session/active", &body) {
		return nil, false
	}
	active := make(map[string]bool, len(body.Data))
	for id, st := range body.Data {
		if st.Type == "running" {
			active[id] = true
		}
	}
	return active, true
}

func openCodeAPIJobs(ctx context.Context, svc openCodeService) (map[string]bool, bool) {
	var body struct {
		Data []struct {
			SessionID string `json:"sessionID"`
			Status    string `json:"status"`
		} `json:"data"`
	}
	if !openCodeAPIGet(ctx, svc, "/api/experimental/job", &body) {
		return nil, false
	}
	jobs := make(map[string]bool)
	for _, job := range body.Data {
		if job.SessionID != "" && job.Status == "running" {
			jobs[job.SessionID] = true
		}
	}
	return jobs, true
}

func openCodeAPIGet(ctx context.Context, svc openCodeService, path string, dest any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, svc.URL+path, nil)
	if err != nil {
		return false
	}
	if svc.Password != "" {
		req.SetBasicAuth("opencode", svc.Password)
	}
	resp, err := openCodeAPIPollClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	return json.NewDecoder(resp.Body).Decode(dest) == nil
}
