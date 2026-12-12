package web

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// WT5-1: with --listen <hostname>:P --token ..., the startup line names the
// address the server really bound (webShownAddr), not the typed hostname.
// The Host allowlist must accept that exact bound IP literal on that port,
// or the printed address answers 421. It must not accept anything wider:
// another IP literal, another hostname or another port stays 421.

const boundIPTestToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

// listenAsResolvedHostname starts srv as if --listen boundIPTestHostname:P
// resolved to ip: the test binds ip:0 itself and hands that listener to the
// server the way Listen does (net.Listen of a hostname returns the listener
// on the one address the name resolved to). The test sandbox has no hosts
// entry it can write, so this stands in for a hosts line "ip name".
func listenAsResolvedHostname(t *testing.T, ip, hostname string) (*Server, string) {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skipf("cannot bind the loopback address %s: %v", ip, err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	srv := NewServer(Config{ListenAddr: net.JoinHostPort(hostname, port), Token: boundIPTestToken})
	if err := srv.checkBindSecurity(); err != nil {
		_ = ln.Close()
		t.Fatalf("bind check for %s: %v", srv.cfg.ListenAddr, err)
	}
	srv.listenerMu.Lock()
	srv.listener = ln
	srv.boundAddr = ln.Addr()
	srv.listenerMu.Unlock()

	listening := make(chan struct{}, 1)
	srv.SetOnListening(func() { listening <- struct{}{} })
	done := make(chan error, 1)
	go func() { done <- srv.Start() }()
	select {
	case <-listening:
	case err := <-done:
		t.Fatalf("Start returned before serving: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not start serving within 10s")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Start did not return after Shutdown")
		}
	})
	return srv, port
}

// getWithHost sends GET /healthz with the Bearer token to the real socket
// at dialAddr, with the HTTP Host header set to host. It returns the status
// and whether the reply carries the authorized-only fields.
func getWithHost(t *testing.T, dialAddr, host string) (int, bool) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+dialAddr+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Authorization", "Bearer "+boundIPTestToken)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET with Host %s: %v", host, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var reply map[string]any
	_ = json.Unmarshal(body, &reply)
	_, authorized := reply["version"]
	return resp.StatusCode, authorized
}

func TestHostAllowlistAcceptsBoundIPOfHostnameListen(t *testing.T) {
	const hostname = "deck-owner-host.test"
	const boundIP = "127.0.0.2" // loopback, but not one of the always-allowed forms
	srv, port := listenAsResolvedHostname(t, boundIP, hostname)
	dial := srv.BoundAddr().String()
	p, _ := strconv.Atoi(port)
	otherPort := strconv.Itoa(p%65535 + 1)

	for _, tc := range []struct {
		name, host string
		want       int
	}{
		{"typed hostname", hostname + ":" + port, http.StatusOK},
		{"bound IP (the printed address)", boundIP + ":" + port, http.StatusOK},
		{"another loopback IP literal", "127.0.0.3:" + port, http.StatusMisdirectedRequest},
		{"another IP literal", "192.0.2.7:" + port, http.StatusMisdirectedRequest},
		{"another hostname", "other-host.test:" + port, http.StatusMisdirectedRequest},
		{"bound IP on another port", boundIP + ":" + otherPort, http.StatusMisdirectedRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, authorized := getWithHost(t, dial, tc.host)
			if code != tc.want {
				t.Fatalf("Host %s: got %d, want %d", tc.host, code, tc.want)
			}
			if tc.want == http.StatusOK && !authorized {
				t.Fatalf("Host %s: 200 without the authorized fields, the Bearer token was not accepted", tc.host)
			}
		})
	}
}

// A wildcard bind gains nothing from the bound address: the unspecified
// IP is never an allowed Host.
func TestHostAllowlistWildcardBindAddsNoBoundIP(t *testing.T) {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Skipf("cannot bind 0.0.0.0: %v", err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()
	srv := NewServer(Config{ListenAddr: "0.0.0.0:" + port, Token: boundIPTestToken})
	if err := srv.Listen(); err != nil {
		t.Skipf("cannot bind 0.0.0.0:%s: %v", port, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	for _, host := range []string{"[::]:" + port, "0.0.0.1:" + port} {
		req, _ := http.NewRequest(http.MethodGet, "/healthz", nil)
		req.Host = host
		w := &statusRecorder{header: http.Header{}}
		srv.Handler().ServeHTTP(w, req)
		if w.code != http.StatusMisdirectedRequest {
			t.Errorf("wildcard bind: Host %s got %d, want 421", host, w.code)
		}
	}
}

type statusRecorder struct {
	header http.Header
	code   int
}

func (r *statusRecorder) Header() http.Header { return r.header }
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return len(b), nil
}
func (r *statusRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
