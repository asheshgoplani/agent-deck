package session

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/unitenv"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// With [updates] check_enabled = false under a custom XDG_CONFIG_HOME, a
// notify daemon, conductor heartbeat or standing-orders unit (or plist)
// written by an older version passes no XDG_CONFIG_HOME, so it reads the
// default config.toml and the notify daemon keeps checking and installing.
// The same off-mode heal that points the update timer here points every
// such installed service here too: only files that exist, each kept as a
// backup, nothing installed.

// serviceRunner answers systemctl and launchctl queries and records every
// call. active lists the units is-active reports active; loaded the
// launchd labels `launchctl print` finds.
type serviceRunner struct {
	calls       []string
	active      map[string]bool
	loaded      map[string]bool
	managerName string
}

func (r *serviceRunner) Run(argv ...string) (string, error) {
	key := strings.Join(argv, " ")
	r.calls = append(r.calls, key)
	switch {
	case strings.HasSuffix(key, " is-system-running"):
		return "running\n", nil
	case strings.HasPrefix(key, "systemctl --user is-active "):
		if r.active[strings.TrimPrefix(key, "systemctl --user is-active ")] {
			return "active\n", nil
		}
		return "inactive\n", exitStatus3{}
	case key == "launchctl managername":
		return r.managerName + "\n", nil
	case strings.HasPrefix(key, "launchctl print gui/501/"):
		if r.loaded[strings.TrimPrefix(key, "launchctl print gui/501/")] {
			return "state = running\n", nil
		}
		return "Could not find service\n", exitStatus3{}
	}
	return "", nil
}

type exitStatus3 struct{}

func (exitStatus3) Error() string { return "exit status 3" }

func (r *serviceRunner) mutating() []string {
	var out []string
	for _, c := range r.calls {
		if strings.Contains(c, " is-active ") || strings.Contains(c, " cat ") || strings.Contains(c, " show ") ||
			strings.HasSuffix(c, " is-system-running") || strings.HasPrefix(c, "launchctl print") || c == "launchctl managername" {
			continue
		}
		out = append(out, c)
	}
	return out
}

// fillServiceTemplate renders a generator template as an older version
// wrote it (configEnv "") or as this version does (configEnv the
// XDG_CONFIG_HOME line or entry).
func fillServiceTemplate(tpl, home, configEnv string) string {
	return strings.NewReplacer(
		"__AGENT_DECK__", "/home/me/.local/bin/agent-deck",
		"__LOG_PATH__", filepath.Join(home, "svc.log"),
		"__HOME__", home,
		"__PATH__", "/home/me/.local/bin:/usr/bin:/bin",
		"__SCRIPT_PATH__", filepath.Join(home, "conductor", "ops", "heartbeat.sh"),
		"__NAME__", "ops",
		"__SOURCE__", OrdersTickSource,
		"__LABEL__", "com.agentdeck.conductor-heartbeat.ops",
		"__INTERVAL__", "900",
		"__CONFIG_HOME_ENV__", configEnv,
	).Replace(tpl)
}

type olderService struct {
	file, tpl string
}

func olderSystemdServices() []olderService {
	return []olderService{
		{systemdTransitionNotifierServiceName, systemdTransitionNotifierServiceTemplate},
		{SystemdHeartbeatServiceName("ops"), systemdHeartbeatServiceTemplate},
		{SystemdOrdersServiceName(), systemdOrdersServiceTemplate},
	}
}

func olderLaunchdServices() []olderService {
	return []olderService{
		{TransitionNotifierLaunchdPlistName + ".plist", transitionNotifierPlistTemplate},
		{HeartbeatPlistLabel("ops") + ".plist", conductorHeartbeatPlistTemplate},
		{ordersLaunchdLabel + ".plist", ordersLaunchdTemplate},
	}
}

func writeFileT(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFileT(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func backupsOf(t *testing.T, path string) []string {
	t.Helper()
	m, err := filepath.Glob(path + ".bak-agentdeck-*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func TestAutoEnsureUpdateTimer_CheckDisabledHealsOlderSystemdServices(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	home, cfg, _ := repointHost(t, xdg, xdg) // the timer already reads this config.toml
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
	r := &serviceRunner{active: map[string]bool{
		update.SystemdTimerTimer:             true,
		systemdTransitionNotifierServiceName: true,
	}}
	updateTimerHost = func() (update.TimerConfig, update.Runner, error) { return cfg, r, nil }

	timers := map[string]string{
		SystemdHeartbeatTimerName("ops"): GenerateSystemdHeartbeatTimer("ops", 15),
		SystemdOrdersTimerName():         GenerateSystemdOrdersTimer(),
	}
	for name, body := range timers {
		writeFileT(t, filepath.Join(cfg.SystemdUserDir, name), body)
	}
	for _, s := range olderSystemdServices() {
		writeFileT(t, filepath.Join(cfg.SystemdUserDir, s.file), fillServiceTemplate(s.tpl, home, ""))
	}
	before := dirNames(t, cfg.SystemdUserDir)

	res, err := AutoEnsureUpdateTimer(slog.Default())
	if err != nil {
		t.Fatalf("heal: %v", err)
	}
	if !res.Changed() {
		t.Fatalf("res=%+v; want the services reported healed", res)
	}
	for _, s := range olderSystemdServices() {
		path := filepath.Join(cfg.SystemdUserDir, s.file)
		want := fillServiceTemplate(s.tpl, home, unitenv.SystemdConfigHomeLine(xdg))
		if got := readFileT(t, path); got != want {
			t.Errorf("%s now:\n%s\nwant (only the XDG_CONFIG_HOME line added):\n%s", s.file, got, want)
		}
		b := backupsOf(t, path)
		if len(b) != 1 || readFileT(t, b[0]) != fillServiceTemplate(s.tpl, home, "") {
			t.Errorf("%s: backups %v; want one holding the old unit", s.file, b)
		}
	}
	for name, body := range timers {
		if got := readFileT(t, filepath.Join(cfg.SystemdUserDir, name)); got != body {
			t.Errorf("%s changed; timers are never touched", name)
		}
	}
	want := []string{
		"systemctl --user daemon-reload",
		"systemctl --user try-restart --no-block " + systemdTransitionNotifierServiceName,
	}
	if got := r.mutating(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls %v; want a reload and a restart of the active notify daemon only (no enable, no start, no update)", got)
	}

	// Nothing new was installed: the dir holds what it held plus backups.
	var after []string
	for _, n := range dirNames(t, cfg.SystemdUserDir) {
		if !strings.Contains(n, ".bak-agentdeck-") {
			after = append(after, n)
		}
	}
	if strings.Join(after, " ") != strings.Join(before, " ") {
		t.Fatalf("unit dir now %v, was %v; nothing may be installed", after, before)
	}

	// They read this config.toml now: the next off run does nothing.
	r.calls = nil
	res, err = AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Changed() || len(r.mutating()) != 0 {
		t.Fatalf("second heal: res=%+v err=%v calls=%v; want nothing done", res, err, r.calls)
	}
	for _, s := range olderSystemdServices() {
		if b := backupsOf(t, filepath.Join(cfg.SystemdUserDir, s.file)); len(b) != 1 {
			t.Fatalf("%s: backups %v after the second run; want still one", s.file, b)
		}
	}
}

func TestAutoEnsureUpdateTimer_CheckDisabledHealsOlderLaunchdServices(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	home, cfg, _ := repointHost(t, xdg, xdg)
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
	cfg.GOOS = "darwin"
	cfg.UID = 501
	cfg.LaunchAgentsDir = filepath.Join(home, "Library", "LaunchAgents")
	r := &serviceRunner{loaded: map[string]bool{TransitionNotifierLaunchdPlistName: true}, managerName: "Aqua"}
	updateTimerHost = func() (update.TimerConfig, update.Runner, error) { return cfg, r, nil }
	for _, s := range olderLaunchdServices() {
		writeFileT(t, filepath.Join(cfg.LaunchAgentsDir, s.file), fillServiceTemplate(s.tpl, home, ""))
	}

	res, err := AutoEnsureUpdateTimer(slog.Default())
	if err != nil || !res.Changed() {
		t.Fatalf("heal: res=%+v err=%v; want the services reported healed", res, err)
	}
	for _, s := range olderLaunchdServices() {
		path := filepath.Join(cfg.LaunchAgentsDir, s.file)
		want := fillServiceTemplate(s.tpl, home, unitenv.LaunchdConfigHomeEntry(xdg))
		if got := readFileT(t, path); got != want {
			t.Errorf("%s now:\n%s\nwant (only the XDG_CONFIG_HOME entry added):\n%s", s.file, got, want)
		}
		if b := backupsOf(t, path); len(b) != 1 || readFileT(t, b[0]) != fillServiceTemplate(s.tpl, home, "") {
			t.Errorf("%s: backups %v; want one holding the old plist", s.file, b)
		}
	}
	notifier := filepath.Join(cfg.LaunchAgentsDir, TransitionNotifierLaunchdPlistName+".plist")
	want := []string{
		"launchctl bootout gui/501/" + TransitionNotifierLaunchdPlistName,
		"launchctl bootstrap gui/501 " + notifier,
	}
	if got := r.mutating(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls %v; want only the loaded notify daemon reloaded", got)
	}

	r.calls = nil
	res, err = AutoEnsureUpdateTimer(slog.Default())
	if err != nil || res.Changed() || len(r.mutating()) != 0 {
		t.Fatalf("second heal: res=%+v err=%v calls=%v; want nothing done", res, err, r.calls)
	}
}

// What the heal must leave alone: a service whose config.toml turns
// updates off too, one that already reads this config.toml, a host
// without any service (nothing installed, no init-system call), a run
// from the launchd Background domain, and updates on.
func TestAutoEnsureUpdateTimer_CheckDisabledLeavesOtherServicesAlone(t *testing.T) {
	t.Run("no service installed", func(t *testing.T) {
		xdg := filepath.Join(t.TempDir(), "custom-cfg")
		_, cfg, _ := repointHost(t, xdg, xdg)
		writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
		r := &serviceRunner{active: map[string]bool{update.SystemdTimerTimer: true}}
		updateTimerHost = func() (update.TimerConfig, update.Runner, error) { return cfg, r, nil }
		before := dirNames(t, cfg.SystemdUserDir)
		res, err := AutoEnsureUpdateTimer(slog.Default())
		if err != nil || res.Changed() || len(r.mutating()) != 0 {
			t.Fatalf("res=%+v err=%v calls=%v; want nothing done", res, err, r.calls)
		}
		if got := dirNames(t, cfg.SystemdUserDir); strings.Join(got, " ") != strings.Join(before, " ") {
			t.Fatalf("unit dir now %v; nothing may be installed", got)
		}
	})
	t.Run("service reads another off config, or this one", func(t *testing.T) {
		xdg := filepath.Join(t.TempDir(), "custom-cfg")
		other := filepath.Join(t.TempDir(), "other-cfg")
		home, cfg, _ := repointHost(t, xdg, xdg)
		writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
		writeConfigIn(t, other, "[updates]\ncheck_enabled = false\n")
		r := &serviceRunner{active: map[string]bool{update.SystemdTimerTimer: true, systemdTransitionNotifierServiceName: true}}
		updateTimerHost = func() (update.TimerConfig, update.Runner, error) { return cfg, r, nil }
		files := map[string]string{
			systemdTransitionNotifierServiceName: fillServiceTemplate(systemdTransitionNotifierServiceTemplate, home, unitenv.SystemdConfigHomeLine(other)),
			SystemdOrdersServiceName():           fillServiceTemplate(systemdOrdersServiceTemplate, home, unitenv.SystemdConfigHomeLine(xdg)),
		}
		for name, body := range files {
			writeFileT(t, filepath.Join(cfg.SystemdUserDir, name), body)
		}
		res, err := AutoEnsureUpdateTimer(slog.Default())
		if err != nil || res.Changed() || len(r.mutating()) != 0 {
			t.Fatalf("res=%+v err=%v calls=%v; want nothing done", res, err, r.calls)
		}
		for name, body := range files {
			if readFileT(t, filepath.Join(cfg.SystemdUserDir, name)) != body {
				t.Fatalf("%s rewritten", name)
			}
		}
	})
	t.Run("launchd Background domain", func(t *testing.T) {
		xdg := filepath.Join(t.TempDir(), "custom-cfg")
		home, cfg, _ := repointHost(t, xdg, xdg)
		writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
		cfg.GOOS, cfg.UID = "darwin", 501
		cfg.LaunchAgentsDir = filepath.Join(home, "Library", "LaunchAgents")
		r := &serviceRunner{loaded: map[string]bool{TransitionNotifierLaunchdPlistName: true}, managerName: "Background"}
		updateTimerHost = func() (update.TimerConfig, update.Runner, error) { return cfg, r, nil }
		path := filepath.Join(cfg.LaunchAgentsDir, TransitionNotifierLaunchdPlistName+".plist")
		old := fillServiceTemplate(transitionNotifierPlistTemplate, home, "")
		writeFileT(t, path, old)
		_, err := AutoEnsureUpdateTimer(slog.Default())
		if err != nil || len(r.mutating()) != 0 || readFileT(t, path) != old || len(backupsOf(t, path)) != 0 {
			t.Fatalf("err=%v calls=%v; want the plist untouched from the Background domain", err, r.calls)
		}
	})
	t.Run("updates on", func(t *testing.T) {
		xdg := filepath.Join(t.TempDir(), "custom-cfg")
		home, cfg, _ := repointHost(t, xdg, xdg)
		writeConfigIn(t, xdg, "[updates]\ncheck_enabled = true\n")
		path := filepath.Join(cfg.SystemdUserDir, systemdTransitionNotifierServiceName)
		old := fillServiceTemplate(systemdTransitionNotifierServiceTemplate, home, "")
		writeFileT(t, path, old)
		prev := ensureUpdateTimerOnHost
		t.Cleanup(func() { ensureUpdateTimerOnHost = prev })
		ensureUpdateTimerOnHost = func(*slog.Logger) (update.TimerEnsureResult, error) {
			return update.TimerEnsureResult{Action: update.TimerActionNone}, nil
		}
		if _, err := AutoEnsureUpdateTimer(slog.Default()); err != nil || readFileT(t, path) != old {
			t.Fatalf("err=%v; the updates-on heal never rewrites a service", err)
		}
	})
}
