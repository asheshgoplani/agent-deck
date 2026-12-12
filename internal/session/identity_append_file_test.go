package session

import (
	"bytes"
	"crypto/rand"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

func TestIdentityAppendFile_InlineBudgetPreservesBaseBlock(t *testing.T) {
	home := identityTestEnv(t)

	// 8100-byte file (inside the 8 KiB cap) that pushes base + append over
	// identityInlineMaxBytes (8 KiB) for SSH/sandboxed (both full and primer)
	// and local Codex launches.
	prefix := "OWNER-REMOTE-PREFIX\n"
	content := prefix + strings.Repeat("x", 8050) + "\nOWNER-REMOTE-TAIL\n"
	rulesPath := filepath.Join(home, "remote-rules.md")
	if err := os.WriteFile(rulesPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write remote rules: %v", err)
	}
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/remote-rules.md\"\n")

	var buf bytes.Buffer
	origLog := sessionLog
	sessionLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { sessionLog = origLog })

	for _, tc := range []struct {
		name string
		inst *Instance
	}{
		{"ssh claude full", func() *Instance { i := identityTestInstance("claude"); i.SSHHost = "remote.example"; return i }()},
		{"ssh claude primer", func() *Instance {
			i := identityTestInstance("claude")
			i.SSHHost = "remote.example"
			i.ContextLevel = ContextLevelPrimer
			return i
		}()},
		{"ssh codex full", func() *Instance { i := identityTestInstance("codex"); i.SSHHost = "remote.example"; return i }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, ok := tc.inst.identityRemoteText()
			if !ok {
				t.Fatalf("%s: identityRemoteText returned ok=false (base identity block was silently dropped!)", tc.name)
			}
			if !strings.Contains(text, "- session id: abc12345-1700000000") {
				t.Fatalf("%s: base identity block missing:\n%s", tc.name, text)
			}
			if !strings.Contains(text, "identity_append_file") || (!strings.Contains(text, "truncated") && !strings.Contains(text, "omitted")) {
				t.Fatalf("%s: expected clear inline truncation/omission note for identity_append_file:\n%s", tc.name, text)
			}
			if !utf8.ValidString(text) {
				t.Fatalf("%s: trimmed block is not valid UTF-8", tc.name)
			}
		})
	}

	// Local Codex must also stay inside the inline budget rather than pushing
	// an oversized -c developer_instructions past identityInlineMaxBytes.
	t.Run("local codex respects inline budget", func(t *testing.T) {
		codexInst := identityTestInstance("codex")
		val, ok := codexInst.codexIdentityOverride(filepath.Join(home, ".codex"), "/tmp/proj")
		if !ok {
			t.Fatal("local codex override returned ok=false")
		}
		if len(val) > identityInlineMaxBytes {
			t.Fatalf("local codex override len = %d, exceeds inline budget %d", len(val), identityInlineMaxBytes)
		}
		if !strings.Contains(val, "abc12345-1700000000") {
			t.Fatalf("local codex override lost base identity block")
		}
	})

	if !strings.Contains(buf.String(), "identity_append_file_inline_") {
		t.Fatalf("expected structured warning when trimming/omitting identity_append_file for inline budget; logs:\n%s", buf.String())
	}
}

func TestIdentityAppendFile_RejectsRelativePathAndEnvVars(t *testing.T) {
	home := identityTestEnv(t)

	// Each run needs fresh path keys because warnings are once per process
	// per path, even when the test repeats under -count.
	suffix := rand.Text()
	relPath := "rules-" + suffix + ".md"
	envKey := "TEST_APPEND_RULES_PATH_" + suffix
	workDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	const relMarker = "RELATIVE-CWD-RULE-MUST-NOT-LOAD"
	if err := os.WriteFile(filepath.Join(workDir, relPath), []byte(relMarker+"\n"), 0o600); err != nil {
		t.Fatalf("write cwd rules.md: %v", err)
	}

	var buf bytes.Buffer
	origLog := sessionLog
	sessionLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { sessionLog = origLog })

	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \""+relPath+"\"\n")
	inst := identityTestInstance("claude")
	got := inst.BuildIdentityPrompt()
	if strings.Contains(got, relMarker) {
		t.Fatalf("relative identity_append_file must not be read from cwd:\n%s", got)
	}
	if !strings.Contains(buf.String(), "identity_append_file_unreadable") {
		t.Fatalf("expected warning for relative path; logs:\n%s", buf.String())
	}

	// Environment variable references must NOT be expanded.
	const envMarker = "ENV-EXPANDED-RULE-MUST-NOT-LOAD"
	envFile := filepath.Join(home, "env-rules.md")
	if err := os.WriteFile(envFile, []byte(envMarker+"\n"), 0o600); err != nil {
		t.Fatalf("write env-rules.md: %v", err)
	}
	t.Setenv(envKey, envFile)
	buf.Reset()
	writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"$"+envKey+"\"\n")
	got = inst.BuildIdentityPrompt()
	if strings.Contains(got, envMarker) {
		t.Fatalf("identity_append_file must not expand environment variables:\n%s", got)
	}
	if !strings.Contains(buf.String(), "identity_append_file_unreadable") {
		t.Fatalf("expected warning for unexpanded env var path; logs:\n%s", buf.String())
	}
}

func TestIdentityAppendFile_RejectsBinaryInvalidUTF8AndNonRegular(t *testing.T) {
	home := identityTestEnv(t)
	inst := identityTestInstance("claude")

	var buf bytes.Buffer
	origLog := sessionLog
	sessionLog = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { sessionLog = origLog })

	t.Run("NUL byte rejected", func(t *testing.T) {
		buf.Reset()
		p := filepath.Join(home, "binary-nul.md")
		if err := os.WriteFile(p, []byte("NUL-MARKER\x00secret"), 0o600); err != nil {
			t.Fatalf("write binary file: %v", err)
		}
		writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/binary-nul.md\"\n")
		got := inst.BuildIdentityPrompt()
		if strings.Contains(got, "NUL-MARKER") {
			t.Fatalf("file containing NUL byte must be rejected:\n%s", got)
		}
		if !strings.Contains(buf.String(), "not UTF-8 text") {
			t.Fatalf("expected not UTF-8 text warning; logs:\n%s", buf.String())
		}
	})

	t.Run("invalid UTF-8 rejected", func(t *testing.T) {
		buf.Reset()
		p := filepath.Join(home, "invalid-utf8.md")
		if err := os.WriteFile(p, []byte{0xff, 0xfe, 'B', 'A', 'D', 'U', 'T', 'F', '8'}, 0o600); err != nil {
			t.Fatalf("write invalid utf8 file: %v", err)
		}
		writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \"~/invalid-utf8.md\"\n")
		got := inst.BuildIdentityPrompt()
		if strings.Contains(got, "BADUTF8") {
			t.Fatalf("invalid UTF-8 file must be rejected:\n%s", got)
		}
		if !strings.Contains(buf.String(), "not UTF-8 text") {
			t.Fatalf("expected not UTF-8 text warning; logs:\n%s", buf.String())
		}
	})

	t.Run("FIFO and /dev/zero skipped without blocking", func(t *testing.T) {
		fifo := filepath.Join(home, "rules.fifo")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		// Stat follows the link to the device while the warning key stays
		// local to this test's temporary home.
		zero := filepath.Join(home, "zero")
		if err := os.Symlink("/dev/zero", zero); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name string
			path string
		}{
			{"fifo", fifo},
			{"devzero", zero},
		} {
			buf.Reset()
			writeIdentityAppendConfig(t, "[launch]\nidentity_append_file = \""+tc.path+"\"\n")
			start := time.Now()
			_, _, ok := inst.ensureIdentityFile()
			elapsed := time.Since(start)
			if !ok {
				t.Fatalf("%s: non-regular identity_append_file must never fail launch", tc.name)
			}
			if elapsed > time.Second {
				t.Fatalf("%s: took %s (possible blocking open)", tc.name, elapsed)
			}
			if !strings.Contains(buf.String(), "not a regular file") {
				t.Fatalf("%s: expected 'not a regular file' warning; logs:\n%s", tc.name, buf.String())
			}
		}
	})
}
