package cards

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Rework 2: the uid of the asking loopback peer, read from /proc/net/tcp
// and /proc/net/tcp6, is an exact shared-uid signal.

func TestRework2PeerUIDFromProcNet(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "net"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Client 127.0.0.1:40000 -> server 127.0.0.1:8421, uid 1000; the
	// server side of the same connection (uid 2000) must not match.
	tcp := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 0100007F:20E5 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  2000        0 1 1 0000000000000000 20 4 30 10 -1\n" +
		"   1: 0100007F:9C40 0100007F:20E5 01 00000000:00000000 00:00000000 00000000  1000        0 2 1 0000000000000000 20 4 30 10 -1\n"
	// Client [::1]:40001 -> server [::1]:8421, uid 1001.
	tcp6 := "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000000000000000000001000000:9C41 00000000000000000000000001000000:20E5 01 00000000:00000000 00:00000000 00000000  1001        0 3 1 0000000000000000 20 4 30 10 -1\n"
	if runtime.GOARCH == "s390x" || runtime.GOARCH == "ppc64" {
		t.Skip("fixture is little-endian")
	}
	if err := os.WriteFile(filepath.Join(dir, "net", "tcp"), []byte(tcp), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "net", "tcp6"), []byte(tcp6), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		remote, local string
		uid           int
		ok            bool
	}{
		{"127.0.0.1:40000", "127.0.0.1:8421", 1000, true},
		{"[::1]:40001", "[::1]:8421", 1001, true},
		{"127.0.0.1:40002", "127.0.0.1:8421", 0, false},
		{"bad", "127.0.0.1:8421", 0, false},
	} {
		uid, err := peerUIDFrom(dir, c.remote, c.local)
		if (err == nil) != c.ok || (c.ok && uid != c.uid) {
			t.Errorf("peer %s -> %s: uid %d err %v, want %d ok=%v", c.remote, c.local, uid, err, c.uid, c.ok)
		}
	}
}

func TestRework2PeerUIDLiveLoopback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	client, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	uid, err := LookupPeerUID(server.RemoteAddr().String(), server.LocalAddr().String())
	if err != nil || uid != os.Getuid() {
		t.Fatalf("live loopback peer uid = %d, %v; want %d", uid, err, os.Getuid())
	}
}

func TestRework2SecretRefusedForSameUIDPeer(t *testing.T) {
	caller := Caller{Remote: "127.0.0.1:40000", Local: "127.0.0.1:8421"}
	secret := Request{Action: "open", Type: "secret", Sink: "keychain", Title: "x", Timeout: time.Minute}
	approve := Request{Action: "open", Type: "approve", Title: "x", Timeout: time.Minute}
	for _, c := range []struct {
		name   string
		uid    int
		err    error
		refuse bool
	}{
		{"same uid", os.Getuid(), nil, true},
		{"lookup failed", 0, errors.New("not found"), true},
		{"other uid", os.Getuid() + 1, nil, false},
	} {
		d, _ := testDesk(t)
		d.peerUID = func(remote, local string) (int, error) {
			if remote != caller.Remote || local != caller.Local {
				t.Fatalf("lookup got %s %s", remote, local)
			}
			return c.uid, c.err
		}
		_, err := d.DoFrom(caller, "alice-token", secret)
		var shared *SharedUIDError
		if c.refuse != errors.As(err, &shared) {
			t.Fatalf("%s: secret open err = %v, refuse = %v", c.name, err, c.refuse)
		}
		if c.refuse && !strings.Contains(err.Error(), "asked") {
			t.Fatalf("%s: reason does not name the asking process: %v", c.name, err)
		}
		if _, err := d.DoFrom(caller, "alice-token", approve); err != nil {
			t.Fatalf("%s: approve refused: %v", c.name, err)
		}
	}
	// The owner's opt-out also covers the peer check.
	d, _ := testDeskConfig(t, OptOutKey+" = true\n", "")
	d.peerUID = func(string, string) (int, error) { return os.Getuid(), nil }
	if _, err := d.DoFrom(caller, "alice-token", secret); err != nil {
		t.Fatalf("opt-out ignored: %v", err)
	}
}

// A bad Bitwarden session file is reported at start, before any secret is typed.
func TestRework2StartupChecksSessionFile(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bw-session")
	if err := os.WriteFile(bad, []byte("value"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bad, 0o644); err != nil {
		t.Fatal(err)
	}
	d, _ := testDeskConfig(t, "bitwarden_session_file = "+strconvQuote(bad)+"\n", "")
	if notes := strings.Join(d.StartupNotes(), "\n"); !strings.Contains(notes, "bitwarden_session_file") {
		t.Fatalf("bad session file not reported at start: %s", notes)
	}
	good, _ := testDeskConfig(t, "bitwarden_session_file = "+strconvQuote(sessionFile(t, "fixture"))+"\n", "")
	if notes := strings.Join(good.StartupNotes(), "\n"); strings.Contains(notes, "bitwarden_session_file") {
		t.Fatalf("good session file reported: %s", notes)
	}
}

// Rework 3: a row whose socket has no owner (the client closed it: inode 0,
// uid 0) is UNKNOWN, never "a different user".
func TestRework3PeerUIDOrphanRowIsUnknown(t *testing.T) {
	if runtime.GOARCH == "s390x" || runtime.GOARCH == "ppc64" {
		t.Skip("fixture is little-endian")
	}
	hdr := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	row := func(sl, local, rem string, uid, inode int) string {
		return fmt.Sprintf("   %s: %s %s 01 00000000:00000000 00:00000000 00000000  %d        0 %d 1 0000000000000000 20 4 30 10 -1\n", sl, local, rem, uid, inode)
	}
	cases := []struct {
		name, tcp string
		uid       int
		ok        bool
	}{
		{"owned row", row("0", "0100007F:9C40", "0100007F:20E5", 1000, 5), 1000, true},
		{"orphan inode 0 uid 0", row("0", "0100007F:9C40", "0100007F:20E5", 0, 0), 0, false},
		{"orphan inode 0 uid 1000", row("0", "0100007F:9C40", "0100007F:20E5", 1000, 0), 0, false},
		{"uid 0 with an inode", row("0", "0100007F:9C40", "0100007F:20E5", 0, 7), 0, false},
		{"no row", "", 0, false},
	}
	for _, c := range cases {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "net"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "net", "tcp"), []byte(hdr+c.tcp), 0o600); err != nil {
			t.Fatal(err)
		}
		uid, err := peerUIDFrom(dir, "127.0.0.1:40000", "127.0.0.1:8421")
		if (err == nil) != c.ok || (c.ok && uid != c.uid) {
			t.Errorf("%s: uid %d err %v, want uid %d ok=%v", c.name, uid, err, c.uid, c.ok)
		}
	}
}
