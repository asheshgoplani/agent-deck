package session

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// openCodeAPIPollTimeout bounds one status poll of the local OpenCode 2
// service. A miss falls through to the event stream and the pane.
const openCodeAPIPollTimeout = 800 * time.Millisecond

// openCodeLocalService finds the OpenCode 2 service for a status poll. Tests
// replace it. The default reads the service registration file.
var openCodeLocalService = readOpenCodeLocalService

var openCodeAPIPollClient = &http.Client{Timeout: openCodeAPIPollTimeout}

// openCodeAPISessionRunning reports whether the OpenCode 2 API says sessionID
// is working. A session is running when it is in GET /api/session/active, or
// GET /api/experimental/job lists a running job for it (a background shell
// included). ok is false when the service cannot be asked, so the caller
// keeps the event stream and the pane.
func openCodeAPISessionRunning(sessionID string) (running, ok bool) {
	if sessionID == "" {
		return false, false
	}
	svc, found := openCodeLocalService()
	if !found || svc.URL == "" {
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

func readOpenCodeLocalService() (openCodeService, bool) {
	raw := readOpenCodeServiceRegistration()
	if raw.URL == "" {
		return openCodeService{}, false
	}
	dial, ok := openCodeDialURL(raw.URL)
	if !ok {
		return openCodeService{}, false
	}
	return openCodeService{URL: dial, Password: raw.Password}, true
}

// openCodeServiceRegistration is the URL and password from service.json.
type openCodeServiceRegistration struct {
	URL      string
	Password string
}

func readOpenCodeServiceRegistration() openCodeServiceRegistration {
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return openCodeServiceRegistration{}
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	data, err := os.ReadFile(filepath.Join(stateHome, "opencode", "service.json"))
	if err != nil {
		return openCodeServiceRegistration{}
	}
	var reg struct {
		URL      string `json:"url"`
		Password string `json:"password"`
	}
	if json.Unmarshal(data, &reg) != nil {
		return openCodeServiceRegistration{}
	}
	return openCodeServiceRegistration{URL: strings.TrimRight(strings.TrimSpace(reg.URL), "/"), Password: reg.Password}
}

func openCodeDialURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	host := u.Hostname()
	dialHost := host
	if host == "0.0.0.0" || host == "::" {
		dialHost = "127.0.0.1"
	}
	if ip := net.ParseIP(dialHost); dialHost != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", false
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort(dialHost, port)
	} else {
		u.Host = dialHost
	}
	return strings.TrimRight(u.String(), "/"), true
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
