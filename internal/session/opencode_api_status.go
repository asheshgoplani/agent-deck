package session

import (
	"context"
	"encoding/json"
	"io"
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
// that pass on two local GETs per OpenCode 2 session.
const openCodeAPIStatusTTL = 5 * time.Second

var openCodeAPIPollClient = &http.Client{
	Timeout: openCodeAPIPollTimeout,
	// The password is only for the local URL resolveOpenCodeService returned.
	// Neither an HTTP_PROXY nor a redirect may carry it anywhere else.
	Transport: &http.Transport{IdleConnTimeout: 90 * time.Second},
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// A pass shares immutable service-wide lists. Each instance only retains
// the two answers for its bound id between sweeps.
type openCodeAPISnapshot struct {
	at          time.Time
	turns, jobs map[string]bool
}

type openCodeAPIResult struct {
	at        time.Time
	turn, job bool
}

type openCodeAPIStatusMemo struct {
	mu        sync.Mutex
	sessionID string
	result    openCodeAPIResult
}

func (i *Instance) openCodeAPIStatus(pass *StatusUpdatePass, sessionID string) openCodeAPIResult {
	if cfg := pass.UserConfig(); cfg != nil && cfg.OpenCode.DisableSSEStatus {
		return openCodeAPIResult{}
	}
	if !i.openCodeRejectsV1LaunchFlags() {
		return openCodeAPIResult{}
	}

	m := &i.openCodeAPIMemo
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessionID == sessionID && time.Since(m.result.at) < openCodeAPIStatusTTL {
		return m.result
	}
	snapshot := openCodeAPISnapshot{at: time.Now()}
	if binary, ok := i.openCodeLaunchBinary(); ok {
		snapshot = pass.openCodeSnapshot(binary)
	}
	m.sessionID = sessionID
	m.result = openCodeAPIResult{at: snapshot.at, turn: snapshot.turns[sessionID], job: snapshot.jobs[sessionID]}
	return m.result
}

// Service discovery runs the resolved executable with the process environment
// and working directory. Share only within a pass and never hold the pass
// lock while running the CLI or waiting for the two HTTP requests.
func (p *StatusUpdatePass) openCodeSnapshot(binary string) openCodeAPISnapshot {
	if p == nil {
		return openCodeAPIQuery(binary)
	}
	p.mu.Lock()
	if p.openCodePolls == nil {
		p.openCodePolls = make(map[string]func() openCodeAPISnapshot)
	}
	poll := p.openCodePolls[binary]
	if poll == nil {
		poll = sync.OnceValue(func() openCodeAPISnapshot { return openCodeAPIQuery(binary) })
		p.openCodePolls[binary] = poll
	}
	p.mu.Unlock()
	return poll()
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

func openCodeAPIQuery(binary string) openCodeAPISnapshot {
	svc, err := resolveOpenCodeServiceForBinary(binary)
	if err != nil {
		sessionLog.Debug("opencode_api_status_unavailable", slog.String("error", err.Error()))
		return openCodeAPISnapshot{at: time.Now()}
	}
	// Timestamp the request, not the response. Waiting can arrive while
	// the service is returning a list that still includes the old turn.
	snapshot := openCodeAPISnapshot{at: time.Now()}
	ctx, cancel := context.WithTimeout(context.Background(), openCodeAPIPollTimeout)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { snapshot.turns = openCodeAPIActive(ctx, svc) })
	wg.Go(func() { snapshot.jobs = openCodeAPIJobs(ctx, svc) })
	wg.Wait()
	return snapshot
}

func openCodeAPIActive(ctx context.Context, svc openCodeService) map[string]bool {
	var body struct {
		Data map[string]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	if !openCodeAPIGet(ctx, svc, "/api/session/active", &body) {
		return nil
	}
	active := make(map[string]bool, len(body.Data))
	for id, st := range body.Data {
		if st.Type == "running" {
			active[id] = true
		}
	}
	return active
}

func openCodeAPIJobs(ctx context.Context, svc openCodeService) map[string]bool {
	var body struct {
		Data []struct {
			SessionID string `json:"sessionID"`
			Status    string `json:"status"`
		} `json:"data"`
	}
	if !openCodeAPIGet(ctx, svc, "/api/experimental/job", &body) {
		return nil
	}
	jobs := make(map[string]bool)
	for _, job := range body.Data {
		if job.SessionID != "" && job.Status == "running" {
			jobs[job.SessionID] = true
		}
	}
	return jobs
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
	// Read one byte past the limit so a valid JSON prefix cannot hide
	// an oversized response, even when the service uses chunked encoding.
	body, err := io.ReadAll(io.LimitReader(resp.Body, openCodeSessionResponseLimit+1))
	if err != nil || len(body) > openCodeSessionResponseLimit {
		return false
	}
	return json.Unmarshal(body, dest) == nil
}
