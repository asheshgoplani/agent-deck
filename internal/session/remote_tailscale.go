package session

import (
	"context"
	"encoding/json"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Tailscale knows locally, without a packet to the peer, whether a tailnet
// host is online. The TUI's link probe asks it first: a remote whose peer
// Tailscale reports offline is not dialed at all (no ssh waits out its
// ConnectTimeout every few seconds), and the moment Tailscale reports it
// online again the probe dials, so polling resumes at once.

// tailscaleStatusTimeout bounds one `tailscale status --json`.
const tailscaleStatusTimeout = 2 * time.Second

// tailscaleMacAppCLI is the CLI inside the Mac App Store / standalone app,
// used when no `tailscale` is on PATH.
const tailscaleMacAppCLI = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"

// TailscalePeers is the online state of each tailnet peer, keyed by every
// name and address the peer answers to (lower case): host name, the first
// label of its MagicDNS name, the full MagicDNS name and each Tailscale IP.
type TailscalePeers map[string]bool

// tailscaleStatusFn runs `tailscale status --json`; tests replace it.
var tailscaleStatusFn = runTailscaleStatus

func runTailscaleStatus(ctx context.Context) ([]byte, error) {
	bin, err := exec.LookPath("tailscale")
	if err != nil {
		if runtime.GOOS != "darwin" {
			return nil, err
		}
		bin = tailscaleMacAppCLI
	}
	ctx, cancel := context.WithTimeout(ctx, tailscaleStatusTimeout)
	defer cancel()
	// #nosec G204 -- fixed binary (PATH lookup or the app's fixed path) and
	// fixed arguments.
	cmd := exec.CommandContext(ctx, bin, "status", "--json")
	return cmd.Output()
}

// LoadTailscalePeers asks the local Tailscale for its peers. It returns nil
// when Tailscale is not installed, not running or answers something else:
// the caller then probes every remote over ssh as before.
func LoadTailscalePeers(ctx context.Context) TailscalePeers {
	out, err := tailscaleStatusFn(ctx)
	if err != nil || len(out) == 0 {
		return nil
	}
	var status struct {
		Peer map[string]struct {
			HostName     string   `json:"HostName"`
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
			Online       bool     `json:"Online"`
		} `json:"Peer"`
	}
	if json.Unmarshal(out, &status) != nil || status.Peer == nil {
		return nil
	}
	peers := TailscalePeers{}
	// Short names (host name, first MagicDNS label) can be shared by two
	// peers; such a name says nothing reliable and is dropped. Full
	// MagicDNS names and addresses are unique on a tailnet.
	short := map[string]int{}
	for _, p := range status.Peer {
		names := map[string]bool{strings.ToLower(strings.TrimSpace(p.HostName)): true}
		if dns := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(p.DNSName)), "."); dns != "" {
			names[strings.SplitN(dns, ".", 2)[0]] = true
			peers[dns] = p.Online
		}
		for _, ip := range p.TailscaleIPs {
			if ip = strings.ToLower(strings.TrimSpace(ip)); ip != "" {
				peers[ip] = p.Online
			}
		}
		for n := range names {
			if n == "" {
				continue
			}
			short[n]++
			peers[n] = p.Online
		}
	}
	for n, count := range short {
		if count > 1 {
			delete(peers, n)
		}
	}
	return peers
}

// Online reports whether the peer an ssh destination names is online, and
// whether Tailscale knows that peer at all. The destination's user and port
// are ignored ("me@pakbox:2222" looks up "pakbox").
func (p TailscalePeers) Online(sshHost string) (online, known bool) {
	if p == nil {
		return false, false
	}
	host := strings.TrimPrefix(strings.TrimSpace(sshHost), "ssh://")
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end > 0 {
			host = host[1:end]
		}
	} else if strings.Count(host, ":") == 1 {
		host = host[:strings.Index(host, ":")]
	}
	online, known = p[strings.ToLower(strings.TrimSuffix(host, "."))]
	return online, known
}
