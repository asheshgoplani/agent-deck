package session

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// Secrets: named values (API keys, tokens) a user stores once with
// `agent-deck secret set NAME` and refers to from env maps as "secret:NAME".
// A value is read from stdin, kept in the OS keychain when one is usable or a
// 0600 file in the profile dir otherwise, and resolved only when a session's
// launch env file is written (env.go, launch_env_file.go). Nothing here ever
// formats a value into an error, a log line or a command line; the keychain
// CLIs get the value on stdin. See docs/guide/secrets.md "Passing secrets to
// sessions" for the threat model.

// SecretRefPrefix marks an env value that names a stored secret.
const SecretRefPrefix = "secret:"

// Secret backends.
const (
	SecretBackendAuto      = "auto"
	SecretBackendFile      = "file"
	SecretBackendKeychain  = "keychain"
	SecretBackendLibsecret = "libsecret"
)

const (
	secretsDirName       = "secrets"
	secretsIndexFile     = "index.json"
	secretsValuesFile    = "values.json"
	secretNameMaxLen     = 64
	secretValueMaxBytes  = 64 * 1024
	secretCLITimeout     = 15 * time.Second
	secretKeychainPrefix = "agent-deck:"
)

// ErrSecretNotFound is returned when a name has no stored value.
var ErrSecretNotFound = errors.New("secret not found")

// secretsMu serializes this process's read-modify-write of the store files.
var secretsMu sync.Mutex

// SecretInfo is what may be shown about a secret: never its value.
type SecretInfo struct {
	Name    string    `json:"name"`
	Backend string    `json:"backend"`
	Updated time.Time `json:"updated"`
}

// ValidateSecretName reports why name cannot name a secret, or nil.
func ValidateSecretName(name string) error {
	if name == "" {
		return errors.New("secret name is empty")
	}
	if len(name) > secretNameMaxLen {
		return fmt.Errorf("secret name is longer than %d characters", secretNameMaxLen)
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !ok && i > 0 && (r == '_' || r == '-' || r == '.') {
			ok = true
		}
		if !ok {
			return fmt.Errorf("secret name %q may only use letters, digits, '_', '-' and '.', and must start with a letter or digit", name)
		}
	}
	return nil
}

// ParseSecretRef returns the secret name when v is exactly "secret:NAME".
func ParseSecretRef(v string) (string, bool) {
	if !strings.HasPrefix(v, SecretRefPrefix) {
		return "", false
	}
	return strings.TrimPrefix(v, SecretRefPrefix), true
}

// ValidateSecretValue reports why value cannot be stored, without quoting it.
func ValidateSecretValue(value []byte) error {
	if len(value) == 0 {
		return errors.New("secret value is empty")
	}
	if len(value) > secretValueMaxBytes {
		return fmt.Errorf("secret value is larger than %d bytes", secretValueMaxBytes)
	}
	if bytes.IndexByte(value, 0) >= 0 {
		return errors.New("secret value contains a NUL byte")
	}
	return nil
}

// SecretStore is one profile's secrets.
type SecretStore struct {
	profile string
	dir     string
	backend string // resolved preferred backend for new values
}

// OpenSecretStore opens the store of profile (resolve it first with
// GetEffectiveProfile / ResolveProfileForStorage). backend is the configured
// [secrets].backend; "" means auto.
func OpenSecretStore(profile, backend string) (*SecretStore, error) {
	profileDir, err := GetProfileDir(profile)
	if err != nil {
		return nil, fmt.Errorf("resolving profile dir for secrets: %w", err)
	}
	resolved, err := resolveSecretBackend(backend)
	if err != nil {
		return nil, err
	}
	if profile == "" {
		profile = DefaultProfile
	}
	// The store dir uses filepath.Base(profile) (GetProfileDir); the keychain
	// service and attributes must name the same profile, and the name goes
	// into `security -i` stdin, so it may not carry quotes or control bytes.
	profile = filepath.Base(profile)
	for _, r := range profile {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			return nil, fmt.Errorf("profile name %q cannot hold secrets: it contains a quote, backslash or control character", profile)
		}
	}
	return &SecretStore{profile: profile, dir: filepath.Join(profileDir, secretsDirName), backend: resolved}, nil
}

// OpenConfiguredSecretStore opens profile's store with the backend from config.toml.
func OpenConfiguredSecretStore(profile string) (*SecretStore, error) {
	backend := ""
	if cfg, _ := LoadUserConfig(); cfg != nil {
		backend = cfg.Secrets.Backend
	}
	return OpenSecretStore(profile, backend)
}

// Backend returns the backend new values are written to.
func (s *SecretStore) Backend() string { return s.backend }

// Profile returns the store's profile.
func (s *SecretStore) Profile() string { return s.profile }

func resolveSecretBackend(backend string) (string, error) {
	switch backend {
	case "", SecretBackendAuto:
		if runtime.GOOS == "darwin" && secretLookPath("security") {
			return SecretBackendKeychain, nil
		}
		if runtime.GOOS == "linux" && secretLookPath("secret-tool") && os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
			return SecretBackendLibsecret, nil
		}
		return SecretBackendFile, nil
	case SecretBackendFile:
		return SecretBackendFile, nil
	case SecretBackendKeychain:
		if !secretLookPath("security") {
			return "", errors.New("secrets backend \"keychain\" needs the macOS security command, which is not on PATH")
		}
		return SecretBackendKeychain, nil
	case SecretBackendLibsecret:
		if !secretLookPath("secret-tool") {
			return "", errors.New("secrets backend \"libsecret\" needs secret-tool (libsecret-tools), which is not on PATH")
		}
		return SecretBackendLibsecret, nil
	default:
		return "", fmt.Errorf("unknown secrets backend %q (use auto, file, keychain or libsecret)", backend)
	}
}

func secretLookPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// ensureDir creates the store dir 0700 and refuses a symlinked one.
func (s *SecretStore) ensureDir() error {
	if err := os.MkdirAll(filepath.Dir(s.dir), 0o700); err != nil {
		return fmt.Errorf("creating profile dir for secrets: %w", err)
	}
	if err := os.Mkdir(s.dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("creating secrets dir: %w", err)
	}
	fi, err := os.Lstat(s.dir)
	if err != nil {
		return fmt.Errorf("checking secrets dir: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("secrets dir %s is not a directory (a symlink is refused)", s.dir)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(s.dir, 0o700); err != nil {
			return fmt.Errorf("tightening secrets dir to 0700: %w", err)
		}
	}
	return nil
}

// readPrivateJSON reads a store file into v. A missing file leaves v as is.
// The file must be a regular file (not a symlink) that only the owner can
// read or write; anything else is refused rather than trusted.
func readPrivateJSON(path string, v any) error {
	// O_NOFOLLOW + fstat: the checks apply to the file actually read, not
	// to whatever the path pointed at a moment earlier.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- path is the store's own file under the profile dir
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return fmt.Errorf("refusing secrets file %s: not a regular file (symlink)", path)
		}
		return fmt.Errorf("opening %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("checking %s: %w", filepath.Base(path), err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing secrets file %s: not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("refusing secrets file %s: mode %04o lets other users read or write it; run chmod 600 on it", path, fi.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, 16<<20))
	if err != nil {
		return fmt.Errorf("reading %s: %w", filepath.Base(path), err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		// Never wrap the decoder error: it can quote file content.
		return fmt.Errorf("secrets file %s is not valid JSON", path)
	}
	return nil
}

func writePrivateJSON(path string, v any) error {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing secrets file %s: not a regular file", path)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s: %w", filepath.Base(path), err)
	}
	// Temp file (0600, created exclusively) in the same dir, fsync, then
	// rename over path. rename replaces a symlink planted at path instead of
	// following it, so nothing is ever written through a link.
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("syncing %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replacing %s: %w", filepath.Base(path), err)
	}
	ok = true
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

type secretIndex struct {
	Secrets map[string]SecretInfo `json:"secrets"`
}

func (s *SecretStore) loadIndex() (secretIndex, error) {
	idx := secretIndex{Secrets: map[string]SecretInfo{}}
	if err := readPrivateJSON(filepath.Join(s.dir, secretsIndexFile), &idx); err != nil {
		return idx, err
	}
	if idx.Secrets == nil {
		idx.Secrets = map[string]SecretInfo{}
	}
	return idx, nil
}

func (s *SecretStore) loadValues() (map[string]string, error) {
	vals := map[string]string{}
	if err := readPrivateJSON(filepath.Join(s.dir, secretsValuesFile), &vals); err != nil {
		return nil, err
	}
	return vals, nil
}

// Set stores value under name in the store's backend.
func (s *SecretStore) Set(name string, value []byte) error {
	if err := ValidateSecretName(name); err != nil {
		return err
	}
	if err := ValidateSecretValue(value); err != nil {
		return err
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	if err := s.ensureDir(); err != nil {
		return err
	}
	unlock, err := s.lockStore()
	if err != nil {
		return err
	}
	defer unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return err
	}
	old, existed := idx.Secrets[name]
	backend := s.backendFor(name, value)
	if err := s.backendSet(backend, name, value); err != nil {
		return err
	}
	if backend != SecretBackendFile {
		// The keychain CLIs can report success for a write that did not
		// happen (`security -i` exits 0 whatever its commands do): read it
		// back before recording it.
		got, err := s.backendGet(s.backend, name)
		same := err == nil && bytes.Equal(got, value)
		clear(got)
		if !same {
			return fmt.Errorf("storing secret %q in %s failed: the value read back does not match (is the keychain unlocked?)", name, backend)
		}
	}
	if existed && old.Backend != backend {
		// Moved to another backend: do not leave the old copy behind.
		_ = s.backendDelete(old.Backend, name)
	}
	idx.Secrets[name] = SecretInfo{Name: name, Backend: backend, Updated: time.Now().UTC().Truncate(time.Second)}
	return writePrivateJSON(filepath.Join(s.dir, secretsIndexFile), idx)
}

// keychainMaxLine is the longest `security -i` input line agent-deck
// sends: security reads interactive lines into a 4096-byte buffer
// (MAX_LINE_LEN in Apple's security.c), so a longer line would be cut.
const keychainMaxLine = 4000

// keychainAddLine is the `security -i` command that stores value. The value
// is sent as encodeKeychainValue (printable: prefix + hex), so it needs no
// quoting and `find-generic-password -w` prints it back unchanged.
func (s *SecretStore) keychainAddLine(name string, value []byte) []byte {
	return []byte(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n",
		secretCLIQuote(s.keychainService()), secretCLIQuote(name), encodeKeychainValue(value)))
}

// backendFor is the backend a new value is written to: the store's, except
// that a value whose `security -i` line would be too long for security's
// line buffer goes to the file store.
func (s *SecretStore) backendFor(name string, value []byte) string {
	if s.backend == SecretBackendKeychain && len(s.keychainAddLine(name, value)) > keychainMaxLine {
		return SecretBackendFile
	}
	return s.backend
}

// lockStore takes an exclusive flock on the store's lock file, so two
// agent-deck processes do not lose each other's index or values update.
func (s *SecretStore) lockStore() (func(), error) {
	f, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_RDONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- the store's own lock file
	if err != nil {
		return nil, fmt.Errorf("opening secrets lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { // #nosec G115 -- a file descriptor fits in int
		_ = f.Close()
		return nil, fmt.Errorf("locking secrets store: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // #nosec G115 -- a file descriptor fits in int
		_ = f.Close()
	}, nil
}

// Get returns name's value. Callers must not print, log or put it in argv.
func (s *SecretStore) Get(name string) ([]byte, error) {
	if err := ValidateSecretName(name); err != nil {
		return nil, err
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return nil, err
	}
	info, ok := idx.Secrets[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q in profile %q", ErrSecretNotFound, name, s.profile)
	}
	return s.backendGet(info.Backend, name)
}

// Delete removes name. Deleting a missing name returns ErrSecretNotFound.
func (s *SecretStore) Delete(name string) error {
	if err := ValidateSecretName(name); err != nil {
		return err
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	if err := s.ensureDir(); err != nil {
		return err
	}
	unlock, err := s.lockStore()
	if err != nil {
		return err
	}
	defer unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return err
	}
	info, ok := idx.Secrets[name]
	if !ok {
		return fmt.Errorf("%w: %q in profile %q", ErrSecretNotFound, name, s.profile)
	}
	if err := s.backendDelete(info.Backend, name); err != nil && !errors.Is(err, ErrSecretNotFound) {
		return err
	}
	delete(idx.Secrets, name)
	return writePrivateJSON(filepath.Join(s.dir, secretsIndexFile), idx)
}

// List returns the stored names, sorted. Values are never read.
func (s *SecretStore) List() ([]SecretInfo, error) {
	secretsMu.Lock()
	defer secretsMu.Unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return nil, err
	}
	out := make([]SecretInfo, 0, len(idx.Secrets))
	for _, info := range idx.Secrets {
		out = append(out, info)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

func (s *SecretStore) backendSet(backend, name string, value []byte) error {
	switch backend {
	case SecretBackendFile:
		vals, err := s.loadValues()
		if err != nil {
			return err
		}
		vals[name] = string(value)
		return writePrivateJSON(filepath.Join(s.dir, secretsValuesFile), vals)
	case SecretBackendKeychain:
		// `security -i` reads commands from stdin, so the value never
		// reaches argv. -U updates an existing item.
		return s.runSecretCLI("security", []string{"-i"}, s.keychainAddLine(name, value), name, "storing")
	case SecretBackendLibsecret:
		// secret-tool store reads the secret from stdin; stored in the same
		// printable encoding as the keychain, so newlines survive exactly.
		args := []string{"store", "--label=agent-deck " + s.profile + "/" + name}
		args = append(args, s.libsecretAttrs(name)...)
		return s.runSecretCLI("secret-tool", args, []byte(encodeKeychainValue(value)), name, "storing")
	default:
		return fmt.Errorf("unknown secrets backend %q for secret %q", backend, name)
	}
}

func (s *SecretStore) backendGet(backend, name string) ([]byte, error) {
	switch backend {
	case SecretBackendFile:
		vals, err := s.loadValues()
		if err != nil {
			return nil, err
		}
		v, ok := vals[name]
		if !ok {
			return nil, fmt.Errorf("%w: %q in profile %q (index lists it but the values file does not)", ErrSecretNotFound, name, s.profile)
		}
		return []byte(v), nil
	case SecretBackendKeychain:
		out, err := s.outputSecretCLI("security", []string{"find-generic-password", "-s", s.keychainService(), "-a", name, "-w"}, name)
		if err != nil {
			return nil, err
		}
		// -w ends the value with one newline.
		return decodeKeychainOutput(bytes.TrimSuffix(out, []byte("\n"))), nil
	case SecretBackendLibsecret:
		args := append([]string{"lookup"}, s.libsecretAttrs(name)...)
		out, err := s.outputSecretCLI("secret-tool", args, name)
		if err != nil {
			return nil, err
		}
		return decodeKeychainOutput(out), nil
	default:
		return nil, fmt.Errorf("unknown secrets backend %q for secret %q", backend, name)
	}
}

func (s *SecretStore) backendDelete(backend, name string) error {
	switch backend {
	case SecretBackendFile:
		vals, err := s.loadValues()
		if err != nil {
			return err
		}
		if _, ok := vals[name]; !ok {
			return ErrSecretNotFound
		}
		delete(vals, name)
		return writePrivateJSON(filepath.Join(s.dir, secretsValuesFile), vals)
	case SecretBackendKeychain:
		err := s.runSecretCLI("security", []string{"delete-generic-password", "-s", s.keychainService(), "-a", name}, nil, name, "deleting")
		if err != nil && strings.Contains(err.Error(), "(exit 44)") {
			// errSecItemNotFound: removed outside agent-deck already.
			return ErrSecretNotFound
		}
		return err
	case SecretBackendLibsecret:
		args := append([]string{"clear"}, s.libsecretAttrs(name)...)
		return s.runSecretCLI("secret-tool", args, nil, name, "deleting")
	default:
		return fmt.Errorf("unknown secrets backend %q for secret %q", backend, name)
	}
}

func (s *SecretStore) keychainService() string { return secretKeychainPrefix + s.profile }

func (s *SecretStore) libsecretAttrs(name string) []string {
	return []string{"service", "agent-deck", "profile", s.profile, "name", name}
}

// secretCLIQuote quotes a name for the `security -i` command parser. Names
// and profiles are validated to a safe charset, so this only guards spaces.
func secretCLIQuote(s string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(s) + "\""
}

// runSecretCLI runs a keychain CLI with stdin. Its output is discarded and
// never put into the error: the error names the secret and the exit status.
func (s *SecretStore) runSecretCLI(bin string, args []string, stdin []byte, name, what string) error {
	ctx, cancel := context.WithTimeout(context.Background(), secretCLITimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- fixed binary, args carry names only, never values
	cmd.Env = childenv.ForLaunch("")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stdout = nil
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s secret %q with %s failed (%s)", what, name, bin, secretExitDetail(err))
	}
	// `security -i` exits 0 even when a command inside it fails; it reports
	// the failure on stderr.
	if bin == "security" && len(args) > 0 && args[0] == "-i" && bytes.Contains(bytes.ToLower(stderr.Bytes()), []byte("error")) {
		return fmt.Errorf("%s secret %q with security failed (the keychain refused the item; is it unlocked?)", what, name)
	}
	return nil
}

func (s *SecretStore) outputSecretCLI(bin string, args []string, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), secretCLITimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- fixed binary, args carry names only
	cmd.Env = childenv.ForLaunch("")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %q could not be read with %s (%s)", ErrSecretNotFound, name, bin, secretExitDetail(err))
	}
	// Returned as printed: the caller strips its CLI's framing, and
	// decodeKeychainOutput ignores whitespace around agent-deck's own
	// encoding, so a hand-made item keeps its exact bytes.
	out := bytes.Clone(stdout.Bytes())
	clear(stdout.Bytes())
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, fmt.Errorf("%w: %q is empty in %s", ErrSecretNotFound, name, bin)
	}
	return out, nil
}

func secretExitDetail(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Sprintf("exit %d", exitErr.ExitCode())
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "command not found"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out; is the keychain locked?"
	}
	return "could not run"
}

// keychainValuePrefix marks a keychain item written by agent-deck.
const keychainValuePrefix = "agent-deck-hex:"

// encodeKeychainValue is the printable form stored in a keychain item.
func encodeKeychainValue(value []byte) string {
	return keychainValuePrefix + hex.EncodeToString(value)
}

// decodeKeychainOutput returns the value of an item read with
// `find-generic-password -w`. Items agent-deck wrote are
// keychainValuePrefix + hex; anything else (an item made by hand) is
// returned as printed.
func decodeKeychainOutput(out []byte) []byte {
	if rest, ok := bytes.CutPrefix(bytes.TrimSpace(out), []byte(keychainValuePrefix)); ok {
		if dec, err := hex.DecodeString(string(rest)); err == nil {
			return dec
		}
	}
	return out
}

// secretResolver resolves "secret:NAME" refs for one spawn, opening the
// store once. Lookups are cached so a ref used by several layers costs one
// keychain read.
type secretResolver struct {
	once  sync.Once
	store *SecretStore
	err   error
	cache map[string][]byte
}

func (r *secretResolver) get(name string) ([]byte, error) {
	r.once.Do(func() {
		r.store, r.err = OpenConfiguredSecretStore(resolvedProcessProfile())
		r.cache = map[string][]byte{}
	})
	if r.err != nil {
		return nil, r.err
	}
	if v, ok := r.cache[name]; ok {
		return v, nil
	}
	v, err := r.store.Get(name)
	if err != nil {
		return nil, err
	}
	r.cache[name] = v
	return v, nil
}

func (r *secretResolver) profile() string {
	if r.store != nil {
		return r.store.profile
	}
	return resolvedProcessProfile()
}
