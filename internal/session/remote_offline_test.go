package session

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// A poll that never reached sshd marks the host unreachable and keeps the
// identity's last success, so the TUI can say "offline since 15:08". A poll
// whose remote command ran long is a timeout, not an offline host.
func TestRecordRemotePoll_UnreachableKeepsLastSeen(t *testing.T) {
	setupSessionXDGPathEnv(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	rc := RemoteConfig{Host: "pakbox"}
	ok := RecordRemotePoll("pakbox", rc, 80*time.Millisecond, nil)
	if ok.Unreachable || ok.LastOKAt.IsZero() {
		t.Fatalf("a good poll must stamp LastOKAt and not be unreachable: %+v", ok)
	}
	dial := fmt.Errorf("ssh command failed: exit status 255: %s", "ssh: connect to host pakbox port 22: Operation timed out")
	down := RecordRemotePoll("pakbox", rc, 5*time.Second, dial)
	if !down.Unreachable || down.LastPollStatus != "timeout" {
		t.Fatalf("a dial timeout must be unreachable: %+v", down)
	}
	if !down.LastOKAt.Equal(ok.LastOKAt) {
		t.Fatalf("a failed poll must keep the last success %v, got %v", ok.LastOKAt, down.LastOKAt)
	}
	if cached := LoadRemotePolls()["pakbox"]; !cached.Unreachable || !cached.LastOKAt.Equal(ok.LastOKAt) {
		t.Fatalf("cache lost the offline state: %+v", cached)
	}
	// Another host behind the same name does not inherit the old last seen.
	moved := RecordRemotePoll("pakbox", RemoteConfig{Host: "elsewhere"}, time.Second, dial)
	if !moved.LastOKAt.IsZero() {
		t.Fatalf("a re-pointed remote must not inherit last seen: %+v", moved)
	}
	slow := RecordRemotePoll("pakbox", rc, 30*time.Second, fmt.Errorf("ssh command failed: %w: ", context.DeadlineExceeded))
	if slow.Unreachable {
		t.Fatalf("a remote command past its deadline is not an offline host: %+v", slow)
	}
}

func TestRemotePollUnreachableClassification(t *testing.T) {
	for msg, want := range map[string]bool{
		"ssh command failed: exit status 255: ssh: connect to host pakbox port 22: Operation timed out":         true,
		"ssh command failed: exit status 1: error connecting to /tmp/tmux-1000/default (Connection refused)":    false,
		"ssh command failed: exit status 1: database: operation timed out":                                      false,
		"ssh command failed: exit status 1: connect to host db port 5432: Connection refused (from the remote)": false,
		"ssh: connect to host pakbox port 22: Operation timed out":                                              true,
		"ssh: connect to host pakbox port 22: Connection timed out":                                             true,
		"ssh: connect to host pakbox port 22: Connection refused":                                               true,
		"ssh: connect to host pakbox port 22: No route to host":                                                 true,
		"ssh: Could not resolve hostname pakbox: nodename nor servname":                                         true,
		"Permission denied (publickey).":                                                                        false,
		"remote command failed: exit status 1":                                                                  false,
	} {
		if got := remotePollUnreachable(errors.New(msg)); got != want {
			t.Errorf("%q: unreachable=%v, want %v", msg, got, want)
		}
	}
	if remotePollUnreachable(nil) || remotePollUnreachable(context.Canceled) {
		t.Fatal("nil and cancel are not unreachable")
	}
}

// The dial bound every agent-deck ssh shares is short, so an offline host
// answers in seconds.
func TestSSHConnectTimeoutIsShort(t *testing.T) {
	opts := sessionSSHConnOpts()
	found := false
	for _, o := range opts {
		if o == "ConnectTimeout=5" {
			found = true
		}
	}
	if !found || SSHConnectTimeoutSeconds > 5 {
		t.Fatalf("ConnectTimeout must be 5s, got %v", opts)
	}
}

func TestTailscalePeersOnline(t *testing.T) {
	old := tailscaleStatusFn
	t.Cleanup(func() { tailscaleStatusFn = old })
	tailscaleStatusFn = func(context.Context) ([]byte, error) {
		return []byte(`{"Peer":{
			"a":{"HostName":"pakbox","DNSName":"pakbox.tail1234.ts.net.","TailscaleIPs":["100.64.0.7"],"Online":false},
			"b":{"HostName":"innobox","DNSName":"innobox.tail1234.ts.net.","TailscaleIPs":["100.64.0.8"],"Online":true}}}`), nil
	}
	peers := LoadTailscalePeers(context.Background())
	for host, want := range map[string][2]bool{
		"pakbox":                 {false, true},
		"me@pakbox:2222":         {false, true},
		"PAKBOX.tail1234.ts.net": {false, true},
		"100.64.0.7":             {false, true},
		"ashesh@innobox":         {true, true},
		"unknownhost":            {false, false},
	} {
		online, known := peers.Online(host)
		if online != want[0] || known != want[1] {
			t.Errorf("%s: online=%v known=%v, want %v", host, online, known, want)
		}
	}
	if _, known := peers.Online("ssh://pakbox"); !known {
		t.Error("ssh:// destination must look up the host")
	}
	// Two peers sharing a short name: the short name is dropped, the full
	// names and addresses stay.
	tailscaleStatusFn = func(context.Context) ([]byte, error) {
		return []byte(`{"Peer":{
			"a":{"HostName":"mac","DNSName":"mac.tail1234.ts.net.","TailscaleIPs":["100.64.0.7"],"Online":false},
			"b":{"HostName":"mac","DNSName":"mac-1.tail1234.ts.net.","TailscaleIPs":["100.64.0.9"],"Online":true}}}`), nil
	}
	peers = LoadTailscalePeers(context.Background())
	if _, known := peers.Online("mac"); known {
		t.Error("an ambiguous short name must be unknown")
	}
	if online, known := peers.Online("mac.tail1234.ts.net"); online || !known {
		t.Error("full name must still resolve")
	}
	tailscaleStatusFn = func(context.Context) ([]byte, error) { return nil, errors.New("not installed") }
	if p := LoadTailscalePeers(context.Background()); p != nil {
		t.Fatalf("no tailscale must mean no peers, got %v", p)
	}
	if _, known := TailscalePeers(nil).Online("pakbox"); known {
		t.Fatal("nil peers know nothing")
	}
}
