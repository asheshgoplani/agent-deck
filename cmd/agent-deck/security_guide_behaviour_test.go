package main

import (
	"os"
	"os/exec"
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
		{[]string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"}, "StrictHostKeyChecking yes"},
	} {
		name := "guide-hostkey-" + map[bool]string{true: "none", false: "pinned"}[tc.keys == nil]
		cfgPath, err := provider.WriteSandboxFiles(name, &provider.Sandbox{ID: "x", Host: "127.0.0.1", Port: 2222, User: "me", Auth: provider.Auth{Type: "agent"}, HostKeys: tc.keys})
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

// Only --read-only stops terminal input in the web UI. [web] mutations_enabled
// = false blocks create/edit/delete calls but leaves typing into sessions on,
// so the guide must not present it as a watch-only mode.
func TestSecurityGuide_ReadOnlyVersusMutationsEnabled(t *testing.T) {
	if resolveMutationsEnabled(true) {
		t.Fatal("--read-only must also turn web mutations off")
	}
	opts, err := parseWebCommandOptions([]string{"--read-only"})
	if err != nil || !opts.readOnly {
		t.Fatalf("--read-only must set the web read-only option, got %+v, %v", opts, err)
	}

	md := securityGuideRepoFile(t, securityGuideRel)
	noInput := regexp.MustCompile(`(?i)\bno input\b|\bwatch\b|\bread-only\b`)
	sawMutations, sawStillType := false, false
	for _, p := range securityGuideParagraphs(md) {
		if !strings.Contains(p, "mutations_enabled") {
			continue
		}
		sawMutations = true
		withoutFlag := strings.ReplaceAll(p, "`--read-only`", "")
		if noInput.MatchString(withoutFlag) {
			t.Errorf("guide presents [web] mutations_enabled = false as a no-input or watch-only mode, but terminal input still works with it: %q", p)
		}
		if strings.Contains(p, "still type") {
			sawStillType = true
		}
	}
	if !sawMutations {
		t.Error("guide must explain what [web] mutations_enabled = false does and does not block")
	}
	if !sawStillType {
		t.Error("guide must say that with [web] mutations_enabled = false you can still type into sessions")
	}
}

// The token-file check refuses any group or other permission bit, not only the
// read bits, so the guide must not narrow it to "readable".
func TestSecurityGuide_TokenFileModeWording(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "web-token")
	writeModeFixture(t, p, "0123456789abcdef0123456789abcdef", 0o620) // group-writable, not group-readable
	if _, err := resolveWebToken("", p); err == nil || !strings.Contains(err.Error(), "group- or world-accessible") {
		t.Fatalf("a 0620 token file must be refused as group- or world-accessible, got %v", err)
	}
	md := securityGuideRepoFile(t, securityGuideRel)
	if strings.Contains(md, "group- or world-readable") {
		t.Error("guide says the token file is refused when group- or world-readable; the code refuses any group or other permission bit (say group- or world-accessible)")
	}
	if !strings.Contains(md, "group- or world-accessible") {
		t.Error("guide must say a group- or world-accessible token file is refused")
	}
}

// agent-deck also keeps a hook on the tmux server; the guide must show how to
// check and remove it alongside the agent tool hooks.
func TestSecurityGuide_MentionsTmuxHooks(t *testing.T) {
	md := securityGuideRepoFile(t, securityGuideRel)
	blocks, prose := splitMarkdown(md)
	have := map[string]bool{}
	for _, l := range securityGuideCommandLines(blocks, prose) {
		have[l] = true
	}
	for _, want := range []string{"agent-deck tmux-hooks status", "agent-deck tmux-hooks uninstall"} {
		if !have[want] {
			t.Errorf("guide must show %q", want)
		}
	}
}

// The bare-flag check in TestSecurityGuide_WebCommandsParse only sees inline
// code spans that hold nothing but a flag. Flags of other commands appear in
// shell blocks or in full command spans, so the check never treats them as
// web flags, and --token (named in the "do not use it" warning) is a real web
// flag.
func TestSecurityGuide_BareFlagScanSeesOnlyWebFlags(t *testing.T) {
	_, prose := splitMarkdown(securityGuideRepoFile(t, securityGuideRel))
	bare := map[string]bool{}
	for _, m := range mdInlineCodeRe.FindAllStringSubmatch(prose, -1) {
		if regexp.MustCompile(`^--[a-z][a-z-]*$`).MatchString(m[1]) {
			bare[m[1]] = true
		}
	}
	if !bare["--token"] {
		t.Fatal("expected the guide's warning to name `--token` as a bare flag")
	}
	if _, err := parseWebCommandOptions([]string{"--token", "x"}); err != nil {
		t.Fatalf("--token must be a web flag: %v", err)
	}
	for _, other := range []string{"--uninstall-timer", "--timer-status", "--trust-folder", "--check"} {
		if bare[other] {
			t.Errorf("%s belongs to another command but appears as a bare flag span the web check would scan", other)
		}
	}
}

// securityGuideShellBlock returns the body of the first bash block that
// contains marker, and the prose paragraph that follows it.
func securityGuideShellBlock(t *testing.T, md, marker string) (body, after string) {
	t.Helper()
	lines := strings.Split(md, "\n")
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "```bash" {
			continue
		}
		j := i + 1
		for j < len(lines) && strings.TrimSpace(lines[j]) != "```" {
			j++
		}
		b := strings.Join(lines[i+1:j], "\n")
		if !strings.Contains(b, marker) {
			i = j
			continue
		}
		k := j + 1
		for k < len(lines) && strings.TrimSpace(lines[k]) == "" {
			k++
		}
		var para []string
		for ; k < len(lines) && strings.TrimSpace(lines[k]) != ""; k++ {
			para = append(para, strings.TrimSpace(lines[k]))
		}
		return b, strings.Join(para, " ")
	}
	t.Fatalf("no bash block in the guide contains %q", marker)
	return "", ""
}

const (
	securityGuideTokenMarker = "install -m 600 /dev/null ~/.config/agent-deck/web-token"
	securityGuideChmodMarker = "chmod 700 ~/.config/agent-deck"
	securityGuideMkdirLine   = "install -d -m 700 ~/.config/agent-deck"
)

// runGuideShellLine runs one guide line with bash in a throwaway HOME.
func runGuideShellLine(t *testing.T, home, pathDir, line string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "-e", "-c", line)
	cmd.Env = []string{"HOME=" + home, "PATH=" + pathDir + string(os.PathListSeparator) + os.Getenv("PATH"), "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s has mode %#o, want %#o", path, got, want)
	}
}

// A new user, or one on an older install that keeps everything in
// ~/.agent-deck, has no ~/.config/agent-deck yet. The guide's token recipe and
// its "Check and fix modes" block must still work when pasted as written, so
// both must create the folder (0700) before they use it.
func TestSecurityGuide_ShellRecipesWorkWithoutConfigFolder(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	md := securityGuideRepoFile(t, securityGuideRel)

	// Stub openssl only when the host has none, so the recipe always runs.
	stubDir := t.TempDir()
	if _, err := exec.LookPath("openssl"); err != nil {
		writeModeFixture(t, filepath.Join(stubDir, "openssl"), "#!/bin/sh\necho 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", 0o755)
	}

	t.Run("token recipe", func(t *testing.T) {
		body, _ := securityGuideShellBlock(t, md, securityGuideTokenMarker)
		home := t.TempDir()
		var script []string
		for _, l := range strings.Split(body, "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "agent-deck ") {
				script = append(script, l)
			}
		}
		if out, err := runGuideShellLine(t, home, stubDir, strings.Join(script, "\n")); err != nil {
			t.Fatalf("token recipe fails in a HOME with no ~/.config/agent-deck: %v\n%s", err, out)
		}
		assertMode(t, filepath.Join(home, ".config", "agent-deck"), 0o700)
		assertMode(t, filepath.Join(home, ".config", "agent-deck", "web-token"), 0o600)
		if tok, err := os.ReadFile(filepath.Join(home, ".config", "agent-deck", "web-token")); err != nil || len(tok) == 0 {
			t.Errorf("token recipe left an empty or missing web-token (%v)", err)
		}
	})

	t.Run("chmod block", func(t *testing.T) {
		body, _ := securityGuideShellBlock(t, md, securityGuideChmodMarker)
		var lines []string
		for _, l := range strings.Split(body, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, l)
			}
		}
		if len(lines) == 0 || lines[0] != securityGuideMkdirLine {
			t.Errorf("the chmod block must start with %q", securityGuideMkdirLine)
		}
		home := t.TempDir()
		data := filepath.Join(home, ".local", "share", "agent-deck")
		if err := os.MkdirAll(data, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(data, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			out, err := runGuideShellLine(t, home, stubDir, l)
			// Lines that name files need those files; the folder lines must
			// work on any install.
			if strings.Contains(l, "config.toml") || strings.Contains(l, "web-token") {
				continue
			}
			if err != nil {
				t.Errorf("%q fails in a HOME with no ~/.config/agent-deck: %v\n%s", l, err, out)
			}
		}
		assertMode(t, filepath.Join(home, ".config", "agent-deck"), 0o700)
		assertMode(t, data, 0o700)
	})
}

// Older installs keep config in ~/.agent-deck; right after each recipe the
// guide must say so and that the same steps apply there.
func TestSecurityGuide_RecipesNameOlderInstallFolder(t *testing.T) {
	md := securityGuideRepoFile(t, securityGuideRel)
	for _, marker := range []string{securityGuideTokenMarker, securityGuideChmodMarker} {
		body, after := securityGuideShellBlock(t, md, marker)
		if !strings.Contains(body, securityGuideMkdirLine) {
			t.Errorf("block with %q must create the folder with %q", marker, securityGuideMkdirLine)
		}
		if !strings.Contains(after, "older install") || !strings.Contains(after, "`~/.agent-deck`") || !strings.Contains(after, "same steps") {
			t.Errorf("paragraph after the block with %q must say older installs use `~/.agent-deck` with the same steps, got %q", marker, after)
		}
	}
}
