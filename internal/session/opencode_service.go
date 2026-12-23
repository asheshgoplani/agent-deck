package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// OpenCodeSSETarget returns the event stream that feeds this instance's
// status, or false when status stays on tmux content sniffing.
//
//   - 1.x launched with --port: the TUI's own server, as before (issue #1614).
//   - 2.x with a bound session id: the shared background service, filtered to
//     that session and the sub-agent sessions under it (issue #2511).
//
// The 2.x check is the memoised version probe the launch already used; the
// service itself is looked up later, inside the stream goroutine.
func (i *Instance) OpenCodeSSETarget() (SSETarget, bool) {
	// Both endpoints are local to this process. A target-host session must
	// retain terminal status rather than observe an unrelated local service.
	if i.Tool != "opencode" || i.IsSSH() || i.IsSandboxed() {
		return SSETarget{}, false
	}
	if port := i.GetOpenCodePort(); port > 0 {
		return SSETarget{InstanceID: i.ID, Port: port}, true
	}
	i.mu.RLock()
	sessionID := i.OpenCodeSessionID
	i.mu.RUnlock()
	if sessionID == "" {
		return SSETarget{}, false
	}
	if config, err := LoadUserConfig(); err == nil && config != nil && config.OpenCode.DisableSSEStatus {
		return SSETarget{}, false
	}
	if !i.openCodeRejectsV1LaunchFlags() {
		return SSETarget{}, false
	}
	return SSETarget{InstanceID: i.ID, sessionID: sessionID, service: i.resolveOpenCodeService, parentOf: i.openCodeSessionParent}, true
}

// resolveOpenCodeService asks the session's OpenCode binary where its
// background service listens (`opencode service status` prints the URL) and
// reads the service password from the registration file the service writes
// for its own clients. The password is used only when that file describes the
// same URL, and only for an address of this machine.
func (i *Instance) resolveOpenCodeService() (openCodeService, error) {
	binary, ok := i.openCodeLaunchBinary()
	if !ok {
		return openCodeService{}, errors.New("opencode binary not found")
	}
	return resolveOpenCodeServiceForBinary(binary)
}

func resolveOpenCodeServiceForBinary(binary string) (openCodeService, error) {
	out, err := runModelProbeCommand(binary, "service", "status")
	if err != nil {
		return openCodeService{}, err
	}
	reported, dialURL, err := parseOpenCodeServiceURL(string(out))
	if err != nil {
		return openCodeService{}, err
	}
	// The registration holds the URL as reported, not the one we dial.
	return openCodeService{URL: dialURL, Password: openCodeServicePassword(reported)}, nil
}

// parseOpenCodeServiceURL takes the first line of `opencode service status`
// and accepts it only as an http(s) URL on this machine. It returns the URL as
// reported and the URL to connect to. They differ when the service reports the
// address it is bound to: a wildcard (0.0.0.0, ::) is dialed over loopback, and
// OpenCode prints IPv6 hosts without brackets.
func parseOpenCodeServiceURL(out string) (reported, dialURL string, err error) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	reported = strings.TrimRight(strings.TrimSpace(line), "/")
	u, err := url.Parse(bracketIPv6Host(reported))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", fmt.Errorf("opencode service status: not a service URL: %q", reported)
	}
	host, ok := localDialHost(u.Hostname())
	if !ok {
		return "", "", fmt.Errorf("opencode service status: refusing service on another machine %q", u.Hostname())
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	return reported, u.String(), nil
}

// bracketIPv6Host rewrites http://:::4096 to http://[::]:4096, which url.Parse
// needs. Any other input is returned unchanged.
func bracketIPv6Host(raw string) string {
	scheme, hostPort, ok := strings.Cut(raw, "://")
	colon := strings.LastIndex(hostPort, ":")
	if !ok || colon < 0 {
		return raw
	}
	host, port := hostPort[:colon], hostPort[colon+1:]
	if !strings.Contains(host, ":") || net.ParseIP(host) == nil {
		return raw
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// localDialHost returns the host to connect to for a service bound to host,
// or false when host is not an address of this machine. Names other than
// localhost are refused: what they resolve to can change between this check
// and the connection that carries the password.
func localDialHost(host string) (string, bool) {
	if host == "localhost" {
		return host, true
	}
	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return "", false
	case ip.Equal(net.IPv4zero):
		return "127.0.0.1", true
	case ip.Equal(net.IPv6unspecified):
		return "::1", true
	}
	return host, isLocalOpenCodeIP(ip)
}

func isLocalOpenCodeIP(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(addrs, func(addr net.Addr) bool {
		ipNet, ok := addr.(*net.IPNet)
		return ok && ipNet.IP.Equal(ip)
	})
}

// Check the resolved IP just before each connect. A service URL can outlive
// the interface it was discovered on, especially during SSE reconciliation.
func openCodeDialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !isLocalOpenCodeIP(ip) {
		return fmt.Errorf("refusing non-local OpenCode address %q", host)
	}
	return nil
}

// Polls, streams and snapshots must never send service credentials through
// an environment proxy or follow a redirect, even to another local port.
func newOpenCodeServiceClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second, Control: openCodeDialControl}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:     dialer.DialContext,
			IdleConnTimeout: 90 * time.Second,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// openCodeServicePassword reads $XDG_STATE_HOME/opencode/service.json
// (default ~/.local/state), the 0600 registration file OpenCode 2.x writes
// for the running service. Empty when absent or for a different URL.
func openCodeServicePassword(serviceURL string) string {
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		stateHome = filepath.Join(home, ".local", "state")
	}
	data, err := os.ReadFile(filepath.Join(stateHome, "opencode", "service.json"))
	if err != nil {
		return ""
	}
	var reg struct {
		URL      string `json:"url"`
		Password string `json:"password"`
	}
	if json.Unmarshal(data, &reg) != nil || strings.TrimRight(reg.URL, "/") != serviceURL {
		return ""
	}
	return reg.Password
}

// openCodeSessionParent asks the shared service which session spawned
// sessionID (`opencode api session.get`, data.parentID). A root session has
// none. The id comes off the event stream, so it is checked shell-safe first.
func (i *Instance) openCodeSessionParent(ctx context.Context, sessionID string) (string, error) {
	sessionID, err := normalizeToolSessionID(FieldOpenCodeSessionID, sessionID)
	if err != nil {
		return "", err
	}
	if sessionID == "" {
		return "", errors.New("empty opencode session id")
	}
	binary, ok := i.openCodeLaunchBinary()
	if !ok {
		return "", errors.New("opencode binary not found")
	}
	output, err := runOpenCodeServiceCallContext(ctx, binary, i.ProjectPath, "session.get", sessionID, "")
	if err != nil {
		return "", err
	}
	var reply struct {
		Data openCodeHTTPSessionMetadata `json:"data"`
	}
	if err := json.Unmarshal(output, &reply); err != nil {
		return "", fmt.Errorf("opencode session.get: unexpected reply: %w", err)
	}
	if reply.Data.ID != sessionID {
		return "", fmt.Errorf("opencode session.get: reply is for %q, not %q", reply.Data.ID, sessionID)
	}
	return reply.Data.ParentID, nil
}
