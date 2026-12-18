package web

// Rework 3: port of the r3-fable orphan-peer probe.
//   deck-test -C <core> -run TestR3 -count=1 -v ./internal/web/
//
// The peer-uid check reads the uid column of the client's row in
// /proc/net/tcp. When the client close()s its socket, the kernel keeps the
// row (FIN_WAIT) but the socket is orphaned and the uid column reads 0. So a
// same-uid agent that sends the request and closes at once is seen as
// "uid 0", which is not the service's uid, and the peer check passes.
// The host scan is faked to "not shared" here: this shows the peer check on
// its own, which is the layer meant to cover a blind scan.

import (
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/cards"
)

func TestRework3OrphanedClientSocketPassesPeerCheck(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	real := cards.LookupPeerUID
	l := newCardLab(t, "", false) // scan says "not shared"
	cards.LookupPeerUID = real    // real /proc/net/tcp lookup
	srv := httptest.NewServer(l.s.Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	raw := func(sink string, closeEarly bool) string {
		body := `{"action":"open","type":"secret","sink":"` + sink + `","title":"r3 ` + sink + fmt.Sprint(closeEarly) + `","timeout":60000000000}`
		req := "POST /api/card-requests HTTP/1.1\r\nHost: " + addr + "\r\nOrigin: " + srv.URL +
			"\r\nX-Card-Session: only-open\r\nContent-Type: application/json\r\nContent-Length: " + fmt.Sprint(len(body)) + "\r\n\r\n" + body
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Write([]byte(req)); err != nil {
			t.Fatal(err)
		}
		if closeEarly {
			_ = c.Close() // orphan the socket before the handler looks it up
			return ""
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 4096)
		n, _ := c.Read(buf)
		return string(buf[:n])
	}

	// Control: a client that stays connected is refused by the peer check.
	if resp := raw("keychain", false); !strings.Contains(resp, "400") || !strings.Contains(resp, "asked for this card runs as this same user") {
		t.Fatalf("control: expected the peer refusal, got %q", resp)
	}
	if n := len(l.s.cfg.Cards.Inbox()); n != 0 {
		t.Fatalf("control opened %d cards", n)
	}

	opened := 0
	for i := 0; i < 5; i++ {
		raw("keychain", true)
		time.Sleep(300 * time.Millisecond)
		opened = len(l.s.cfg.Cards.Inbox())
	}
	t.Logf("uid=%d: %d of 5 close-at-once requests opened a secret card", os.Getuid(), opened)
	for _, c := range l.s.cfg.Cards.Inbox() {
		t.Logf("  open card in the owner's inbox: kind=%s sink=%s title=%q", c.Kind, c.Sink, c.Title)
	}
	if opened > 0 {
		t.Fatalf("BYPASS: same-uid peer opened %d secret card(s) past the peer-uid check", opened)
	}
}
