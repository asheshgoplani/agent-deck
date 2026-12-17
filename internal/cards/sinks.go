package cards

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

type vaultSession struct {
	once sync.Once
	key  string
}

var vault = new(vaultSession)

// CaptureSession must run during owner server startup, before spawning any
// children or serving requests. Only the Bitwarden helper gets the session.
func CaptureSession() {
	vault.once.Do(func() {
		key := os.Getenv("BW_SESSION")
		if os.Unsetenv("BW_SESSION") == nil {
			vault.key = key
		}
	})
}

// Sinks are write-only. Templates select a registered name, never a program,
// path, argument list or callback URL.
var sinks = map[string]func(context.Context, string, []byte) error{
	"bitwarden": storeBitwarden,
	"keychain": func(ctx context.Context, name string, value []byte) error {
		return storeKeychain(ctx, runtime.GOOS, name, value)
	},
}

func ValidSink(sink string) bool { return sinks[sink] != nil }

var ErrSink = errors.New("secret sink failed")

// StoreSecret consumes value even on error. Call only after claiming a verified,
// unexpired owner approval. The reference uses public metadata only. In
// particular, never parse or forward CLI output, which can include passwords.
func StoreSecret(ctx context.Context, sink, name string, value []byte) (string, error) {
	defer clear(value)
	store := sinks[sink]
	if store == nil || name == "" || len(name) > 512 || !utf8.ValidString(name) ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		len(value) == 0 || len(value) > 4096 || !utf8.Valid(value) || bytes.IndexByte(value, 0) >= 0 {
		return "", ErrSink
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if store(ctx, name, value) != nil {
		return "", ErrSink
	}
	return sink + ":" + name, nil
}

func storeBitwarden(ctx context.Context, name string, value []byte) error {
	if vault.key == "" {
		return ErrSink
	}
	type login struct {
		Password string `json:"password"`
	}
	item, err := json.Marshal(struct {
		Type  int    `json:"type"`
		Name  string `json:"name"`
		Login login  `json:"login"`
	}{1, name, login{string(value)}})
	if err != nil {
		return ErrSink
	}
	defer clear(item)
	encoded := base64.StdEncoding.AppendEncode(nil, item)
	defer clear(encoded)
	return runSink(ctx, encoded, "bw", "create", "item", "--quiet", "--nointeraction")
}

func storeKeychain(ctx context.Context, platform, name string, value []byte) error {
	switch platform {
	case "linux":
		return runSink(ctx, value, "secret-tool", "store", "--label=Agent Deck: "+name,
			"service", "agent-deck.cards", "account", name)
	case "darwin":
		// security -i parses one command per line in a 4096-byte buffer.
		// -X decodes hex into the original password. -T "" removes implicit
		// trust in the creating application (the security CLI).
		account := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name)
		head := `add-generic-password -s agent-deck.cards -a "` + account + `" -T "" -X `
		size := len(head) + hex.EncodedLen(len(value)) + 1
		if size >= 4096 {
			return ErrSink
		}
		line := make([]byte, size)
		defer clear(line)
		hex.Encode(line[copy(line, head):], value)
		line[size-1] = '\n'
		return runSink(ctx, line, "security", "-i")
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

func runSink(ctx context.Context, input []byte, binary string, args ...string) error {
	cmd := exec.CommandContext(ctx, binary, args...) // #nosec G204 -- fixed helpers, no shell, public arguments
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
	if binary == "bw" {
		cmd.Env = append(cmd.Env, "BW_SESSION="+vault.key)
	}
	var diagnostic sinkDiagnostic
	if binary == "security" {
		cmd.Stderr = &diagnostic
	}
	if err := cmd.Run(); err != nil || diagnostic {
		return ErrSink
	}
	return nil
}
