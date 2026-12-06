package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Secrets: a value stored with the secret store and referred to as
// "secret:NAME" must reach the session's process and nothing else: not the
// pane command line (argv of tmux / bash), logs, pane warnings or errors.

// secretsUseConfig points the cached user config at cfg (file backend unless
// cfg says otherwise) with an isolated HOME, and returns the profile's store.
func secretsUseConfig(t *testing.T, cfg *UserConfig) *SecretStore {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	if cfg == nil {
		cfg = &UserConfig{}
	}
	if cfg.Secrets.Backend == "" {
		cfg.Secrets.Backend = SecretBackendFile
	}
	if cfg.MCPs == nil {
		cfg.MCPs = map[string]MCPDef{}
	}
	userConfigCacheMu.Lock()
	orig := userConfigCache
	userConfigCache = cfg
	userConfigCacheMu.Unlock()
	t.Cleanup(func() {
		userConfigCacheMu.Lock()
		userConfigCache = orig
		userConfigCacheMu.Unlock()
	})
	store, err := OpenConfiguredSecretStore(resolvedProcessProfile())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return store
}

// secretsRequireNoCopyOnDisk fails when any file under HOME or the
// agent-deck data dir, other than the store's own values file, holds value.
func secretsRequireNoCopyOnDisk(t *testing.T, store *SecretStore, value string) {
	t.Helper()
	runtimeDir, err := runtimeDataPath("")
	if err != nil {
		t.Fatalf("runtimeDataPath: %v", err)
	}
	roots := []string{os.Getenv("HOME"), filepath.Dir(filepath.Clean(runtimeDir))}
	storeFile := filepath.Join(store.dir, secretsValuesFile)
	scanned := 0
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() || path == storeFile {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			scanned++
			if strings.Contains(string(b), value) {
				t.Errorf("a copy of the secret is left on disk: %s", path)
			}
			return nil
		})
	}
	if scanned == 0 {
		t.Errorf("scanned no files under %v", roots)
	}
}

func secretsSet(t *testing.T, store *SecretStore, name, value string) {
	t.Helper()
	if err := store.Set(name, []byte(value)); err != nil {
		t.Fatalf("store.Set(%s): %v", name, err)
	}
}

func TestSecretStore_FileRoundTripAndModes(t *testing.T) {
	store := secretsUseConfig(t, nil)
	const value = "sk-roundtrip-VALUE 'q' $HOME\nline2"
	secretsSet(t, store, "openai", value)
	secretsSet(t, store, "other.key-2", "v2")

	got, err := store.Get("openai")
	if err != nil || string(got) != value {
		t.Fatalf("Get = %q, %v; want the stored value", got, err)
	}
	infos, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(infos) != 2 || infos[0].Name != "openai" || infos[1].Name != "other.key-2" || infos[0].Backend != SecretBackendFile {
		t.Fatalf("List = %+v", infos)
	}

	// Overwrite, then delete.
	secretsSet(t, store, "openai", "rotated")
	if got, _ := store.Get("openai"); string(got) != "rotated" {
		t.Fatalf("after rotate Get = %q", got)
	}
	if err := store.Delete("openai"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get("openai"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("Get after Delete err = %v, want ErrSecretNotFound", err)
	}
	if err := store.Delete("openai"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("second Delete err = %v, want ErrSecretNotFound", err)
	}

	dirInfo, err := os.Stat(store.dir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("secrets dir mode = %v (%v), want 0700", dirInfo.Mode().Perm(), err)
	}
	for _, f := range []string{secretsIndexFile, secretsValuesFile} {
		fi, err := os.Stat(filepath.Join(store.dir, f))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v (%v), want 0600", f, fi.Mode().Perm(), err)
		}
	}
	idx, _ := os.ReadFile(filepath.Join(store.dir, secretsIndexFile))
	if strings.Contains(string(idx), "rotated") || strings.Contains(string(idx), "v2") {
		t.Fatalf("index file holds a value:\n%s", idx)
	}
}

func TestSecretStore_RefusesLooseOrSymlinkedFiles(t *testing.T) {
	store := secretsUseConfig(t, nil)
	secretsSet(t, store, "k", "value-loose")
	values := filepath.Join(store.dir, secretsValuesFile)

	if err := os.Chmod(values, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := store.Get("k")
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("Get with a 0644 values file: err = %v, want a refusal", err)
	}
	if strings.Contains(err.Error(), "value-loose") {
		t.Fatalf("error quotes the value: %v", err)
	}
	if err := os.Chmod(values, 0o600); err != nil {
		t.Fatal(err)
	}

	// A symlinked values file is refused for reads and writes.
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.Rename(values, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, values); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("k"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("Get through a symlink: err = %v, want a refusal", err)
	}
	if err := store.Set("k2", []byte("x")); err == nil {
		t.Fatalf("Set through a symlinked values file succeeded")
	}

	// A corrupt file's error must not quote its content.
	if err := os.Remove(values); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, []byte(`{"k": "value-corrupt`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("k"); err == nil || strings.Contains(err.Error(), "value-corrupt") {
		t.Fatalf("corrupt values file: err = %v, want a refusal that does not quote the file", err)
	}
}

func TestSecretStore_Validation(t *testing.T) {
	store := secretsUseConfig(t, nil)
	for _, name := range []string{"", ".hidden", "-x", "a b", "a/b", "a$(x)", "a'b", strings.Repeat("a", 65), "ü"} {
		if err := store.Set(name, []byte("v")); err == nil {
			t.Errorf("Set(%q) accepted an invalid name", name)
		}
	}
	for _, name := range []string{"a", "OPENAI", "gh_token.deck-1", strings.Repeat("a", 64)} {
		if err := ValidateSecretName(name); err != nil {
			t.Errorf("ValidateSecretName(%q) = %v", name, err)
		}
	}
	for _, v := range [][]byte{nil, {}, []byte("a\x00b"), make([]byte, secretValueMaxBytes+1)} {
		if err := store.Set("ok", v); err == nil {
			t.Errorf("Set accepted an invalid value of %d bytes", len(v))
		}
	}
	if _, err := OpenSecretStore("x", "vault9"); err == nil {
		t.Errorf("unknown backend accepted")
	}
}

// secretsFakeCLI puts fake `security` and `secret-tool` on PATH. Each logs
// its argv to argv.log; values live in files under dir.
func secretsFakeCLI(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available for the fake keychain CLIs")
	}
	dir := t.TempDir()
	security := `#!/usr/bin/env python3
import os, sys, binascii, shlex
d = os.environ["FAKE_KEYCHAIN_DIR"]
open(os.path.join(d, "argv.log"), "a").write(" ".join(sys.argv[1:]) + "\n")
def path(svc, acct): return os.path.join(d, "kc-" + svc.replace(":", "_") + "-" + acct)
def opt(args, flag):
    return args[args.index(flag) + 1] if flag in args else None
if sys.argv[1] == "-i":
    for line in sys.stdin:
        # Like security.c: interactive lines go into a 4096-byte buffer.
        if len(line) > 4095:
            sys.stderr.write("security: line too long, command error\n")
            continue
        a = shlex.split(line)
        if a and a[0] == "add-generic-password":
            data = binascii.unhexlify(opt(a, "-X")) if "-X" in a else opt(a, "-w").encode()
            open(path(opt(a, "-s"), opt(a, "-a")), "wb").write(data)
    sys.exit(0)
a = sys.argv[1:]
p = path(opt(a, "-s"), opt(a, "-a"))
if a[0] == "find-generic-password":
    if not os.path.exists(p): sys.exit(44)
    sys.stdout.write(open(p).read() + "\n"); sys.exit(0)
if a[0] == "delete-generic-password":
    if not os.path.exists(p): sys.exit(44)
    os.remove(p); sys.exit(0)
sys.exit(2)
`
	secretTool := `#!/usr/bin/env python3
import os, sys
d = os.environ["FAKE_KEYCHAIN_DIR"]
open(os.path.join(d, "argv.log"), "a").write(" ".join(sys.argv[1:]) + "\n")
a = sys.argv[1:]
attrs = [x for x in a[1:] if not x.startswith("--label")]
p = os.path.join(d, "ss-" + "-".join(attrs))
if a[0] == "store":
    open(p, "w").write(sys.stdin.read()); sys.exit(0)
if a[0] == "lookup":
    if not os.path.exists(p): sys.exit(1)
    sys.stdout.write(open(p).read()); sys.exit(0)
if a[0] == "clear":
    if os.path.exists(p): os.remove(p)
    sys.exit(0)
sys.exit(2)
`
	for name, body := range map[string]string{"security": security, "secret-tool": secretTool} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_KEYCHAIN_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestSecretStore_KeychainBackendsKeepValueOffArgv(t *testing.T) {
	for _, backend := range []string{SecretBackendKeychain, SecretBackendLibsecret} {
		t.Run(backend, func(t *testing.T) {
			fake := secretsFakeCLI(t)
			store := secretsUseConfig(t, &UserConfig{Secrets: SecretsSettings{Backend: backend}})
			if store.Backend() != backend {
				t.Fatalf("backend = %s, want %s", store.Backend(), backend)
			}
			const value = "kc-VALUE-\"quoted\" 'x' $(id)"
			secretsSet(t, store, "anthropic", value)
			got, err := store.Get("anthropic")
			if err != nil || string(got) != value {
				t.Fatalf("Get = %q, %v", got, err)
			}
			// A printable value that looks like hex must come back as typed.
			secretsSet(t, store, "hexlike", "0a0b0c")
			if got, err := store.Get("hexlike"); err != nil || string(got) != "0a0b0c" {
				t.Fatalf("hex-looking value: Get = %q, %v", got, err)
			}
			if err := store.Delete("hexlike"); err != nil {
				t.Fatalf("Delete hexlike: %v", err)
			}
			infos, _ := store.List()
			if len(infos) != 1 || infos[0].Backend != backend {
				t.Fatalf("List = %+v", infos)
			}
			if _, err := os.Stat(filepath.Join(store.dir, secretsValuesFile)); !os.IsNotExist(err) {
				t.Errorf("keychain backend also wrote the plaintext values file (err %v)", err)
			}
			if err := store.Delete("anthropic"); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if _, err := store.Get("anthropic"); !errors.Is(err, ErrSecretNotFound) {
				t.Fatalf("Get after Delete err = %v", err)
			}
			argv, _ := os.ReadFile(filepath.Join(fake, "argv.log"))
			if len(argv) == 0 {
				t.Fatalf("fake %s never ran", backend)
			}
			if strings.Contains(string(argv), "kc-VALUE") || strings.Contains(string(argv), fmt.Sprintf("%x", value)) {
				t.Fatalf("the value reached the keychain CLI's argv:\n%s", argv)
			}
		})
	}
}

func TestSecretStore_KeychainLargeValueAndExternalDelete(t *testing.T) {
	fake := secretsFakeCLI(t)
	store := secretsUseConfig(t, &UserConfig{Secrets: SecretsSettings{Backend: SecretBackendKeychain}})

	// Fits one `security -i` line (about 2n bytes): stays in the keychain.
	mid := strings.Repeat("M", 1500)
	secretsSet(t, store, "jwt", mid)
	if got, err := store.Get("jwt"); err != nil || string(got) != mid {
		t.Fatalf("1500-byte keychain value round trip failed: %v", err)
	}
	if infos, _ := store.List(); len(infos) != 1 || infos[0].Backend != SecretBackendKeychain {
		t.Fatalf("1500-byte value backend = %+v, want keychain", infos)
	}
	if err := store.Delete("jwt"); err != nil {
		t.Fatal(err)
	}
	// Too long for one `security -i` line: kept in the file store instead.
	big := strings.Repeat("J", 2100)
	secretsSet(t, store, "sa-json", big)
	infos, _ := store.List()
	if len(infos) != 1 || infos[0].Backend != SecretBackendFile {
		t.Fatalf("large value backend = %+v, want file", infos)
	}
	if got, err := store.Get("sa-json"); err != nil || string(got) != big {
		t.Fatalf("large value round trip failed: %v", err)
	}

	// An item made by hand (no agent-deck encoding) keeps its exact bytes,
	// trailing spaces included.
	secretsSet(t, store, "handmade", "placeholder")
	hm, _ := filepath.Glob(filepath.Join(fake, "kc-*-handmade"))
	if len(hm) != 1 {
		t.Fatalf("fake keychain item not found: %v", hm)
	}
	if err := os.WriteFile(hm[0], []byte("hand made  "), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("handmade"); err != nil || string(got) != "hand made  " {
		t.Fatalf("hand-made item = %q, %v; want its exact bytes", got, err)
	}
	if err := store.Delete("handmade"); err != nil {
		t.Fatal(err)
	}

	// An item deleted outside agent-deck can still be removed from the index.
	secretsSet(t, store, "gone", "gone-VALUE")
	items, _ := filepath.Glob(filepath.Join(fake, "kc-*-gone"))
	if len(items) != 1 {
		t.Fatalf("fake keychain item not found: %v", items)
	}
	if err := os.Remove(items[0]); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("gone"); err != nil {
		t.Fatalf("Delete of an item removed outside agent-deck: %v", err)
	}
	if infos, _ := store.List(); len(infos) != 1 {
		t.Fatalf("stale index entry kept: %+v", infos)
	}

	// A profile name that would break `security -i` input is refused.
	if _, err := OpenSecretStore("bad\"name", SecretBackendKeychain); err == nil {
		t.Fatalf("profile with a quote accepted")
	}
}

func TestSecretStore_KeychainSilentWriteFailureIsAnError(t *testing.T) {
	fake := secretsFakeCLI(t)
	// security -i that exits 0 and stores nothing (a locked keychain).
	if err := os.WriteFile(filepath.Join(fake, "security"), []byte("#!/bin/sh\ncat >/dev/null\n[ \"$1\" = \"-i\" ] && exit 0\nexit 44\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := secretsUseConfig(t, &UserConfig{Secrets: SecretsSettings{Backend: SecretBackendKeychain}})
	err := store.Set("dropped", []byte("dropped-VALUE"))
	if err == nil || !strings.Contains(err.Error(), "read back") {
		t.Fatalf("Set with a keychain that dropped the write: err = %v, want a read-back failure", err)
	}
	if infos, _ := store.List(); len(infos) != 0 {
		t.Fatalf("a failed write was recorded in the index: %+v", infos)
	}
}

func TestSecretEnv_ToolEnvRefReachesProcessNotCommandLine(t *testing.T) {
	const value = "sk-tool-SECRET 'quoted' $HOME"
	store := secretsUseConfig(t, &UserConfig{Tools: map[string]ToolDef{"sectool": {Command: "true", Env: map[string]string{
		"SEC_API_KEY": "secret:openai",
		"PLAIN_VAR":   "plain-value",
	}}}})
	secretsSet(t, store, "openai", value)
	logs := loc4CaptureLogs(t)

	inst := &Instance{ID: "sec-tool-inst", Title: "sec", Tool: "sectool", ProjectPath: t.TempDir()}
	prefix := inst.buildEnvSourceCommand()
	if strings.Contains(prefix, "sk-tool-SECRET") || strings.Contains(prefix, "secret:openai") {
		t.Fatalf("secret value or ref is in the pane command line:\n%s", prefix)
	}
	// Two builds before a run share one file, so the command is stable.
	if again := inst.buildEnvSourceCommand(); again != prefix {
		t.Errorf("command is not deterministic across builds:\n%s\n%s", prefix, again)
	}
	dir, _ := runtimeDataPath(launchEnvDirName)
	entries, _ := os.ReadDir(dir)
	if len(entries) == 0 {
		t.Fatalf("no launch env file")
	}
	for _, e := range entries {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("launch env file %s mode %v, want 0600", e.Name(), fi.Mode().Perm())
		}
	}
	out, err := exec.Command("bash", "-c", prefix+`printf '%s|%s' "$SEC_API_KEY" "$PLAIN_VAR"`).CombinedOutput()
	if err != nil || string(out) != value+"|plain-value" {
		t.Fatalf("env did not reach the process: %q (%v)", out, err)
	}
	if strings.Contains(logs.String(), "sk-tool-SECRET") {
		t.Fatalf("logs carry the secret:\n%s", logs.String())
	}
	// The file is deleted once read: the store is the only copy left.
	secretsRequireNoCopyOnDisk(t, store, value)
	// A re-run of the same command finds no file and says so; a new build
	// writes a fresh one from the store.
	rerun, _ := exec.Command("bash", "-c", prefix+`printf '[%s]' "${SEC_API_KEY-unset}"`).CombinedOutput()
	if !strings.Contains(string(rerun), "[unset]") || !strings.Contains(string(rerun), "already used") {
		t.Fatalf("re-run of a used command: %s", rerun)
	}
	if got := loc4RunPrefix(t, inst.buildEnvSourceCommand(), "SEC_API_KEY"); got != value {
		t.Fatalf("a new build did not rewrite the file from the store: got %q", got)
	}
	secretsRequireNoCopyOnDisk(t, store, value)
}

func TestSecretEnv_GroupAndRestartRefs(t *testing.T) {
	store := secretsUseConfig(t, &UserConfig{Groups: map[string]GroupSettings{
		"work": {Claude: GroupClaudeSettings{Env: map[string]string{"GROUP_KEY": "secret:grp"}}},
	}})
	secretsSet(t, store, "grp", "group-SECRET-1")
	secretsSet(t, store, "rst", "restart-SECRET-2")

	inst := &Instance{ID: "sec-grp-inst", Title: "g", Tool: "claude", GroupPath: "work", ProjectPath: t.TempDir(),
		restartEnv: map[string]string{"RESTART_KEY": "secret:rst"}}
	prefix := inst.buildEnvSourceCommand()
	for _, leaked := range []string{"group-SECRET-1", "restart-SECRET-2"} {
		if strings.Contains(prefix, leaked) {
			t.Fatalf("%s is in the command line:\n%s", leaked, prefix)
		}
	}
	out, err := exec.Command("bash", "-c", prefix+`printf '%s|%s' "$GROUP_KEY" "$RESTART_KEY"`).CombinedOutput()
	if err != nil || string(out) != "group-SECRET-1|restart-SECRET-2" {
		t.Fatalf("group / restart secrets: %q (%v)", out, err)
	}
	// `group show --resolved` (JSON) shows the ref, not the value.
	if res := ResolveGroupClaude("work"); res.Env["GROUP_KEY"] != "secret:grp" {
		t.Fatalf("ResolveGroupClaude env = %v, want the ref", res.Env)
	}
	// The restart-only path (generic resume command) resolves too.
	if p := inst.buildRestartEnvPrefix(); strings.Contains(p, "restart-SECRET-2") || loc4RunPrefix(t, p, "RESTART_KEY") != "restart-SECRET-2" {
		t.Fatalf("buildRestartEnvPrefix: %s", p)
	}
}

func TestSecretEnv_MissingSecretWarnsByName(t *testing.T) {
	secretsUseConfig(t, &UserConfig{Tools: map[string]ToolDef{"sectool": {Command: "true", Env: map[string]string{
		"MISSING_KEY": "secret:nope",
		"BAD_REF":     "secret:a$(touch PWNED)",
		"PLAIN_VAR":   "p",
	}}}})
	inst := &Instance{ID: "sec-missing-inst", Title: "m", Tool: "sectool", ProjectPath: t.TempDir()}
	prefix := inst.buildEnvSourceCommand()
	out, err := exec.Command("bash", "-c", prefix+`printf '[%s][%s][%s]' "${MISSING_KEY-unset}" "${BAD_REF-unset}" "$PLAIN_VAR"`).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	s := string(out)
	if !strings.Contains(s, "[unset][unset][p]") {
		t.Fatalf("missing / invalid refs must leave the variable unset, plain kept: %s", s)
	}
	if !strings.Contains(s, `secret "nope" not found`) || !strings.Contains(s, "secret set nope") {
		t.Fatalf("pane warning should name the secret and the fix:\n%s", s)
	}
	if strings.Contains(prefix, "touch PWNED") {
		t.Fatalf("an invalid ref name was spliced into the command:\n%s", prefix)
	}
}

func TestSecretEnv_RemoteAndSandboxRefuseSecrets(t *testing.T) {
	store := secretsUseConfig(t, &UserConfig{Tools: map[string]ToolDef{"sectool": {Command: "true", Env: map[string]string{
		"SEC_API_KEY": "secret:openai",
		"PLAIN_VAR":   "plain-remote",
	}}}})
	secretsSet(t, store, "openai", "sk-remote-SECRET")
	cases := map[string]*Instance{
		"ssh":     {ID: "sec-ssh", Title: "s", Tool: "sectool", ProjectPath: t.TempDir(), SSHHost: "example-host"},
		"sandbox": {ID: "sec-sbx", Title: "s", Tool: "sectool", ProjectPath: t.TempDir(), Sandbox: &SandboxConfig{Enabled: true}},
	}
	for name, inst := range cases {
		t.Run(name, func(t *testing.T) {
			logs := loc4CaptureLogs(t)
			prefix := inst.buildEnvSourceCommand()
			if strings.Contains(prefix, "sk-remote-SECRET") {
				t.Fatalf("%s session carries the secret inline:\n%s", name, prefix)
			}
			if !strings.Contains(prefix, "export PLAIN_VAR='plain-remote'") {
				t.Fatalf("plain env lost:\n%s", prefix)
			}
			if !strings.Contains(prefix, "secrets not applied") || !strings.Contains(prefix, "SEC_API_KEY (secret:openai)") {
				t.Fatalf("no pane warning naming the refused secret:\n%s", prefix)
			}
			if strings.Contains(logs.String(), "sk-remote-SECRET") {
				t.Fatalf("logs carry the secret:\n%s", logs.String())
			}
		})
	}
}

// Some builders put the env prelude into one command twice: the second copy
// of a source-once block must be silent, not a false "not applied" warning.
func TestSecretEnv_DoublePreludeInOneCommand(t *testing.T) {
	// A lower layer (shell env_file) sets the same key: the second copy of
	// the prelude re-runs it, and the secret must still win.
	envFile := filepath.Join(t.TempDir(), "shell.env")
	if err := os.WriteFile(envFile, []byte("export SEC_API_KEY=lower-plain\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secretsUseConfig(t, &UserConfig{
		Shell: ShellSettings{EnvFiles: []string{envFile}},
		Tools: map[string]ToolDef{"sectool": {Command: "true", Env: map[string]string{
			"SEC_API_KEY": "secret:dup",
		}}},
	})
	secretsSet(t, store, "dup", "dup-SECRET")
	inst := &Instance{ID: "sec-dup-inst", Title: "d", Tool: "sectool", ProjectPath: t.TempDir()}
	prefix := inst.buildEnvSourceCommand()
	out, err := exec.Command("bash", "-c", prefix+prefix+`printf '[%s]' "$SEC_API_KEY"`).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if string(out) != "[dup-SECRET]" {
		t.Fatalf("double prelude: got %q, want the secret (not the lower layer's value) and no warning", out)
	}
	secretsRequireNoCopyOnDisk(t, store, "dup-SECRET")
}

// A Claude session with a custom command: the env prelude must run once, so
// a lower layer (a shell env_file) that sets the same key cannot win over
// the secret in a higher layer (group claude env).
func TestSecretEnv_CustomClaudeCommandSecretBeatsLowerLayer(t *testing.T) {
	envDir := t.TempDir()
	envFile := filepath.Join(envDir, "shell.env")
	if err := os.WriteFile(envFile, []byte("export OPENAI_API_KEY=old-plain-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secretsUseConfig(t, &UserConfig{
		Shell: ShellSettings{EnvFiles: []string{envFile}},
		Groups: map[string]GroupSettings{
			"work": {Claude: GroupClaudeSettings{Env: map[string]string{"OPENAI_API_KEY": "secret:openai"}}},
		},
	})
	secretsSet(t, store, "openai", "NEW-secret-key")

	stubDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stubDir, "claude"), []byte("#!/bin/sh\nprintf '[%s]' \"$OPENAI_API_KEY\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	inst := &Instance{ID: "sec-custom-claude", Title: "c", Tool: "claude", GroupPath: "work",
		ProjectPath: t.TempDir(), Command: "claude --model opus"}
	cmd := inst.buildClaudeCommand(inst.Command)
	if n := strings.Count(cmd, "command -p rm -f"); n != 1 {
		t.Errorf("want the env prelude once (one source-once block), got %d:\n%s", n, cmd)
	}
	if strings.Contains(cmd, "NEW-secret-key") {
		t.Fatalf("secret inline:\n%s", cmd)
	}
	out, err := exec.Command("bash", "-c", cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "[NEW-secret-key]") || strings.Contains(string(out), "already used") {
		t.Fatalf("process should see the secret, not the env_file value or a warning: %q", out)
	}
}

// A higher layer's secret ref that is not applied (missing, or refused for
// an ssh session) must not let a lower layer's value for the same key stand
// in for it.
func TestSecretEnv_UnappliedRefClearsLowerLayerValue(t *testing.T) {
	store := secretsUseConfig(t, &UserConfig{Tools: map[string]ToolDef{"sectool": {Command: "true", Env: map[string]string{
		"API_KEY": "lower-layer-VALUE",
	}}}})
	secretsSet(t, store, "present", "present-SECRET")
	cases := []struct {
		name string
		inst *Instance
	}{
		{"missing", &Instance{ID: "sec-layer-missing", Title: "l", Tool: "sectool", ProjectPath: t.TempDir(),
			restartEnv: map[string]string{"API_KEY": "secret:absent"}}},
		{"ssh-refused", &Instance{ID: "sec-layer-ssh", Title: "l", Tool: "sectool", ProjectPath: t.TempDir(), SSHHost: "example-host",
			restartEnv: map[string]string{"API_KEY": "secret:present"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prefix := tc.inst.buildEnvSourceCommand()
			if strings.Contains(prefix, "present-SECRET") {
				t.Fatalf("secret inline:\n%s", prefix)
			}
			out, err := exec.Command("bash", "-c", prefix+`printf '[%s]' "${API_KEY-unset}"`).CombinedOutput()
			if err != nil {
				t.Fatalf("run: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "[unset]") {
				t.Fatalf("the lower layer's value stood in for the unapplied secret: %s", out)
			}
		})
	}
}

// TestSecretEnv_LiveRestartNoValueInArgvOrLogs restarts a real session (the
// isolated tmux server from TestMain) with a secret ref and checks the value
// reaches the process but not /proc/*/cmdline of any process, the pane's
// start command or the logs.
func TestSecretEnv_LiveRestartNoValueInArgvOrLogs(t *testing.T) {
	skipIfNoTmuxBinary(t)
	store := secretsUseConfig(t, nil)
	const value = "live-SECRET-c0ffee-value"
	secretsSet(t, store, "live", value)

	projectDir := t.TempDir()
	stubDir := t.TempDir()
	seenLog := filepath.Join(t.TempDir(), "seen.log")
	stub := "#!/bin/sh\nif [ \"$1\" = \"session\" ]; then printf '[]\\n'; exit 0; fi\nprintf '%s' \"$SEC_LIVE_TOKEN\" > \"$SEC_SEEN\"\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(stubDir, "opencode"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	stubPATH := stubDir + string(os.PathListSeparator) + os.Getenv("PATH")
	t.Setenv("PATH", stubPATH)

	tmuxName := fmt.Sprintf("agentdeck-secret-live-%d", time.Now().UnixNano())
	if out, err := exec.Command("tmux", "new-session", "-d", "-s", tmuxName, "-c", projectDir, "sleep 30").CombinedOutput(); err != nil {
		t.Fatalf("start isolated tmux session: %v (%s)", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-session", "-t", tmuxName).Run() })

	inst := NewInstanceWithTool("secret-live", projectDir, "opencode")
	inst.ID = "secret-live-instance"
	inst.OpenCodeSessionID = "ses_SECRET"
	inst.tmuxSession = tmux.ReconnectSessionLazy(tmuxName, tmuxName, projectDir, "opencode", "waiting")

	logs := loc4CaptureLogs(t)
	t.Cleanup(func() { loc4RetireSpawnWatchers(inst) })
	if err := inst.RestartWithEnv(map[string]string{
		"SEC_LIVE_TOKEN": "secret:live",
		"SEC_SEEN":       seenLog,
		"PATH":           stubPATH,
	}); err != nil {
		t.Fatalf("RestartWithEnv: %v", err)
	}
	var seen []byte
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if seen, _ = os.ReadFile(seenLog); len(seen) > 0 {
			break
		}
	}
	if string(seen) != value {
		t.Fatalf("restarted process did not receive the secret: got %q", seen)
	}
	// The pane deleted its launch file once read; only the store holds it.
	// (seen.log, the stub's own proof file, is outside HOME and the data dir.)
	secretsRequireNoCopyOnDisk(t, store, value)

	// Every process's argv, while the pane runs.
	if runtime.GOOS == "linux" {
		procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		checked := 0
		for _, p := range procs {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			checked++
			if strings.Contains(string(b), value) {
				t.Errorf("%s carries the secret: %q", p, strings.ReplaceAll(string(b), "\x00", " "))
			}
		}
		if checked == 0 {
			t.Errorf("read no /proc/*/cmdline")
		}
	}
	paneCmd, err := exec.Command("tmux", "display-message", "-p", "-t", tmuxName+":", "#{pane_start_command}").Output()
	if err != nil {
		t.Fatalf("read pane start command: %v", err)
	}
	if strings.Contains(string(paneCmd), value) {
		t.Errorf("pane start command carries the secret:\n%s", paneCmd)
	}
	tmuxEnv, _ := exec.Command("tmux", "show-environment", "-t", tmuxName).Output()
	if strings.Contains(string(tmuxEnv), value) {
		t.Errorf("tmux session environment carries the secret")
	}
	loc4RetireSpawnWatchers(inst)
	loc4RequireNoLiveSpawnWatchers(t, inst)
	if strings.Contains(logs.String(), value) {
		t.Errorf("logs carry the secret:\n%s", logs.String())
	}
}
