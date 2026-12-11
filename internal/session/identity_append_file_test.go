package session

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeIdentityAppendConfig(t *testing.T, tomlBody string) {
	t.Helper()
	cfgPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(cfgPath, []byte(tomlBody), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	ClearUserConfigCache()
}

func TestIdentityAppendFile_Appended(t *testing.T) {
	home := identityTestEnv(t)

	// Include shell metacharacters (must stay plain text, never expanded) and
	// ANSI/control characters (must be stripped).
	rulesPath := filepath.Join(home, "owner-rules.md")
	rawRules := "Owner rules:\n- Pages for the owner: agent-deck open <file>\n- Literal shell: $(echo should-not-run) `uname` 'single' \"double\"\n- Clean:\x1b[31m red\x1b[0m\x07\n"
	if err := os.WriteFile(rulesPath, []byte(rawRules), 0o600); err != nil {
		t.Fatalf("write rules file: %v", err)
	}

	// Use ~/... to prove tilde expansion works.
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/owner-rules.md\"\n")

	inst := identityTestInstance("claude")
	for _, tc := range []struct {
		name string
		got  string
	}{
		{"full", inst.BuildIdentityPrompt()},
		{"primer", inst.BuildPrimerPrompt()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.got, "Pages for the owner: agent-deck open <file>") {
				t.Fatalf("%s block missing appended owner rules:\n%s", tc.name, tc.got)
			}
			if !strings.Contains(tc.got, "$(echo should-not-run) `uname` 'single' \"double\"") {
				t.Fatalf("%s block did not preserve plain-text shell metacharacters:\n%s", tc.name, tc.got)
			}
			if strings.Contains(tc.got, "\x1b") || strings.Contains(tc.got, "\x07") {
				t.Fatalf("%s block must strip control characters:\n%q", tc.name, tc.got)
			}
		})
	}

	// Written identity file must carry the appended text and use 0600 permissions.
	_, file, ok := inst.ensureIdentityFile()
	if !ok {
		t.Fatal("ensureIdentityFile returned ok=false")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read identity file: %v", err)
	}
	if !strings.Contains(string(data), "Pages for the owner: agent-deck open <file>") {
		t.Fatalf("identity file missing appended text:\n%s", string(data))
	}
	st, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat identity file: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("identity file perm = %o, want 0600 when identity_append_file is configured", st.Mode().Perm())
	}

	// Config schema exposes launch.identity_append_file.
	key, ok := LookupConfigKey("launch.identity_append_file")
	if !ok {
		t.Fatal("launch.identity_append_file missing from config schema")
	}
	cfg, err := LoadUserConfig()
	if err != nil {
		t.Fatalf("LoadUserConfig: %v", err)
	}
	if got := key.Get(cfg); got != "~/owner-rules.md" {
		t.Fatalf("launch.identity_append_file Get = %v, want ~/owner-rules.md", got)
	}
	key.Set(cfg, "/tmp/other.md")
	if got := key.Get(cfg); got != "/tmp/other.md" {
		t.Fatalf("launch.identity_append_file after Set = %v, want /tmp/other.md", got)
	}
}

func TestIdentityAppendFile_MissingWarnsOnceAndSkips(t *testing.T) {
	home := identityTestEnv(t)
	missingPath := filepath.Join(home, "does-not-exist-rules.md")
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/does-not-exist-rules.md\"\n")

	var buf bytes.Buffer
	origLog := sessionLog
	sessionLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { sessionLog = origLog })

	inst := identityTestInstance("claude")
	// Call multiple times: must never fail launch, and must warn only once.
	for n := 0; n < 3; n++ {
		_, file, ok := inst.ensureIdentityFile()
		if !ok {
			t.Fatalf("call %d: missing identity_append_file must never fail launch", n)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read identity file: %v", err)
		}
		if !strings.Contains(string(raw), "- session id: abc12345-1700000000") {
			t.Fatalf("call %d: identity block corrupted:\n%s", n, string(raw))
		}
	}

	warnings := strings.Count(buf.String(), "identity_append_file_unreadable")
	if warnings != 1 {
		t.Fatalf("expected exactly 1 warning for missing %s, got %d; logs:\n%s", missingPath, warnings, buf.String())
	}

	// Non-regular file (directory) must also warn once and skip.
	dirPath := filepath.Join(home, "rules-dir")
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	buf.Reset()
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/rules-dir\"\n")
	for n := 0; n < 2; n++ {
		if _, _, ok := inst.ensureIdentityFile(); !ok {
			t.Fatalf("call %d: directory identity_append_file must never fail launch", n)
		}
	}
	dirWarnings := strings.Count(buf.String(), "identity_append_file_unreadable")
	if dirWarnings != 1 {
		t.Fatalf("expected exactly 1 warning for directory %s, got %d; logs:\n%s", dirPath, dirWarnings, buf.String())
	}
}

func TestIdentityAppendFile_OversizeTruncatesWithNote(t *testing.T) {
	home := identityTestEnv(t)

	// Build a file > 8 KiB with a multi-byte UTF-8 rune ("€" = 3 bytes) straddling
	// the 8192-byte cap and a distinctive sentinel past the cap.
	prefix := "BEGIN-OWNER-RULES\n"
	fillLen := (8 << 10) - len(prefix) - 1 // leaves 1 byte before 8192 for the 3-byte €
	content := prefix + strings.Repeat("a", fillLen) + "€" + strings.Repeat("b", 2048) + "\nTAIL-MUST-NOT-APPEAR\n"

	rulesPath := filepath.Join(home, "huge-rules.md")
	if err := os.WriteFile(rulesPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write huge rules: %v", err)
	}
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/huge-rules.md\"\n")

	inst := identityTestInstance("claude")
	got := inst.BuildIdentityPrompt()
	if !strings.Contains(got, "BEGIN-OWNER-RULES") {
		t.Fatalf("expected prefix of oversize file to be appended:\n%s", got[:min(len(got), 500)])
	}
	if strings.Contains(got, "TAIL-MUST-NOT-APPEAR") {
		t.Fatal("bytes past the 8 KiB cap must not appear in the identity block")
	}
	if !strings.Contains(got, "truncated") || !strings.Contains(got, "8 KiB") {
		t.Fatalf("oversize identity_append_file must include a truncation note mentioning 8 KiB")
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated identity block must remain valid UTF-8")
	}
}

func TestIdentityAppendFile_InjectIdentityFalseDisablesIt(t *testing.T) {
	home := identityTestEnv(t)
	rulesPath := filepath.Join(home, "owner-rules.md")
	const marker = "OWNER-RULE-SHOULD-NOT-APPEAR-WHEN-DISABLED"
	if err := os.WriteFile(rulesPath, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatalf("write rules: %v", err)
	}

	// Positive baseline: with inject_identity enabled (default), the file IS written.
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/owner-rules.md\"\n")
	inst := identityTestInstance("claude")
	_, file, ok := inst.ensureIdentityFile()
	if !ok {
		t.Fatal("baseline: ensureIdentityFile returned ok=false")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("baseline read identity file: %v", err)
	}
	if !strings.Contains(string(raw), marker) {
		t.Fatalf("baseline: expected %q in identity file", marker)
	}

	// With inject_identity = false, no identity block is injected at all.
	writeIdentityAppendConfig(t, "[launch]\ninject_identity = false\nidentity_append_file = \"~/owner-rules.md\"\n")
	if _, _, ok := inst.ensureIdentityFile(); ok {
		t.Fatal("inject_identity=false must not write an identity file")
	}
	if flag := inst.claudeIdentityFlag(); flag != "" {
		t.Fatalf("inject_identity=false claude flag = %q, want empty", flag)
	}
	if env := inst.identityEnvExport(); env != "" {
		t.Fatalf("inject_identity=false env export = %q, want empty", env)
	}
	if text, _ := inst.InstructionsFilesReport(); text != "" {
		t.Fatalf("inject_identity=false InstructionsFilesReport text = %q, want empty", text)
	}

	// Same for SSH remote session.
	sshInst := identityTestInstance("claude")
	sshInst.SSHHost = "remote.example"
	if text, ok := sshInst.identityRemoteText(); ok || text != "" {
		t.Fatalf("inject_identity=false remote text = (%q, %v), want empty/false", text, ok)
	}
}

func TestIdentityAppendFile_LocalHostOnlyForRemoteSession(t *testing.T) {
	home := identityTestEnv(t)
	const marker = "LOCAL-CONTROLLER-OWNER-RULE"
	rulesPath := filepath.Join(home, "local-rules.md")
	if err := os.WriteFile(rulesPath, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatalf("write local rules: %v", err)
	}
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/local-rules.md\"\n")

	sshInst := identityTestInstance("claude")
	sshInst.SSHHost = "remote.example"
	text, ok := sshInst.identityRemoteText()
	if !ok {
		t.Fatal("expected identityRemoteText ok=true for SSH session with small local append file")
	}
	if !strings.Contains(text, marker) {
		t.Fatalf("SSH session identity block must carry locally-read identity_append_file:\n%s", text)
	}
}
