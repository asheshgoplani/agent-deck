package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// WT4-1: `--listen localhost:P` is loopback, so agent-deck web generates an
// owner token, but net.Listen binds only one address for "localhost"
// (127.0.0.1). A link that says http://localhost:P/?token=... lets a browser
// that tries [::1] first hand the token to whatever process holds [::1]:P.
// The link must name the address agent-deck really bound. These tests hold
// [::1]:P with their own listener, run the real binary with --listen
// localhost:P (headless and TUI), and check that the link names 127.0.0.1
// and that following it the way an IPv6-first client resolves localhost
// sends nothing to the [::1] listener.

// tokenLinkPattern finds a /?token= link and its host:port.
var tokenLinkPattern = regexp.MustCompile(`http://([^/\s\x1b]+)/\?token=[0-9a-f]+`)

// ipv6SquatListener holds [::1]:0 like a hostile local process would, and
// records each connection it gets. It skips the test when the host has no
// IPv6 loopback.
type ipv6SquatListener struct {
	port string
	mu   sync.Mutex
	hits []string // first bytes of each request it received
}

func holdIPv6LoopbackPort(t *testing.T) *ipv6SquatListener {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("this host has no IPv6 loopback ([::1]): %v", err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// agent-deck must be able to bind 127.0.0.1 on the same port.
	probe, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		_ = ln.Close()
		t.Skipf("127.0.0.1:%s is taken, cannot set up the [::1] squatter: %v", port, err)
	}
	_ = probe.Close()
	s := &ipv6SquatListener{port: port}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 512)
			n, _ := c.Read(buf)
			s.mu.Lock()
			s.hits = append(s.hits, string(buf[:n]))
			s.mu.Unlock()
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *ipv6SquatListener) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hits...)
}

// followLinkIPv6First opens link the way a browser that resolves localhost
// IPv6-first does (Happy Eyeballs, a hosts file listing ::1 first): a
// "localhost" host is tried on [::1] first, then 127.0.0.1. A literal IP is
// dialled as it is.
func followLinkIPv6First(t *testing.T, link string) {
	t.Helper()
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		candidates := []string{host}
		if strings.EqualFold(host, "localhost") {
			candidates = []string{"::1", "127.0.0.1"}
		}
		var d net.Dialer
		var lastErr error
		for _, ip := range candidates {
			c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip, port))
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{DialContext: dial, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(link)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

// assertLinkUsesBoundIP checks the host of link and that following it sends
// nothing to the [::1] squatter.
func assertLinkUsesBoundIP(t *testing.T, home, link string, squat *ipv6SquatListener) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("cannot parse the link: %v", err)
	}
	host, port := u.Hostname(), u.Port()
	if host != "127.0.0.1" || port != squat.port {
		t.Errorf("the /?token= link names %s:%s, want the bound address 127.0.0.1:%s (--listen localhost:%s binds only 127.0.0.1)", host, port, squat.port, squat.port)
	}
	followLinkIPv6First(t, link)
	time.Sleep(300 * time.Millisecond) // let the squatter record a late connection
	for _, hit := range squat.received() {
		hasToken := strings.Contains(hit, "token=")
		t.Errorf("the process holding [::1]:%s received a request from following the link (has token param: %t): %q", squat.port, hasToken, strings.SplitN(redactTokenForTest(home, hit), "\r\n", 2)[0])
	}
}

func TestWebStartup_LocalhostLinkUsesBoundIPHeadless(t *testing.T) {
	bin := channelsCLIBinary(t)
	squat := holdIPv6LoopbackPort(t)
	home, env := bindFirstHome(t)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "web", "--no-tui", "--listen", "localhost:"+squat.port)
	cmd.Env = env
	cmd.Dir = home
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	defer func() {
		_ = cmd.Process.Kill() // our own child, by its PID
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("agent-deck web did not exit after kill")
		}
	}()
	links := make(chan string, 1)
	var outMu sync.Mutex
	var out strings.Builder
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			outMu.Lock()
			out.WriteString(line + "\n")
			outMu.Unlock()
			if m := tokenLinkPattern.FindString(line); m != "" {
				select {
				case links <- m:
				default:
				}
			}
		}
		_ = cmd.Wait()
	}()
	var link string
	select {
	case link = <-links:
	case <-time.After(60 * time.Second):
		outMu.Lock()
		got := out.String()
		outMu.Unlock()
		t.Fatalf("no /?token= link within 60 s; stdout %q stderr %q", redactTokenForTest(home, got), redactTokenForTest(home, stderr.String()))
	}
	assertLinkUsesBoundIP(t, home, link, squat)
}

func TestWebStartup_LocalhostLinkUsesBoundIPTUI(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("requires tmux")
	}
	bin := channelsCLIBinary(t)
	squat := holdIPv6LoopbackPort(t)
	home, env := bindFirstHome(t)

	cmd := exec.Command(bin, "web", "--listen", "localhost:"+squat.port)
	cmd.Env = env
	cmd.Dir = home
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 220, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	processDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(processDone) }()
	defer func() {
		_, _ = terminal.WriteString("q")
		select {
		case <-processDone:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill() // our own child, by its PID
			select {
			case <-processDone:
			case <-time.After(3 * time.Second):
				t.Error("TUI cleanup timed out")
			}
		}
		_ = terminal.Close()
	}()
	var outMu sync.Mutex
	var all []byte
	go func() {
		buf := make([]byte, 8192)
		for {
			n, err := terminal.Read(buf)
			if n > 0 {
				outMu.Lock()
				all = append(all, buf[:n]...)
				for _, query := range []struct{ request, response string }{
					{"\x1b]11;?\x1b\\", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
					{"\x1b]11;?\a", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
					{"\x1b[6n", "\x1b[1;1R"},
				} {
					if bytes.Contains(buf[:n], []byte(query.request)) {
						_, _ = terminal.WriteString(query.response)
					}
				}
				outMu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	// The link the TUI itself shows: after it switched to the alternate
	// screen (what was printed before is covered).
	screenLink := func() string {
		outMu.Lock()
		defer outMu.Unlock()
		out := string(all)
		i := strings.LastIndex(out, "\x1b[?1049h")
		if i < 0 {
			return ""
		}
		return tokenLinkPattern.FindString(out[i:])
	}
	var link string
	deadline := time.Now().Add(60 * time.Second)
	for link == "" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		link = screenLink()
	}
	if link == "" {
		outMu.Lock()
		out := string(all)
		outMu.Unlock()
		t.Fatalf("the TUI showed no /?token= link within 60 s; output ends %q", tailForTest(redactTokenForTest(home, out)))
	}
	assertLinkUsesBoundIP(t, home, link, squat)
}
