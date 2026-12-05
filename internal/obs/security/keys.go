package security

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// maxCommentWidth bounds an authorized_keys comment in a signal.
const maxCommentWidth = 64

// maxAuthorizedKeysSize bounds how much of authorized_keys is read.
const maxAuthorizedKeysSize = 1 << 20

// AuthorizedKeys returns one signal per key in ~/.ssh/authorized_keys:
// SHA256 fingerprint (as ssh-keygen -l prints it), key type, scrubbed
// comment and whether a forced command is set. The key blob, the options
// and the command itself are never returned. A missing file is no signals.
func AuthorizedKeys(env Env) ([]Signal, error) {
	if env.Home == "" {
		return nil, nil
	}
	path := filepath.Join(env.Home, ".ssh", "authorized_keys")
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening authorized_keys: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxAuthorizedKeysSize))
	if err != nil {
		return nil, fmt.Errorf("reading authorized_keys: %w", err)
	}
	return parseAuthorizedKeys(data, "~/.ssh/authorized_keys"), nil
}

func parseAuthorizedKeys(data []byte, display string) []Signal {
	var signals []Signal
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), maxAuthorizedKeysSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		e, ok := parseAuthorizedKeyLine(line)
		if !ok || seen[e.fingerprint] {
			continue
		}
		seen[e.fingerprint] = true
		forced := e.forced
		signals = append(signals, Signal{
			Kind:     KindAuthorizedKey,
			Key:      e.fingerprint,
			Severity: SeverityHigh,
			Meta: Meta{
				Fingerprint:   e.fingerprint,
				KeyType:       e.keyType,
				Comment:       e.comment,
				ForcedCommand: &forced,
				Path:          display,
			},
		})
	}
	return signals
}

type authorizedKey struct {
	keyType, fingerprint, comment string
	forced                        bool
}

// parseAuthorizedKeyLine parses "[options] keytype base64 [comment]" per
// sshd(8). Options are a comma list that may hold quoted strings with
// spaces; they are only inspected for command=.
func parseAuthorizedKeyLine(line string) (authorizedKey, bool) {
	var opts string
	if !isKeyType(firstField(line)) {
		opts, line = splitOptions(line)
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || !isKeyType(fields[0]) {
		return authorizedKey{}, false
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil || !blobHasType(blob, fields[0]) {
		return authorizedKey{}, false
	}
	sum := sha256.Sum256(blob)
	comment := ""
	if len(fields) > 2 {
		comment = strings.Join(fields[2:], " ")
		comment = runewidth.Truncate(trace.Scrub(comment), maxCommentWidth, "...")
	}
	return authorizedKey{
		keyType:     fields[0],
		fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]),
		comment:     comment,
		forced:      hasForcedCommand(opts),
	}, true
}

func firstField(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// isKeyType reports whether s is an OpenSSH public key type name.
func isKeyType(s string) bool {
	switch {
	case s == "ssh-rsa", s == "ssh-dss", s == "ssh-ed25519", s == "ssh-ed448":
		return true
	case strings.HasPrefix(s, "ecdsa-sha2-"):
		return true
	case strings.HasPrefix(s, "sk-") && strings.HasSuffix(s, "@openssh.com"):
		return true
	case strings.HasSuffix(s, "-cert-v01@openssh.com"):
		return true
	}
	return false
}

// blobHasType checks the decoded key blob starts with the declared type
// (an SSH wire string), so random base64 is not fingerprinted.
func blobHasType(blob []byte, keyType string) bool {
	if len(blob) < 4 {
		return false
	}
	rest := blob[4:]
	if binary.BigEndian.Uint32(blob) != uint32(len(keyType)) || len(rest) < len(keyType) { //nolint:gosec // G115: keyType is a short type name
		return false
	}
	return string(rest[:len(keyType)]) == keyType
}

// splitOptions splits the leading options field (up to the first unquoted
// space) from the rest of the line.
func splitOptions(line string) (string, string) {
	inQuote := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			if inQuote {
				i++
			}
		case '"':
			inQuote = !inQuote
		case ' ', '\t':
			if !inQuote {
				return line[:i], strings.TrimSpace(line[i:])
			}
		}
	}
	return line, ""
}

// hasForcedCommand reports whether an options field sets command="...".
func hasForcedCommand(opts string) bool {
	inQuote := false
	start := 0
	for i := 0; i <= len(opts); i++ {
		if i < len(opts) {
			switch opts[i] {
			case '\\':
				if inQuote {
					i++
				}
				continue
			case '"':
				inQuote = !inQuote
				continue
			case ',':
				if inQuote {
					continue
				}
			default:
				continue
			}
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(opts[start:min(i, len(opts))])), "command=") {
			return true
		}
		start = i + 1
	}
	return false
}
