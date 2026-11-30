package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/provider"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// These tests hold the security guide's behavioural claims (file modes,
// defaults, host key policy, hook removal) to what the code actually does, so
// a change on either side fails here until the other side follows.

// securityGuideTableRows returns the cells of each row of the first table whose
// header row contains header. Leading and trailing pipes are dropped.
func securityGuideTableRows(md, header string) [][]string {
	var rows [][]string
	in := false
	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)
		if !in {
			in = strings.HasPrefix(line, "|") && strings.Contains(line, header)
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		if strings.HasPrefix(line, "|-") {
			continue
		}
		var cells []string
		for _, c := range strings.Split(strings.Trim(line, "|"), "|") {
			cells = append(cells, strings.TrimSpace(c))
		}
		rows = append(rows, cells)
	}
	return rows
}

// securityGuideParagraphs splits the prose (fences blanked) into paragraphs.
func securityGuideParagraphs(md string) []string {
	_, prose := splitMarkdown(md)
	var out []string
	for _, p := range regexp.MustCompile(`\n\s*\n`).Split(prose, -1) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, strings.Join(strings.Fields(p), " "))
		}
	}
	return out
}

func writeModeFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// The guide's "Mode after agent-deck writes it" table must state what each
// hook installer really leaves behind on a file the user had tightened.
func TestSecurityGuide_ToolFileModesMatchInstallers(t *testing.T) {
	const start = os.FileMode(0o640) // distinct from every mode an installer picks
	installers := map[string]struct {
		file, seed string
		install    func(dir string) error
	}{
		"~/.claude/settings.json": {"settings.json", "{}\n", func(d string) error { _, err := session.InjectClaudeHooks(d); return err }},
		"~/.gemini/settings.json": {"settings.json", "{}\n", func(d string) error { _, err := session.InjectGeminiHooks(d); return err }},
		"~/.cursor/hooks.json":    {"hooks.json", "{}\n", func(d string) error { _, err := session.InjectCursorHooks(d); return err }},
		"~/.codex/config.toml": {"config.toml", "# mine\n", func(d string) error {
			_, err := installCodexHooks(filepath.Join(d, "config.toml"), codexHooksInstallOrUpgrade)
			return err
		}},
		"~/.kimi-code/config.toml": {"config.toml", "# mine\n", func(d string) error { _, err := session.InjectKimiHooks(d); return err }},
		"~/.hermes/config.yaml":    {"config.yaml", "{}\n", func(d string) error { _, err := session.InjectHermesHooks(d); return err }},
	}
	rows := securityGuideTableRows(securityGuideRepoFile(t, securityGuideRel), "Mode after agent-deck writes it")
	seen := map[string]bool{}
	for _, row := range rows {
		if len(row) < 2 {
			t.Errorf("malformed mode table row %v", row)
			continue
		}
		name := strings.Trim(row[0], "`")
		inst, ok := installers[name]
		if !ok {
			t.Errorf("mode table names %s, which this test has no installer for", name)
			continue
		}
		seen[name] = true
		var want os.FileMode
		switch row[1] {
		case "`0644`":
			want = 0o644
		case "`0600`":
			want = 0o600
		case "kept as it was":
			want = start
		default:
			t.Errorf("mode table row %s has unrecognised mode %q", name, row[1])
			continue
		}
		dir := t.TempDir()
		path := filepath.Join(dir, inst.file)
		writeModeFixture(t, path, inst.seed, start)
		if err := inst.install(dir); err != nil {
			t.Errorf("%s: installing hooks: %v", name, err)
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("guide says %s ends up %s, but the installer left %04o (started at %04o)", name, row[1], got, start)
		}
	}
	for name := range installers {
		if !seen[name] {
			t.Errorf("the guide's mode table must list %s", name)
		}
	}
}

// Safety switches whose unset value depends on the install's age must say so
// where the guide names them.
func TestSecurityGuide_InstallDependentDefaultsExplained(t *testing.T) {
	switches := map[string]func() bool{
		"[claude] dangerous_mode":       func() bool { return (&session.ClaudeSettings{}).GetDangerousMode() },
		"[security] auto_trust_folders": func() bool { return session.SecuritySettings{}.GetAutoTrustFolders() },
	}
	paras := securityGuideParagraphs(securityGuideRepoFile(t, securityGuideRel))
	for key, get := range switches {
		restore := session.SetInstallKindForTest(session.InstallKindNew)
		fresh := get()
		restore()
		restore = session.SetInstallKindForTest(session.InstallKindExisting)
		old := get()
		restore()
		if fresh || !old {
			t.Errorf("%s: expected unset = false on a new install and true on an older one, got new=%v existing=%v; update the guide and this test", key, fresh, old)
			continue
		}
		named := false
		for _, p := range paras {
			if !strings.Contains(p, "`"+key+"`") {
				continue
			}
			named = true
			if !strings.Contains(p, "v1.16.34") {
				t.Errorf("the guide names `%s` without saying installs older than v1.16.34 have it on:\n%s", key, p)
			}
		}
		if !named {
			t.Errorf("the guide must name `%s`", key)
		}
	}
}

// The guide's host key promise covers remotes added by alias; provider
// sandboxes without host keys trust the first key, and the guide must say so.
func TestSecurityGuide_HostKeyClaimsMatchSandboxSSHConfig(t *testing.T) {
	for _, tc := range []struct {
		keys []string
		want string
	}{
		{nil, "StrictHostKeyChecking accept-new"},
		{[]string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGuideTestKeyOnlyForThisTestxxxxxxxxxxxxxx"}, "StrictHostKeyChecking yes"},
	} {
		name := "guide-hostkey-" + map[bool]string{true: "none", false: "pinned"}[tc.keys == nil]
		cfgPath, err := provider.WriteSandboxFiles(name, &provider.Sandbox{ID: "x", Host: "127.0.0.1", Port: 2222, User: "me", HostKeys: tc.keys})
		if err != nil {
			t.Fatalf("writing sandbox ssh files: %v", err)
		}
		data, err := os.ReadFile(cfgPath)
		_ = provider.RemoveSandboxFiles(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), tc.want) {
			t.Errorf("sandbox ssh_config with host keys %v: want %q, got:\n%s", tc.keys, tc.want, data)
		}
	}
	paras := securityGuideParagraphs(securityGuideRepoFile(t, securityGuideRel))
	var promise, exception bool
	for _, p := range paras {
		if strings.Contains(p, "never turns host key checking off") {
			promise = true
			if !strings.Contains(p, "host alias") {
				t.Errorf("the host key promise must be scoped to remotes added by host alias:\n%s", p)
			}
		}
		if strings.Contains(p, "provider") && strings.Contains(p, "`StrictHostKeyChecking accept-new`") {
			exception = true
		}
	}
	if !promise || !exception {
		t.Errorf("the guide must keep the host key promise (%v) and explain the sandbox provider accept-new case (%v)", promise, exception)
	}
}

// Every update setting's default in the guide's table must be the default the
// updater reads.
func TestSecurityGuide_UpdateDefaultsMatchCode(t *testing.T) {
	var u session.UpdateSettings
	defaults := map[string]bool{
		"[updates] check_enabled":       u.GetCheckEnabled(),
		"[updates] auto_install":        u.GetAutoInstall(),
		"[updates] auto_restart":        u.GetAutoRestart(),
		"[updates] auto_update":         u.AutoUpdate,
		"[updates] manage_timer":        u.GetManageTimer(),
		"[updates] auto_update_remotes": u.GetAutoUpdateRemotes(),
	}
	seen := map[string]bool{}
	for _, row := range securityGuideTableRows(securityGuideRepoFile(t, securityGuideRel), "| Setting | Default |") {
		if len(row) < 3 {
			t.Errorf("malformed updates table row %v", row)
			continue
		}
		key := strings.Trim(row[0], "`")
		want, ok := defaults[key]
		if !ok {
			t.Errorf("updates table names %s, which this test does not know", key)
			continue
		}
		seen[key] = true
		if got := strings.Trim(row[1], "`"); got != map[bool]string{true: "true", false: "false"}[want] {
			t.Errorf("guide says %s defaults to %s; the code defaults it to %v", key, got, want)
		}
	}
	for key := range defaults {
		if !seen[key] {
			t.Errorf("the updates table must list %s", key)
		}
	}
}

// Each hook installer the guide names must have its uninstall command in the
// "Review and remove them" block.
func TestSecurityGuide_HookUninstallCommandsCoverEveryInstaller(t *testing.T) {
	md := securityGuideRepoFile(t, securityGuideRel)
	blocks, prose := splitMarkdown(md)
	lines := securityGuideCommandLines(blocks, prose)
	have := map[string]bool{}
	for _, l := range lines {
		have[l] = true
	}
	installRe := regexp.MustCompile(`^agent-deck ([a-z-]*hooks) install$`)
	n := 0
	for _, l := range lines {
		m := installRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n++
		if want := "agent-deck " + m[1] + " uninstall"; !have[want] {
			t.Errorf("guide shows %q but not how to remove it (%q)", l, want)
		}
	}
	for _, kind := range []string{"hooks", "codex-hooks", "gemini-hooks", "hermes-hooks", "kimi-hooks", "pi-hooks", "cursor-hooks"} {
		if !have["agent-deck "+kind+" uninstall"] {
			t.Errorf("guide must show agent-deck %s uninstall", kind)
		}
	}
	if n < 5 {
		t.Fatalf("expected the hooks table to name at least 5 install commands, found %d", n)
	}
}

// parseWebCommandOptions reports an undefined flag with the flag package's own
// wording; the bare-flag check in TestSecurityGuide_WebCommandsParse relies on it.
func TestSecurityGuide_WebFlagParserReportsUnknownFlags(t *testing.T) {
	_, err := parseWebCommandOptions([]string{"--no-such-guide-flag", "x"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") || !strings.Contains(err.Error(), "-no-such-guide-flag") {
		t.Fatalf("an undefined web flag must fail with \"flag provided but not defined\" naming it, got %v", err)
	}
}
