package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The disposable harness lab has no access to the profile store. It uses
// the bridge's single routing authority. Never fall through to a real switch.
type channelLabState struct {
	Operation   string `json:"operation,omitempty"`
	DrainFailed bool   `json:"drain_failed,omitempty"`
	Lab         bool   `json:"lab"`
	Profile     string `json:"profile"`
	Owner       string `json:"owner"`
	Worker      string `json:"worker"`
	Epoch       int64  `json:"epoch"`
	Pending     int    `json:"pending"`
	Switching   bool   `json:"switching"`
}

func switchLab(profile, owner, target string) (channelLabState, error) {
	var result channelLabState
	socket := os.Getenv("AGENTDECK_CHANNEL_LAB")
	if profile != "channel-test" || !filepath.IsAbs(socket) || owner == "" || os.Getenv("AGENTDECK_INSTANCE_ID") != "" {
		return result, fmt.Errorf("requires an external operator and disposable channel-test profile")
	}
	valid := func(name string) bool { return name == "agy" || name == "codex" || name == "claude" }
	if target != "status" && !valid(target) {
		return result, fmt.Errorf("unknown lab target")
	}
	dir := filepath.Dir(socket)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return result, fmt.Errorf("invalid channel lab directory")
	}
	info, err := os.Lstat(dir)
	if err != nil || !ownedLabPath(info) || !info.IsDir() || info.Mode().Perm() != 0700 {
		return result, fmt.Errorf("private channel lab directory required")
	}
	info, err = os.Lstat(socket)
	if err != nil || !ownedLabPath(info) || info.Mode()&os.ModeSocket == 0 {
		return result, fmt.Errorf("missing channel lab socket")
	}
	conn, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	// An operator can wait for an in-flight turn, a staged DM and a cold
	// native challenge. Keep status reads short even during verification.
	deadline := 20 * time.Second
	if target != "status" {
		deadline = 6 * time.Minute
	}
	if err = conn.SetDeadline(time.Now().Add(deadline)); err != nil {
		return result, err
	}
	if err = json.NewEncoder(conn).Encode(map[string]string{"profile": profile, "owner": owner, "target": target}); err != nil {
		return result, err
	}
	if err = json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&result); err != nil {
		return result, err
	}
	if !result.Lab || result.Profile != profile || result.Owner != owner || result.Epoch < 1 || !valid(result.Worker) || (target != "status" && (result.Worker != target || result.Switching)) {
		return result, fmt.Errorf("unconfirmed channel lab switch")
	}
	return result, nil
}

func handleChannelLab(profile string, args []string) {
	// Narrow, lab-only grammar. Reject unrelated options, especially flags
	// that request lifecycle changes, transfers or account selection.
	if len(args) > 0 && args[len(args)-1] == "--json" {
		args = args[:len(args)-1]
	}
	var target string
	switch {
	case len(args) == 2 && args[1] == "--status":
		target = "status"
	case len(args) == 3 && args[1] == "--to" && args[2] != "status":
		target = args[2]
	default:
		fmt.Fprintln(os.Stderr, "usage: session switch <full-id> --to claude|agy|codex or --status [--json]")
		exitCLI(1)
		return
	}
	result, err := switchLab(session.GetEffectiveProfile(profile), args[0], target)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitCLI(1)
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(result)
}

func ownedLabPath(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}
