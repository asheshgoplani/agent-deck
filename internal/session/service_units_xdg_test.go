package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// serviceUnitGenerator is one generator of a systemd unit or launchd plist
// that runs a program in the background. Every one of them must hand the
// program the XDG_CONFIG_HOME of the run that wrote it, so the program
// reads the same config.toml (and its [updates] check_enabled) as that run.
type serviceUnitGenerator struct {
	name string
	// launchd is true for a plist, false for a systemd service unit.
	launchd bool
	// alwaysCarries is true for a generator that already set
	// XDG_CONFIG_HOME (to the default ~/.config when none is set) before
	// this rule: the conductor bridge.
	alwaysCarries bool
	gen           func() (string, error)
}

// serviceUnitGenerators lists every generator of a unit or plist that runs
// a program, in this repo (see REWORK-7.md for the sweep). A new generator
// goes in this list; one that does not carry XDG_CONFIG_HOME fails
// TestServiceGenerators_CarryXDGConfigHome.
func serviceUnitGenerators() []serviceUnitGenerator {
	updateTimer := func(goos string) func() (string, error) {
		return func() (string, error) {
			c, err := update.DefaultTimerConfig()
			if err != nil {
				return "", err
			}
			c.GOOS = goos
			// InstallTimerPlan is where the timer refuses a value no unit
			// can carry; it only plans, it changes nothing.
			if _, err := update.InstallTimerPlan(c); err != nil {
				return "", err
			}
			if goos == "darwin" {
				return string(c.LaunchdPlist()), nil
			}
			return string(c.SystemdService()), nil
		}
	}
	return []serviceUnitGenerator{
		{name: "update timer service", gen: updateTimer("linux")},
		{name: "update timer plist", launchd: true, gen: updateTimer("darwin")},
		{name: "notify daemon service", gen: GenerateSystemdTransitionNotifierService},
		{name: "notify daemon plist", launchd: true, gen: GenerateTransitionNotifierLaunchdPlist},
		{name: "conductor bridge service", alwaysCarries: true, gen: GenerateSystemdBridgeService},
		{name: "conductor bridge plist", launchd: true, alwaysCarries: true, gen: GenerateLaunchdPlist},
		{name: "conductor heartbeat service", gen: func() (string, error) { return GenerateSystemdHeartbeatService("xdg-conductor") }},
		{name: "conductor heartbeat plist", launchd: true, gen: func() (string, error) { return GenerateHeartbeatPlist("xdg-conductor", 15) }},
		{name: "standing orders service", gen: GenerateSystemdOrdersService},
		{name: "standing orders plist", launchd: true, gen: GenerateOrdersLaunchdPlist},
	}
}

// carriedConfigHome reads back the XDG_CONFIG_HOME a generated unit or
// plist hands its program, with the update timer's own reader (systemd
// quoting and specifiers, plist XML), so the test checks what systemd or
// launchd would really pass, not a substring.
func carriedConfigHome(t *testing.T, g serviceUnitGenerator, content string) (string, bool) {
	t.Helper()
	dir := t.TempDir()
	c := update.TimerConfig{GOOS: "linux", SystemdUserDir: dir, LaunchAgentsDir: dir}
	if g.launchd {
		c.GOOS = "darwin"
		if err := os.WriteFile(c.PlistPath(), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(c.ServicePath(), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.TimerPath(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v, err := update.InstalledTimerConfigHome(c)
	if err != nil {
		t.Errorf("%s: cannot read XDG_CONFIG_HOME back: %v\n%s", g.name, err, content)
		return "", false
	}
	return v, true
}

// serviceUnitTestEnv gives every generator what it needs without touching
// the host: a temp HOME and data dir, and stub agent-deck and python3
// first on PATH.
func serviceUnitTestEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent-deck", "python3"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	return home
}

func TestServiceGenerators_CarryXDGConfigHome(t *testing.T) {
	for _, g := range serviceUnitGenerators() {
		t.Run(g.name, func(t *testing.T) {
			home := serviceUnitTestEnv(t)

			// A custom XDG_CONFIG_HOME is carried exactly, whatever it
			// holds: a space, a quote, a backslash, a systemd specifier,
			// XML markup.
			custom := filepath.Join(home, `my cfg %h "q" \n & <x> $HOME`)
			t.Setenv("XDG_CONFIG_HOME", custom)
			out, err := g.gen()
			if err != nil {
				t.Fatalf("custom XDG_CONFIG_HOME: %v", err)
			}
			if got, ok := carriedConfigHome(t, g, out); ok && got != custom {
				t.Errorf("carries XDG_CONFIG_HOME %q, want %q:\n%s", got, custom, out)
			}

			// Unset, empty or relative (agentpaths ignores a relative
			// one): nothing new is added.
			for _, v := range []string{"unset", "", "relative/cfg"} {
				if v == "unset" {
					t.Setenv("XDG_CONFIG_HOME", "")
					if err := os.Unsetenv("XDG_CONFIG_HOME"); err != nil {
						t.Fatal(err)
					}
				} else {
					t.Setenv("XDG_CONFIG_HOME", v)
				}
				out, err := g.gen()
				if err != nil {
					t.Fatalf("XDG_CONFIG_HOME %q: %v", v, err)
				}
				if !g.alwaysCarries {
					if strings.Contains(out, "XDG_CONFIG_HOME") {
						t.Errorf("XDG_CONFIG_HOME %q: adds XDG_CONFIG_HOME:\n%s", v, out)
					}
					continue
				}
				if n := strings.Count(out, "XDG_CONFIG_HOME"); n != 1 {
					t.Errorf("XDG_CONFIG_HOME %q: names XDG_CONFIG_HOME %d times, want its one default:\n%s", v, n, out)
				}
				if got, ok := carriedConfigHome(t, g, out); ok && got != filepath.Join(home, ".config") {
					t.Errorf("XDG_CONFIG_HOME %q: carries %q, want the default %q", v, got, filepath.Join(home, ".config"))
				}
			}

			// A value no unit can carry as one value is refused, never
			// written.
			for _, bad := range []string{home + "/cfg\nExecStartPre=/bin/false", home + "/cfg\x01", home + "/cfg\xff"} {
				t.Setenv("XDG_CONFIG_HOME", bad)
				if out, err := g.gen(); err == nil {
					t.Errorf("XDG_CONFIG_HOME %q: not refused:\n%s", bad, out)
				}
			}
		})
	}
}
