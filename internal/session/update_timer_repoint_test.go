package session

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// With [updates] check_enabled = false the automatic heal checks nothing
// and installs nothing, but a timer that reads another config.toml (one
// that does not turn updates off) would go on installing every day. The
// heal points that timer at this config.toml: rewriting a unit is not an
// update check.

// repointRunner answers the systemctl queries for an active timer and
// records every call.
type repointRunner struct{ calls []string }

func (r *repointRunner) Run(argv ...string) (string, error) {
	key := strings.Join(argv, " ")
	r.calls = append(r.calls, key)
	switch {
	case strings.HasSuffix(key, " is-system-running"):
		return "running\n", nil
	case strings.Contains(key, " is-active "+update.SystemdTimerTimer):
		return "active\n", nil
	}
	return "", nil
}

func (r *repointRunner) mutating() []string {
	var out []string
	for _, c := range r.calls {
		if strings.Contains(c, " is-active ") || strings.Contains(c, " cat ") || strings.Contains(c, " show ") || strings.HasSuffix(c, " is-system-running") {
			continue
		}
		out = append(out, c)
	}
	return out
}

// writeConfigIn writes config.toml under configHome/agent-deck.
func writeConfigIn(t *testing.T, configHome, body string) {
	t.Helper()
	dir := filepath.Join(configHome, "agent-deck")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// repointHost sets HOME to a fresh temp dir and XDG_CONFIG_HOME to xdg
// ("" unsets it), installs a canonical systemd timer whose service carries
// carried, and routes the heal's host seam to it.
func repointHost(t *testing.T, xdg, carried string) (string, update.TimerConfig, *repointRunner) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if xdg == "" {
		if err := os.Unsetenv("XDG_CONFIG_HOME"); err != nil {
			t.Fatal(err)
		}
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	cfg := update.TimerConfig{
		GOOS:           "linux",
		Exe:            "/home/me/.local/bin/agent-deck",
		UID:            1000,
		Home:           home,
		LogDir:         filepath.Join(home, "logs"),
		SystemdUserDir: filepath.Join(home, ".config", "systemd", "user"),
		Minute:         11,
		ConfigHome:     xdg,
	}
	old := cfg
	old.ConfigHome = carried
	if err := os.MkdirAll(cfg.SystemdUserDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.ServicePath(), old.SystemdService(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.TimerPath(), old.SystemdTimer(), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &repointRunner{}

	prevSettings, prevSuppressed, prevHost := updateTimerSettings, updateTimerSuppressed, updateTimerHost
	t.Cleanup(func() {
		updateTimerSettings, updateTimerSuppressed, updateTimerHost = prevSettings, prevSuppressed, prevHost
	})
	updateTimerSettings = GetUpdateSettings
	updateTimerSuppressed = func() string { return "" }
	updateTimerHost = func() (update.TimerConfig, update.Runner, error) { return cfg, r, nil }
	return home, cfg, r
}

func readService(t *testing.T, cfg update.TimerConfig) string {
	t.Helper()
	data, err := os.ReadFile(cfg.ServicePath())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAutoEnsureUpdateTimer_CheckDisabledPointsAStaleTimerAtThisConfig(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	_, cfg, r := repointHost(t, xdg, "")
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
	// ~/.config/agent-deck/config.toml does not exist: the stale timer reads
	// the defaults there, and keeps installing.

	res, err := AutoEnsureUpdateTimer(slog.Default())
	if err != nil {
		t.Fatalf("heal: %v", err)
	}
	if res.Action != update.TimerActionRepointed || !strings.Contains(res.Reason, "check_enabled = false") {
		t.Fatalf("res=%+v, want repointed with the off reason", res)
	}
	if got := readService(t, cfg); got != string(cfg.SystemdService()) || !strings.Contains(got, `Environment="XDG_CONFIG_HOME=`+xdg+`"`) {
		t.Fatalf("service now:\n%s\nwant it to carry %s", got, xdg)
	}
	if m := r.mutating(); len(m) != 1 || m[0] != "systemctl --user daemon-reload" {
		t.Fatalf("calls %v; want only a daemon-reload (no install, no enable, no update)", m)
	}

	// It now reads this config.toml: the next heal does nothing at all.
	r.calls = nil
	res, err = AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Action != update.TimerActionSkipped || len(r.mutating()) != 0 {
		t.Fatalf("second heal: res=%+v err=%v calls=%v; want a skip and no changes", res, err, r.calls)
	}
}

func TestAutoEnsureUpdateTimer_CheckDisabledLeavesAnOffTimerAlone(t *testing.T) {
	// The timer reads another config.toml that turns updates off too: it
	// stays as it is (two such configs never rewrite it back and forth).
	other := filepath.Join(t.TempDir(), "other-cfg")
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	_, cfg, r := repointHost(t, xdg, other)
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
	writeConfigIn(t, other, "[updates]\ncheck_enabled = false\n")
	before := readService(t, cfg)
	res, err := AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Action != update.TimerActionSkipped || len(r.mutating()) != 0 || readService(t, cfg) != before {
		t.Fatalf("res=%+v err=%v calls=%v; want a skip and the unit untouched", res, err, r.calls)
	}

	// manage_timer = false: the timer is the owner's, never rewritten.
	writeConfigIn(t, other, "[updates]\ncheck_enabled = true\n")
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\nmanage_timer = false\n")
	ClearUserConfigCache()
	res, err = AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Action != update.TimerActionSkipped || len(r.mutating()) != 0 || readService(t, cfg) != before {
		t.Fatalf("manage_timer = false: res=%+v err=%v calls=%v; want a skip and the unit untouched", res, err, r.calls)
	}
}

// Fable F1, the way back: a run with no custom XDG_CONFIG_HOME whose
// config.toml turns updates off points a timer that reads another
// (updates-on) config.toml back at the default one.
func TestAutoEnsureUpdateTimer_CheckDisabledDefaultRunPointsTheTimerBack(t *testing.T) {
	other := filepath.Join(t.TempDir(), "other-cfg")
	home, cfg, _ := repointHost(t, "", other)
	writeConfigIn(t, filepath.Join(home, ".config"), "[updates]\ncheck_enabled = false\n")
	res, err := AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Action != update.TimerActionRepointed {
		t.Fatalf("res=%+v err=%v; want repointed", res, err)
	}
	if got := readService(t, cfg); strings.Contains(got, "XDG_CONFIG_HOME") {
		t.Fatalf("service still carries XDG_CONFIG_HOME:\n%s", got)
	}
}

// Fable F1: a run with updates on and another XDG_CONFIG_HOME leaves a
// timer that reads a config.toml turning updates off as it is.
func TestAutoEnsureUpdateTimer_UpdatesOnNeverPointsTheTimerAwayFromAnOffConfig(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	home, cfg, r := repointHost(t, xdg, "")
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = true\n")
	writeConfigIn(t, filepath.Join(home, ".config"), "[updates]\ncheck_enabled = false\n")
	before := readService(t, cfg)
	res, err := AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Action != update.TimerActionNone || len(r.mutating()) != 0 || readService(t, cfg) != before {
		t.Fatalf("res=%+v err=%v calls=%v; want the unit untouched", res, err, r.calls)
	}

	// The default config.toml allows updates: the unit gains this run's
	// XDG_CONFIG_HOME (once).
	writeConfigIn(t, filepath.Join(home, ".config"), "[updates]\ncheck_enabled = true\n")
	res, err = AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Action != update.TimerActionRepointed || !strings.Contains(readService(t, cfg), xdg) {
		t.Fatalf("res=%+v err=%v; want repointed", res, err)
	}
}

func TestTimerConfigUpdatesOff(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "cfg")
	if TimerConfigUpdatesOff("", home) || TimerConfigUpdatesOff(xdg, home) {
		t.Fatal("no config.toml anywhere: the defaults allow updates")
	}
	legacy := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "config.toml"), []byte("[updates]\ncheck_enabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !TimerConfigUpdatesOff("", home) || !TimerConfigUpdatesOff(xdg, home) {
		t.Fatal("legacy ~/.agent-deck/config.toml says off and no XDG config.toml exists")
	}
	if !TimerConfigUpdatesOff("relative/cfg", home) {
		t.Fatal("a relative XDG_CONFIG_HOME is ignored, as agentpaths does")
	}
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = true\n")
	if TimerConfigUpdatesOff(xdg, home) {
		t.Fatal("the XDG config.toml wins over the legacy one")
	}
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
	if !TimerConfigUpdatesOff(xdg, home) {
		t.Fatal("check_enabled = false")
	}
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = true\n[ui]\nbroken = = 1\n")
	if !TimerConfigUpdatesOff(xdg, home) {
		t.Fatal("a config.toml that does not parse keeps the timer's gate closed")
	}
}
