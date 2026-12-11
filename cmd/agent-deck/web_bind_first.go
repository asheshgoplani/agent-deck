package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"syscall"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/ui"
	"github.com/asheshgoplani/agent-deck/internal/web"
)

// WT3-2: the /?token= link is shown only once agent-deck web holds its
// port. A link shown before the bind would, when another local process
// already listens on that port, hand the reusable owner token to that
// process the moment the owner opens it. So the server binds first; when
// that fails nothing shows the link, and the error names the address.

// webBindFailureMessage says why the server could not bind addr. It never
// holds the token: only the address and the bind error.
func webBindFailureMessage(addr string, err error) string {
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Sprintf("web server: cannot listen on %s: the port is in use by another process (stop it or pick another port with --listen)", addr)
	}
	return fmt.Sprintf("web server: cannot listen on %s: %v", addr, err)
}

// listenWebServer binds server's address before anything shows the link.
// On failure it logs and prints the message to stderr and returns it as
// the error.
func listenWebServer(server *web.Server, stderr io.Writer) error {
	err := server.Listen()
	if err == nil {
		return nil
	}
	bindErr := &webBindError{msg: webBindFailureMessage(server.Addr(), err), err: err}
	logging.ForComponent(logging.CompWeb).Error("web_server_error", slog.String("error", bindErr.msg))
	_, _ = fmt.Fprintf(stderr, "Error: %s\n", bindErr.msg)
	return bindErr
}

// webBindError is a failed bind: msg is webBindFailureMessage, err the bind
// error it wraps.
type webBindError struct {
	msg string
	err error
}

func (e *webBindError) Error() string { return e.msg }
func (e *webBindError) Unwrap() error { return e.err }

// webBindFailureTUINotice is the TUI footer row shown instead of the link
// when the bind failed.
func webBindFailureTUINotice(addr string, err error) ui.WebAccessNotice {
	short := "Web: cannot listen on " + addr + ", the web UI is off"
	if errors.Is(err, syscall.EADDRINUSE) {
		short = "Web: " + addr + " is in use by another process, the web UI is off"
	}
	return ui.WebAccessNotice{Text: "Web server" + strings.TrimPrefix(err.Error(), "web server"), Short: short, Warning: true}
}

// webShownAddr is the host:port the startup line and the TUI notice name
// (WT4-1): the address the server really bound, never the host the user
// typed. --listen localhost:P binds only 127.0.0.1:P (net.Listen picks one
// address), so a link saying localhost would let a browser that tries
// [::1] first send the owner token to whatever process holds [::1]:P. An
// IPv6 address is bracketed. A wildcard bind (0.0.0.0 or ::, only allowed
// on a non-loopback --listen, which never gets a generated token) keeps
// the configured address, as before: a wildcard is not an address to
// open, and the operator chose what to type.
// The Host allowlist admits this exact bound IP and port (WT5-1), so
// the plain address printed for --listen <hostname> --token answers.
func webShownAddr(configured string, bound net.Addr) string {
	tcp, ok := bound.(*net.TCPAddr)
	if !ok || tcp == nil || tcp.IP == nil || tcp.IP.IsUnspecified() {
		return configured
	}
	host := tcp.IP.String()
	if tcp.Zone != "" {
		// A link-local zone in a URL is escaped as %25 (RFC 6874).
		host += "%25" + tcp.Zone
	}
	return net.JoinHostPort(host, strconv.Itoa(tcp.Port))
}
