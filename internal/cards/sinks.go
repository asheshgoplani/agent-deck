package cards

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// DropEnvSession removes BW_SESSION from this process's Go environment so
// children never inherit it, and reports whether it was set. The value is
// never used: the kernel keeps the start-up copy in /proc/<pid>/environ for
// the life of the process, readable by every process of the same uid. Call
// it at start-up before spawning any children.
func DropEnvSession() bool {
	_, ok := os.LookupEnv("BW_SESSION")
	if ok {
		_ = os.Unsetenv("BW_SESSION")
	}
	return ok
}

// helpers are the absolute helper paths resolved once at start-up, so a
// directory added to PATH later cannot substitute a helper.
type helpers struct {
	bw, secretTool, security string
}

func resolveHelpers() helpers {
	find := func(name string) string {
		p, err := exec.LookPath(name)
		if err != nil || !filepath.IsAbs(p) {
			return ""
		}
		return p
	}
	return helpers{bw: find("bw"), secretTool: find("secret-tool"), security: find("security")}
}

// Sinks are write-only. Templates select a registered name, never a program,
// path, argument list or callback URL.
func ValidSink(sink string) bool { return sink == "bitwarden" || sink == "keychain" }

var ErrSink = errors.New("secret sink failed")

const maxSessionFile = 4 << 10

// readSessionFile reads the owner's Bitwarden session at sink time. The file
// must be a regular file (no symlink) owned by this uid with no group or
// other permissions. The caller clears the result.
func readSessionFile(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, ErrSink
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- owner-configured absolute path, checked below
	if err != nil {
		return nil, ErrSink
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > maxSessionFile {
		return nil, ErrSink
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return nil, ErrSink
	}
	buf := make([]byte, maxSessionFile+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		clear(buf)
		return nil, ErrSink
	}
	key := bytes.TrimRight(buf[:n], "\r\n")
	if n > maxSessionFile || len(key) == 0 || bytes.IndexFunc(key, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		clear(buf)
		return nil, ErrSink
	}
	return key, nil
}

// storeSecret consumes value even on error. Call only after claiming a
// verified, unexpired owner approval. account is the public lookup key
// (card-<id>), label the readable item name. The reference uses the account
// only. Never parse or forward helper output, which can include passwords.
func (d *Desk) storeSecret(ctx context.Context, sink, account, label string, value []byte) (string, error) {
	defer clear(value)
	if !ValidSink(sink) || !plainName(account) || !plainName(label) ||
		len(value) == 0 || len(value) > 4096 || !utf8.Valid(value) || bytes.IndexByte(value, 0) >= 0 {
		return "", ErrSink
	}
	// Defense in depth: the desk may have become shared since the card opened.
	if d.secretGuard() != nil {
		return "", ErrSink
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var err error
	if sink == "bitwarden" {
		err = d.storeBitwarden(ctx, label, value)
	} else {
		err = storeKeychain(ctx, runtime.GOOS, d.helperFor(runtime.GOOS), account, label, value)
	}
	if err != nil {
		return "", ErrSink
	}
	return sink + ":" + account, nil
}

func plainName(s string) bool {
	return s != "" && len(s) <= 512 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (d *Desk) helperFor(goos string) string {
	if goos == "darwin" {
		return d.helpers.security
	}
	return d.helpers.secretTool
}

func (d *Desk) storeBitwarden(ctx context.Context, label string, value []byte) error {
	if d.helpers.bw == "" || d.sessionFile == "" {
		return ErrSink
	}
	session, err := readSessionFile(d.sessionFile)
	if err != nil {
		return ErrSink
	}
	defer clear(session)
	type login struct {
		Password string `json:"password"`
	}
	item, err := json.Marshal(struct {
		Type  int    `json:"type"`
		Name  string `json:"name"`
		Login login  `json:"login"`
	}{1, label, login{string(value)}})
	if err != nil {
		return ErrSink
	}
	defer clear(item)
	encoded := base64.StdEncoding.AppendEncode(nil, item)
	defer clear(encoded)
	// bw reads the session only from its environment. The variable is set for
	// this one child; any process of the same uid can read it from
	// /proc/<bw pid>/environ while bw runs, which is why secret cards need a
	// separate account (docs/cards.md#separate-account).
	return runSink(ctx, encoded, d.helpers.bw, "BW_SESSION="+string(session), "create", "item", "--quiet", "--nointeraction")
}

func storeKeychain(ctx context.Context, platform, bin, account, label string, value []byte) error {
	if bin == "" {
		return ErrSink
	}
	switch platform {
	case "linux":
		return runSink(ctx, value, bin, "", "store", "--label="+label,
			"service", "agent-deck.cards", "account", account)
	case "darwin":
		// security -i parses one command per line in a 4096-byte buffer.
		// -X decodes hex into the original password. -T "" removes implicit
		// trust in the creating application (the security CLI).
		quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace
		head := `add-generic-password -s agent-deck.cards -a "` + quote(account) + `" -l "` + quote(label) + `" -T "" -X `
		size := len(head) + hex.EncodedLen(len(value)) + 1
		if size >= 4096 {
			return ErrSink
		}
		line := make([]byte, size)
		defer clear(line)
		hex.Encode(line[copy(line, head):], value)
		line[size-1] = '\n'
		return runSink(ctx, line, bin, "", "-i")
	default:
		return ErrSink
	}
}

// security -i can report failures on stderr even with a zero exit status.
// Keep a single bit, never the diagnostic text.
type sinkDiagnostic bool

func (d *sinkDiagnostic) Write(p []byte) (int, error) {
	*d = true
	return len(p), nil
}

// runSink runs an absolute helper path with an allowlisted environment plus
// at most one extra entry.
func runSink(ctx context.Context, input []byte, binary, extraEnv string, args ...string) error {
	if !filepath.IsAbs(binary) {
		return ErrSink
	}
	cmd := exec.CommandContext(ctx, binary, args...) // #nosec G204 -- fixed helpers resolved at start-up, no shell, public arguments
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(input)
	cmd.Env = []string{}
	for _, entry := range childenv.ForLaunch("") {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "HOME", "PATH", "LANG", "LC_ALL", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR",
			"DBUS_SESSION_BUS_ADDRESS", "BITWARDENCLI_APPDATA_DIR", "NODE_EXTRA_CA_CERTS":
			cmd.Env = append(cmd.Env, entry)
		}
	}
	if extraEnv != "" {
		cmd.Env = append(cmd.Env, extraEnv)
	}
	var diagnostic sinkDiagnostic
	if filepath.Base(binary) == "security" {
		cmd.Stderr = &diagnostic
	}
	if err := cmd.Run(); err != nil || diagnostic {
		return ErrSink
	}
	return nil
}
