package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// `update --ensure-timer` with [updates] check_enabled = false under a
// custom XDG_CONFIG_HOME: a timer installed before the timer carried that
// value reads ~/.config/agent-deck/config.toml (updates on by default) and
// keeps installing. The ensure points it at this config.toml, and does
// nothing else.

// xdgRepointHost points HOME and XDG_CONFIG_HOME at fresh temp dirs, writes
// body as the custom config.toml, and installs an active canonical timer
// whose service carries no XDG_CONFIG_HOME.
func xdgRepointHost(t *testing.T, body string) (string, update.TimerConfig, *cannedRunner) {
	t.Helper()
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(xdg, "agent-deck")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	cfg := linuxTestTimerConfig(t)
	cfg.Home = home
	if err := os.MkdirAll(cfg.SystemdUserDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.ServicePath(), cfg.SystemdService(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.TimerPath(), cfg.SystemdTimer(), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.ConfigHome = xdg
	r := &cannedRunner{replies: map[string]cannedReply{
		"systemctl --user is-system-running":                     {out: "running\n"},
		"systemctl --user is-active " + update.SystemdTimerTimer: {out: "active\n"},
		"systemctl --user cat " + update.LegacySystemdTimerTimer: {out: "No files found.\n", err: exitStatus(1)},
	}}
	return xdg, cfg, r
}

func changingCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.Contains(c, " is-active ") || strings.Contains(c, " cat ") || strings.Contains(c, " show ") || strings.HasSuffix(c, " is-system-running") {
			continue
		}
		out = append(out, c)
	}
	return out
}

func TestEnsureTimer_CheckDisabledPointsAStaleTimerAtThisConfig(t *testing.T) {
	xdg, cfg, r := xdgRepointHost(t, "[updates]\ncheck_enabled = false\n")
	stale, err := os.ReadFile(cfg.ServicePath())
	if err != nil {
		t.Fatal(err)
	}
	timerBefore, err := os.ReadFile(cfg.TimerPath())
	if err != nil {
		t.Fatal(err)
	}

	// A dry run says what it would do and changes nothing.
	var out bytes.Buffer
	if code := runTimerCommandOpts(cfg, r, "ensure", timerCommandOptions{DryRun: true, ManageTimer: true}, &out); code != 0 {
		t.Fatalf("dry run: exit %d, output %q", code, out.String())
	}
	if got, _ := os.ReadFile(cfg.ServicePath()); !bytes.Equal(got, stale) || len(changingCalls(r.calls)) != 0 {
		t.Fatalf("dry run changed the host: calls %v", r.calls)
	}
	if !strings.Contains(out.String(), "would repoint the update timer") || !strings.Contains(out.String(), `XDG_CONFIG_HOME=`+xdg) {
		t.Fatalf("dry run output %q; want the rewrite described", out.String())
	}

	out.Reset()
	r.calls = nil
	if code := runTimerCommandOpts(cfg, r, "ensure", timerCommandOptions{JSON: true, ManageTimer: true}, &out); code != 0 {
		t.Fatalf("ensure: exit %d, output %q", code, out.String())
	}
	if !strings.Contains(out.String(), `"action": "repointed"`) || !strings.Contains(out.String(), update.ChecksDisabledReason) {
		t.Fatalf("ensure output %q; want action repointed naming check_enabled", out.String())
	}
	svc, _ := os.ReadFile(cfg.ServicePath())
	if !bytes.Contains(svc, []byte(`Environment="XDG_CONFIG_HOME=`+xdg+`"`)) {
		t.Fatalf("service does not carry %s:\n%s", xdg, svc)
	}
	if got, _ := os.ReadFile(cfg.TimerPath()); !bytes.Equal(got, timerBefore) {
		t.Fatal("the timer unit was rewritten; only the service carries the value")
	}
	if c := changingCalls(r.calls); !slices.Equal(c, []string{"systemctl --user daemon-reload"}) {
		t.Fatalf("calls %v; want only a daemon-reload", c)
	}
	backups, _ := filepath.Glob(cfg.ServicePath() + ".bak-agentdeck-*")
	if len(backups) != 1 {
		t.Fatalf("backups %v; want the old service kept", backups)
	}
	if got, _ := os.ReadFile(backups[0]); !bytes.Equal(got, stale) {
		t.Fatal("the backup is not the old service")
	}

	// Done: the next ensure leaves it alone.
	out.Reset()
	r.calls = nil
	if code := runTimerCommandOpts(cfg, r, "ensure", timerCommandOptions{ManageTimer: true}, &out); code != 0 || len(changingCalls(r.calls)) != 0 {
		t.Fatalf("second ensure: exit %d, calls %v, output %q", code, r.calls, out.String())
	}
}

// Fable F1 through the CLI: updates on here, but the timer reads
// ~/.config/agent-deck/config.toml, which turns them off. The ensure must
// not point the timer at this (updates-on) config.toml.
func TestEnsureTimer_UpdatesOnLeavesATimerReadingAnOffConfig(t *testing.T) {
	_, cfg, r := xdgRepointHost(t, "[updates]\ncheck_enabled = true\n")
	home := cfg.Home
	def := filepath.Join(home, ".config", "agent-deck")
	if err := os.MkdirAll(def, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(def, "config.toml"), []byte("[updates]\ncheck_enabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(cfg.ServicePath())
	var out bytes.Buffer
	if code := runTimerCommandOpts(cfg, r, "ensure", timerCommandOptions{ManageTimer: true}, &out); code != 0 {
		t.Fatalf("ensure: exit %d, output %q", code, out.String())
	}
	if got, _ := os.ReadFile(cfg.ServicePath()); !bytes.Equal(got, before) || len(changingCalls(r.calls)) != 0 {
		t.Fatalf("the timer was pointed away from the off config: calls %v\n%s", r.calls, got)
	}
}
