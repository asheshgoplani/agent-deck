package session

import (
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// The conductor bridge, heartbeat and transition-notifier units, the
// standing-orders timer and the update timer have one fixed unit name or
// launchd label per user and serve the default deck. A deck run with
// AGENT_DECK_HOME must never install, repoint, heal, restart or remove them:
// it would replace the default deck's units with ones that mix both decks.

// recordingServiceManagers puts systemctl, launchctl and loginctl stubs
// first on PATH that append their argv to the returned log and fail, so a
// test both proves what would have run and never reaches the host's init
// system.
func recordingServiceManagers(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	for _, name := range []string{"systemctl", "launchctl", "loginctl"} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + logPath + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// customDeckHost gives the test a temp HOME (with a live-looking systemd
// user session) and activates AGENT_DECK_HOME on a temp deck dir.
func customDeckHost(t *testing.T) (home, deck string) {
	t.Helper()
	home = t.TempDir()
	deck = filepath.Join(t.TempDir(), "deck")
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv(agentpaths.HomeEnv, deck)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	return home, deck
}

func assertNoServiceFiles(t *testing.T, home string) {
	t.Helper()
	for _, dir := range []string{
		filepath.Join(home, ".config", "systemd", "user"),
		filepath.Join(home, "Library", "LaunchAgents"),
	} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, e := range entries {
			t.Errorf("service file written under AGENT_DECK_HOME: %s", filepath.Join(dir, e.Name()))
		}
	}
}

func assertNoServiceManagerCalls(t *testing.T, logPath string) {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(data) > 0 {
		t.Errorf("service manager invoked under AGENT_DECK_HOME:\n%s", data)
	}
}

func TestAgentDeckHome_ServiceInstallersRefuse(t *testing.T) {
	home, _ := customDeckHost(t)
	calls := recordingServiceManagers(t)

	type op struct {
		name string
		run  func() error
	}
	ops := []op{
		{"InstallBridgeDaemon", func() error { _, err := InstallBridgeDaemon(); return err }},
		{"InstallTransitionNotifierDaemon", func() error { _, err := InstallTransitionNotifierDaemon(); return err }},
		{"InstallHeartbeatDaemon", func() error { return InstallHeartbeatDaemon("ops", "default", 15) }},
		{"InstallOrdersDaemon", func() error { _, err := InstallOrdersDaemon(); return err }},
		{"UninstallBridgeDaemon", UninstallBridgeDaemon},
		{"UninstallTransitionNotifierDaemon", UninstallTransitionNotifierDaemon},
		{"UninstallHeartbeatDaemon", func() error { return UninstallHeartbeatDaemon("ops") }},
		{"UninstallOrdersDaemon", UninstallOrdersDaemon},
	}
	for _, o := range ops {
		err := o.run()
		if err == nil || !strings.Contains(err.Error(), agentpaths.HomeEnv) {
			t.Errorf("%s under AGENT_DECK_HOME: err = %v; want the default-deck-only refusal naming %s", o.name, err, agentpaths.HomeEnv)
		}
	}
	assertNoServiceFiles(t, home)
	assertNoServiceManagerCalls(t, calls)
}

// The automatic update-timer heal (every TUI, web --no-tui, notify daemon
// and unattended run) is a no-op under AGENT_DECK_HOME: it neither plans
// nor runs anything against the host, and the default deck's service units
// stay byte for byte.
func TestAgentDeckHome_AutoEnsureUpdateTimerIsNoOp(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "custom-cfg")
	home, cfg, _ := repointHost(t, xdg, "")
	writeConfigIn(t, xdg, "[updates]\ncheck_enabled = false\n")
	r := &serviceRunner{active: map[string]bool{systemdTransitionNotifierServiceName: true}}
	hostAsked := false
	updateTimerHost = func() (update.TimerConfig, update.Runner, error) {
		hostAsked = true
		return cfg, r, nil
	}
	prevEnsure := ensureUpdateTimerOnHost
	t.Cleanup(func() { ensureUpdateTimerOnHost = prevEnsure })
	ensureUpdateTimerOnHost = func(*slog.Logger) (update.TimerEnsureResult, error) {
		hostAsked = true
		return update.TimerEnsureResult{Action: update.TimerActionInstalled}, nil
	}
	notifier := filepath.Join(cfg.SystemdUserDir, systemdTransitionNotifierServiceName)
	before := fillServiceTemplate(systemdTransitionNotifierServiceTemplate, home, "")
	writeFileT(t, notifier, before)
	service := readService(t, cfg)

	deck := filepath.Join(t.TempDir(), "deck")
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentpaths.HomeEnv, deck)
	ClearUserConfigCache()

	for _, off := range []bool{true, false} {
		updateTimerSettings = func() UpdateSettings {
			s := GetUpdateSettings()
			on := !off
			s.CheckEnabled = &on
			return s
		}
		res, err := AutoEnsureUpdateTimer(slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("off=%v: heal under AGENT_DECK_HOME: %v", off, err)
		}
		if res.Action != update.TimerActionSkipped || !strings.Contains(res.Reason, agentpaths.HomeEnv) {
			t.Errorf("off=%v: res = %+v; want skipped, naming %s", off, res, agentpaths.HomeEnv)
		}
	}
	if hostAsked {
		t.Error("the heal asked the host's init system under AGENT_DECK_HOME")
	}
	if len(r.calls) > 0 {
		t.Errorf("runner called under AGENT_DECK_HOME: %v", r.calls)
	}
	if got := readFileT(t, notifier); got != before {
		t.Errorf("notify daemon unit rewritten under AGENT_DECK_HOME:\n%s", got)
	}
	if got := readService(t, cfg); got != service {
		t.Errorf("update timer service rewritten under AGENT_DECK_HOME:\n%s", got)
	}
}

// servicePathHost points HOME at a path holding '%', '&' and '<' (plus
// whatever the caller adds) with fake python3 and agent-deck on PATH.
func servicePathHost(t *testing.T, leaf string) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), leaf)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, name := range []string{"python3", "agent-deck"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HOME", home)
	t.Setenv(agentpaths.HomeEnv, "")
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", agentpaths.HomeEnv} {
		if err := os.Unsetenv(v); err != nil {
			t.Fatal(err)
		}
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	return home
}

type generatedService struct {
	name    string
	launchd bool
	gen     func() (string, error)
}

func generatedServices() []generatedService {
	return []generatedService{
		{"bridge unit", false, GenerateSystemdBridgeService},
		{"bridge plist", true, GenerateLaunchdPlist},
		{"notifier unit", false, GenerateSystemdTransitionNotifierService},
		{"notifier plist", true, GenerateTransitionNotifierLaunchdPlist},
		{"heartbeat unit", false, func() (string, error) { return GenerateSystemdHeartbeatService("ops") }},
		{"heartbeat plist", true, func() (string, error) { return GenerateHeartbeatPlist("ops", 15) }},
		{"orders unit", false, GenerateSystemdOrdersService},
		{"orders plist", true, GenerateOrdersLaunchdPlist},
	}
}

// plistStrings parses a plist and returns every <string> value, decoded.
func plistStrings(t *testing.T, name, plist string) []string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(plist))
	dec.Strict = true
	var out []string
	var in bool
	var sb strings.Builder
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("%s: not well-formed XML: %v\n%s", name, err, plist)
		}
		switch tk := tok.(type) {
		case xml.StartElement:
			in = tk.Name.Local == "string"
			sb.Reset()
		case xml.CharData:
			if in {
				sb.Write(tk)
			}
		case xml.EndElement:
			if in {
				out = append(out, sb.String())
			}
			in = false
		}
	}
}

// A path interpolated into a unit or plist is encoded for that syntax: XML
// escaping in a plist, '%' doubled (no specifier expands) in a systemd unit.
func TestServiceTemplates_EncodeSpecialPathCharacters(t *testing.T) {
	home := servicePathHost(t, "a%h&b<c")
	for _, s := range generatedServices() {
		out, err := s.gen()
		if err != nil {
			t.Errorf("%s: %v", s.name, err)
			continue
		}
		if s.launchd {
			found := false
			for _, v := range plistStrings(t, s.name, out) {
				if v == home || strings.HasPrefix(v, home+"/") {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: no <string> decodes to a path under %q:\n%s", s.name, home, out)
			}
			continue
		}
		if strings.Contains(strings.ReplaceAll(out, "%%", ""), "%") {
			t.Errorf("%s: a lone %% (a systemd specifier) is left in the unit:\n%s", s.name, out)
		}
		if !strings.Contains(out, strings.ReplaceAll(home, "%", "%%")) {
			t.Errorf("%s: unit does not carry %q with %% doubled:\n%s", s.name, home, out)
		}
	}
}

// A path with a newline cannot be carried by a unit or plist: generation
// fails instead of writing a unit whose next line is attacker-chosen.
func TestServiceTemplates_RejectNewlineInPath(t *testing.T) {
	servicePathHost(t, "a\nExecStartPre=/bin/false")
	for _, s := range generatedServices() {
		if out, err := s.gen(); err == nil {
			t.Errorf("%s: generated with a newline in HOME; want an error:\n%s", s.name, out)
		}
	}
}
