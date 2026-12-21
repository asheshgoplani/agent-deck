package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// sandboxConductorHome points HOME and the XDG roots at a fresh temp dir so
// conductor state never touches a real home.
func sandboxConductorHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
}

// runConductorSetupAgentResolution mirrors the agent-selection part of
// handleConductorSetup: parse the CLI args, resolve the agent, then run the
// on-disk setup with it. It returns the agent setup ran with.
func runConductorSetupAgentResolution(t *testing.T, args ...string) string {
	t.Helper()
	fs := newConductorSetupFlagSet()
	name, extras, err := parseConductorSetupArgs(fs, args)
	if err != nil || len(extras) > 0 {
		t.Fatalf("parseConductorSetupArgs(%v): name=%q extras=%v err=%v", args, name, extras, err)
	}
	agent, err := resolveConductorSetupAgent(fs, name)
	if err != nil {
		t.Fatalf("resolveConductorSetupAgent(%v): %v", args, err)
	}
	if err := session.SetupConductorWithAgent(name, "default", agent, true, true, "", "", "", "", nil, ""); err != nil {
		t.Fatalf("SetupConductorWithAgent(%q, agent=%q): %v", name, agent, err)
	}
	return agent
}

func conductorMetaAgent(t *testing.T, name string) string {
	t.Helper()
	meta, err := session.LoadConductorMeta(name)
	if err != nil {
		t.Fatalf("LoadConductorMeta(%q): %v", name, err)
	}
	return meta.Agent
}

// Issue #2434: a bare `conductor setup <name>` re-run (the documented way to
// add channels later) must keep the conductor's existing agent instead of
// resetting it to the claude default, and must therefore leave the
// conductor's AGENTS.md alone. An explicit --agent still switches.
func TestConductorSetup_BareRerunKeepsAgent_Issue2434(t *testing.T) {
	sandboxConductorHome(t)
	const name = "pi-ops"

	if got := runConductorSetupAgentResolution(t, "--agent", "pi", name); got != session.ConductorAgentPi {
		t.Fatalf("initial setup agent = %q, want pi", got)
	}
	dir, err := session.ConductorNameDir(name)
	if err != nil {
		t.Fatal(err)
	}
	agentsPath := filepath.Join(dir, "AGENTS.md")
	before, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("AGENTS.md missing after pi setup: %v", err)
	}

	// Bare re-run: no --agent flag at all.
	if got := runConductorSetupAgentResolution(t, name); got != session.ConductorAgentPi {
		t.Errorf("bare re-run resolved agent %q, want the existing pi", got)
	}
	if got := conductorMetaAgent(t, name); got != session.ConductorAgentPi {
		t.Errorf("meta agent after bare re-run = %q, want pi", got)
	}
	after, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("AGENTS.md deleted by bare re-run: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("AGENTS.md changed by bare re-run")
	}
	if _, err := os.Stat(filepath.Join(dir, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Errorf("bare re-run of a pi conductor wrote CLAUDE.md (err=%v)", err)
	}

	// Explicit --agent claude still switches the runtime.
	if got := runConductorSetupAgentResolution(t, "--agent", "claude", name); got != session.ConductorAgentClaude {
		t.Fatalf("explicit --agent claude resolved %q, want claude", got)
	}
	if got := conductorMetaAgent(t, name); got != session.ConductorAgentClaude {
		t.Errorf("meta agent after explicit switch = %q, want claude", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Errorf("CLAUDE.md missing after explicit switch to claude: %v", err)
	}
}

// A bare setup of a brand-new conductor still defaults to claude.
func TestConductorSetup_BareFreshSetupDefaultsToClaude_Issue2434(t *testing.T) {
	sandboxConductorHome(t)
	if got := runConductorSetupAgentResolution(t, "fresh"); got != session.ConductorAgentClaude {
		t.Fatalf("fresh bare setup agent = %q, want claude", got)
	}
}

// A bare re-run must not guess when the stored agent is one this build does
// not recognize (a newer release's runtime): falling back to claude would
// clobber that conductor exactly like #2434. It must ask for --agent instead.
func TestConductorSetup_BareRerunRefusesUnknownStoredAgent_Issue2434(t *testing.T) {
	sandboxConductorHome(t)
	const name = "future"
	// SaveConductorMeta rejects agents this build does not know, so write the
	// newer release's meta.json by hand.
	dir, err := session.ConductorNameDir(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"name":"future","agent":"someday-agent","profile":"default","heartbeat_enabled":true}`
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	fs := newConductorSetupFlagSet()
	if _, _, err := parseConductorSetupArgs(fs, []string{name}); err != nil {
		t.Fatal(err)
	}
	agent, err := resolveConductorSetupAgent(fs, name)
	if err == nil {
		t.Fatalf("bare re-run over unrecognized stored agent resolved %q, want an error asking for --agent", agent)
	}
	if !strings.Contains(err.Error(), "--agent") {
		t.Errorf("error %q should tell the user to pass --agent", err)
	}

	// An explicit --agent is still honoured.
	fs = newConductorSetupFlagSet()
	if _, _, err := parseConductorSetupArgs(fs, []string{"--agent", "codex", name}); err != nil {
		t.Fatal(err)
	}
	if agent, err := resolveConductorSetupAgent(fs, name); err != nil || agent != session.ConductorAgentCodex {
		t.Fatalf("explicit --agent codex over unknown stored agent = (%q, %v), want (codex, nil)", agent, err)
	}
}

// cliConductorDir finds the conductor directory the binary created under
// home, wherever the data-path resolution put it.
func cliConductorDir(t *testing.T, home, name string) string {
	t.Helper()
	var found string
	_ = filepath.Walk(home, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && filepath.Base(p) == name && filepath.Base(filepath.Dir(p)) == "conductor" {
			found = p
		}
		return nil
	})
	if found == "" {
		t.Fatalf("conductor dir for %q not found under %s", name, home)
	}
	return found
}

func cliConductorMetaAgent(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Agent string `json:"agent"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatalf("parse meta.json: %v", err)
	}
	return meta.Agent
}

func runConductorSetupCLI(t *testing.T, home string, args ...string) {
	t.Helper()
	full := append([]string{"conductor", "setup"}, args...)
	full = append(full, "--json", "--no-heartbeat", "--no-orders")
	stdout, stderr, code := runAgentDeck(t, home, full...)
	if code != 0 {
		t.Fatalf("agent-deck %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(full, " "), code, stdout, stderr)
	}
}

// Issue #2434 through the real binary, so the test covers handleConductorSetup
// itself and not just the resolver: a bare re-run keeps a pi conductor on pi
// with its AGENTS.md untouched, and an explicit --agent claude still switches.
func TestConductorSetupCLI_BareRerunKeepsAgent_Issue2434(t *testing.T) {
	home := t.TempDir()
	const name = "pi-ops"

	runConductorSetupCLI(t, home, name, "--agent", "pi")
	dir := cliConductorDir(t, home, name)
	if got := cliConductorMetaAgent(t, dir); got != session.ConductorAgentPi {
		t.Fatalf("meta agent after pi setup = %q, want pi", got)
	}
	agentsPath := filepath.Join(dir, "AGENTS.md")
	before, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("AGENTS.md missing after pi setup: %v", err)
	}

	runConductorSetupCLI(t, home, name)
	if got := cliConductorMetaAgent(t, dir); got != session.ConductorAgentPi {
		t.Errorf("meta agent after bare re-run = %q, want pi", got)
	}
	after, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("AGENTS.md deleted by bare re-run: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("AGENTS.md changed by bare re-run")
	}

	runConductorSetupCLI(t, home, name, "--agent", "claude")
	if got := cliConductorMetaAgent(t, dir); got != session.ConductorAgentClaude {
		t.Errorf("meta agent after explicit --agent claude = %q, want claude", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Errorf("CLAUDE.md missing after explicit switch to claude: %v", err)
	}
}

func runLabCLI(t *testing.T, home string, args ...string) (string, string, int) {
	t.Helper()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return runAgentDeckEnv(t, home, "", []string{"AGENTDECK_CHANNEL_LAB=" + filepath.Join(home, "gateway.sock")}, append([]string{"-p", "channel-test"}, args...)...)
}

func runLabSetup(t *testing.T, home string, args ...string) {
	t.Helper()
	full := append([]string{"conductor", "setup"}, args...)
	_, stderr, code := runLabCLI(t, home, append(full, "--json", "--no-heartbeat", "--no-orders")...)
	if code != 0 {
		t.Fatalf("setup failed, exit %d: %s", code, stderr)
	}
}

func TestConductorSetupAntigravityLabOnly(t *testing.T) {
	home := t.TempDir()
	for _, profile := range []string{"default", "channel-test"} {
		_, stderr, code := runAgentDeck(t, home, "-p", profile, "conductor", "setup", "ops", "--agent", "agy", "--json", "--no-heartbeat", "--no-orders")
		if code == 0 || !strings.Contains(stderr, "channel-test") {
			t.Fatalf("setup outside lab, exit %d: %s", code, stderr)
		}
	}
	sandboxConductorHome(t)
	if err := session.SetupConductorWithAgent("ops", "default", "agy", false, false, "", "", "", "", nil, ""); err == nil {
		t.Fatal("library setup outside lab succeeded")
	}
}

func TestConductorSetupAntigravityRejectsMalformedMeta(t *testing.T) {
	home := t.TempDir()
	runLabSetup(t, home, "ops", "--agent", "agy")
	dir := cliConductorDir(t, home, "ops")
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runLabCLI(t, home, "conductor", "setup", "ops", "--agent", "pi", "--json", "--no-heartbeat", "--no-orders")
	if code == 0 || !strings.Contains(stderr, "meta.json") {
		t.Fatalf("malformed metadata should fail closed, exit %d: %s", code, stderr)
	}
}

func TestConductorSetupCLIAntigravity(t *testing.T) {
	for _, agent := range []string{"agy", "antigravity"} {
		t.Run(agent, func(t *testing.T) {
			home := t.TempDir()
			const name = "test-ops"
			writeGlobalTelegramSettings(t, home, true)
			_, stderr, code := runLabCLI(t, home, "conductor", "setup", name, "--agent", agent, "--json", "--no-heartbeat", "--no-orders")
			if code != 0 || !strings.Contains(stderr, "GLOBAL_ANTIPATTERN") {
				t.Fatalf("missing Telegram warning, exit %d: %s", code, stderr)
			}
			runLabSetup(t, home, name)
			dir := cliConductorDir(t, home, name)
			if got := cliConductorMetaAgent(t, dir); got != "antigravity" {
				t.Fatalf("stored runtime = %q, want antigravity", got)
			}
			if enabled, err := readTelegramGloballyEnabled(filepath.Join(home, ".claude")); err != nil || !enabled {
				t.Fatalf("setup changed an unrelated Claude plugin setting (err=%v)", err)
			}
			shared, err := os.ReadFile(filepath.Join(filepath.Dir(dir), "AGENTS.md"))
			if err != nil || !strings.Contains(string(shared), "agy") {
				t.Fatalf("shared instructions omit the agy command (err=%v)", err)
			}
			body, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
			if err != nil || !strings.Contains(string(body), "Antigravity") {
				t.Fatalf("missing Antigravity instructions: %v", err)
			}
			for _, file := range []string{"CLAUDE.md", ".claude"} {
				if _, err := os.Lstat(filepath.Join(dir, file)); !os.IsNotExist(err) {
					t.Errorf("unexpected Claude configuration %s (err=%v)", file, err)
				}
			}
		})
	}
}

func TestConductorSetupAntigravityCommand(t *testing.T) {
	sandboxConductorHome(t)
	spec, err := session.GetConductorAgentSpec(" AGY ")
	if err != nil {
		t.Fatal(err)
	}
	instances, inst, _ := registerConductorSession(nil, "ops", spec)
	instances, again, existed := registerConductorSession(instances, "ops", spec)
	if !existed || len(instances) != 1 || inst != again {
		t.Fatal("setup must reuse the same session")
	}
	if inst.Tool != "antigravity" || inst.Command != "agy" || spec.SupportsClearOnCompact || len(inst.Channels) != 0 {
		t.Fatalf("unexpected runtime %q, command %q, clear-on-compact %t, %d native channels", inst.Tool, inst.Command, spec.SupportsClearOnCompact, len(inst.Channels))
	}
}

func TestConductorSetupAntigravityRefusesInheritedEnvironment(t *testing.T) {
	home := t.TempDir()
	const name = "env-ops"
	runLabSetup(t, home, name, "--agent", "pi", "--env", "EXAMPLE=fixture")
	dir := cliConductorDir(t, home, name)
	_, stderr, code := runLabCLI(t, home, "conductor", "setup", name, "--agent", "agy", "--json", "--no-heartbeat", "--no-orders")
	if code == 0 || !strings.Contains(stderr, "environment") {
		t.Fatalf("expected refusal before carrying prior environment across runtimes, exit %d: %s", code, stderr)
	}
	if got := cliConductorMetaAgent(t, dir); got != "pi" {
		t.Fatalf("stored runtime changed to %q after refusal", got)
	}
}

func TestConductorSetupAntigravityRefusesNativeChannels(t *testing.T) {
	home := t.TempDir()
	const name = "channel-ops"
	runLabSetup(t, home, name, "--agent", "claude")
	dir := cliConductorDir(t, home, name)
	if _, stderr, code := runLabCLI(t, home, "session", "set", session.ConductorSessionTitle(name), "channels", "plugin:discord@claude-plugins-official", "--json"); code != 0 {
		t.Fatalf("set channels: exit %d: %s", code, stderr)
	}
	_, stderr, code := runLabCLI(t, home, "conductor", "setup", name, "--agent", "agy", "--json", "--no-heartbeat", "--no-orders")
	if code == 0 || !strings.Contains(stderr, "native channels") {
		t.Fatalf("expected refusal before stranding native channels, exit %d: %s", code, stderr)
	}
	if got := cliConductorMetaAgent(t, dir); got != "claude" {
		t.Fatalf("stored runtime changed to %q after refusal", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("shared instructions changed before refusal: %v", err)
	}
}

func TestConductorSetupStoppedAntigravityRoundTrip(t *testing.T) {
	home := t.TempDir()
	const name = "round-trip"
	var id string
	for _, agent := range []string{"claude", "antigravity", "codex", "antigravity", "claude"} {
		stdout, stderr, code := runLabCLI(t, home, "conductor", "setup", name, "--agent", agent, "--json", "--no-heartbeat", "--no-orders")
		if code != 0 {
			t.Fatalf("setup for %s: exit %d: %s", agent, code, stderr)
		}
		var response struct {
			Session string `json:"session"`
			Agent   string `json:"agent"`
		}
		if err := json.Unmarshal([]byte(stdout), &response); err != nil {
			t.Fatal(err)
		}
		if response.Session == "" || (id != "" && response.Session != id) || response.Agent != agent {
			t.Fatalf("setup for %s returned %+v, previous ID %q", agent, response, id)
		}
		id = response.Session
		spec, err := session.GetConductorAgentSpec(agent)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(cliConductorDir(t, home, name), spec.InstructionsFileName))
		if err != nil || !strings.Contains(string(body), spec.DisplayName) {
			t.Fatalf("missing instructions for %s: %v", agent, err)
		}
	}
}

func TestConductorSetupAntigravityRefusesWorkspaceState(t *testing.T) {
	for _, entry := range []string{".env", "nested/.env.local", "discord/access.json", "telegram", "nested/token.json", "linked"} {
		t.Run(entry, func(t *testing.T) {
			home := t.TempDir()
			const name = "state-ops"
			runLabSetup(t, home, name, "--agent", "agy")
			dir := cliConductorDir(t, home, name)
			path := filepath.Join(dir, entry)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			// All fixtures are empty. No secret file contents are needed.
			var err error
			if entry == "linked" || entry == "telegram" {
				err = os.Symlink(filepath.Join(home, "missing"), path)
			} else {
				err = os.WriteFile(path, nil, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{"agy", "codex"} {
				_, stderr, code := runLabCLI(t, home, "conductor", "setup", name, "--agent", target, "--json", "--no-heartbeat", "--no-orders")
				if code == 0 || !strings.Contains(stderr, "workspace") {
					t.Fatalf("expected workspace preflight refusal, exit %d: %s", code, stderr)
				}
			}
			if got := cliConductorMetaAgent(t, dir); got != "antigravity" {
				t.Fatalf("stored runtime changed to %q after refusal", got)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("workspace entry changed after refusal: %v", err)
			}
		})
	}
}

func TestConductorSetupAntigravityKeepsCustomInstructions(t *testing.T) {
	home := t.TempDir()
	const name = "custom-ops"
	custom := filepath.Join(home, "custom.md")
	if err := os.WriteFile(custom, []byte("Custom instructions"), 0o600); err != nil {
		t.Fatal(err)
	}
	runLabSetup(t, home, name, "--agent", "agy", "--instructions-md", custom)
	runLabSetup(t, home, name)
	path := filepath.Join(cliConductorDir(t, home, name), "AGENTS.md")
	if got, err := os.Readlink(path); err != nil || got != custom {
		t.Fatalf("custom link changed to %q: %v", got, err)
	}
}

func TestConductorSetupAntigravityRejectsNonDocumentLink(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "token.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runLabCLI(t, home, "conductor", "setup", "link-ops", "--agent", "agy", "--instructions-md", path, "--json", "--no-heartbeat", "--no-orders")
	if code == 0 || !strings.Contains(stderr, "Markdown") {
		t.Fatalf("expected refusal before installing a non-document link, exit %d: %s", code, stderr)
	}
}
