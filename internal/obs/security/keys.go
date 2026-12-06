package security

import (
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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// maxCommentWidth bounds an authorized_keys comment in a signal (bytes; a
// kept comment is ASCII).
const maxCommentWidth = 64

// maxAuthorizedKeysSize bounds how much of authorized_keys is read.
const maxAuthorizedKeysSize = 1 << 20

// errAuthorizedKeysTooLarge reports an authorized_keys file past the read
// limit: keys after it were not checked.
var errAuthorizedKeysTooLarge = errors.New("authorized_keys file larger than 1 MiB, the rest was not checked")

// authorizedKeysFiles are sshd's default AuthorizedKeysFile entries.
var authorizedKeysFiles = []string{"authorized_keys", "authorized_keys2"}

// AuthorizedKeys returns one signal per key in ~/.ssh/authorized_keys and
// ~/.ssh/authorized_keys2 (sshd's default AuthorizedKeysFile): SHA256
// fingerprint (as ssh-keygen -l prints it), key type, comment (one label
// or user@host token, else "[redacted]") and
// whether a forced command is set. The key blob, the options and the
// command itself are never returned. Missing files are no signals. A file
// past maxAuthorizedKeysSize, or one that cannot be read, returns the keys
// that were read plus an error, so a key is never hidden silently.
func AuthorizedKeys(env Env) ([]Signal, error) {
	if env.Home == "" {
		return nil, nil
	}
	var (
		signals  []Signal
		firstErr error
	)
	index := map[string]*keyState{}
	for _, name := range authorizedKeysFiles {
		data, err := readAuthorizedKeys(filepath.Join(env.Home, ".ssh", name))
		if err != nil && firstErr == nil {
			firstErr = err
		}
		signals = mergeAuthorizedKeys(signals, index, data, "~/.ssh/"+name)
	}
	return signals, firstErr
}

// readAuthorizedKeys reads at most maxAuthorizedKeysSize bytes of whole
// lines. A missing file is nil, nil.
// A path that is not a regular file (a FIFO, a directory) is skipped, as
// sshd skips it; it is checked before opening so a FIFO cannot block.
func readAuthorizedKeys(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("checking authorized_keys: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, nil
	}
	// O_NONBLOCK, as sshd opens it: a FIFO swapped in after the Stat
	// cannot block the open; the fstat below then skips it.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening authorized_keys: %w", err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, nil // replaced between the two checks
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAuthorizedKeysSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading authorized_keys: %w", err)
	}
	if len(data) <= maxAuthorizedKeysSize {
		return data, nil
	}
	// Drop the (possibly cut) last line: only whole lines are parsed.
	data = data[:maxAuthorizedKeysSize]
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		return data[:i], errAuthorizedKeysTooLarge
	}
	return nil, errAuthorizedKeysTooLarge
}

func parseAuthorizedKeys(data []byte, display string) []Signal {
	return mergeAuthorizedKeys(nil, map[string]*keyState{}, data, display)
}

// keyState is what the lines seen so far say about one key.
type keyState struct {
	pos int // index in signals
	// acceptedForced: some line whose options sshd accepts sets command=.
	// unforced: some line, whatever its options, does not set command=.
	acceptedForced, unforced bool
}

// forcedCommand is the key's forced-command flag, failing safe: false when
// any line has no command= (sshd uses the first line whose options it
// accepts, and a from= that does not match moves on to the next line and
// file; whether sshd accepts a line is not trusted to clear the flag),
// true when only lines with command= exist and at least one has options
// sshd accepts, nil (unknown) when every line has command= but options
// sshd rejects: such lines grant nothing.
func (st *keyState) forcedCommand() *bool {
	var v bool
	switch {
	case st.unforced:
		v = false
	case st.acceptedForced:
		v = true
	default:
		return nil
	}
	return &v
}

// mergeAuthorizedKeys appends one signal per new fingerprint in data;
// index tracks each fingerprint's signal and forced-command state.
func mergeAuthorizedKeys(signals []Signal, index map[string]*keyState, data []byte, display string) []Signal {
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		e, ok := parseAuthorizedKeyLine(line)
		if !ok {
			continue
		}
		st, dup := index[e.fingerprint]
		if !dup {
			st = &keyState{pos: len(signals)}
			index[e.fingerprint] = st
		}
		switch {
		case !e.forced:
			st.unforced = true
		case e.optsValid:
			st.acceptedForced = true
		}
		if dup {
			signals[st.pos].Meta.ForcedCommand = st.forcedCommand()
			continue
		}
		signals = append(signals, Signal{
			Kind:     KindAuthorizedKey,
			Key:      e.fingerprint,
			Severity: SeverityHigh,
			Meta: Meta{
				Fingerprint:   e.fingerprint,
				KeyType:       e.keyType,
				Comment:       e.comment,
				ForcedCommand: st.forcedCommand(),
				Path:          display,
			},
		})
	}
	return signals
}

type authorizedKey struct {
	keyType, fingerprint, comment string
	// forced: the options set command=. optsValid: sshd would accept the
	// options (always true without options).
	forced, optsValid bool
}

// parseAuthorizedKeyLine parses "[options] keytype base64 [comment]" the
// way sshd(8) does: the line is first read as a key; if that fails, the
// options field (up to the first unquoted space or tab) is skipped and the
// rest read as a key. Options are checked against sshd's option grammar
// (optionsValid) and inspected for command=.
//
// Where it cannot match sshd exactly, the parser errs toward reporting: the
// keys reported are a superset of the keys sshd accepts. A line sshd rejects
// (unknown option, key that fails sshd's own checks) may still be listed;
// it grants no access, and its forced flag never hides an unrestricted
// line for the same key (see mergeAuthorizedKeys). Rejecting more, e.g. by
// full key validation, would risk hiding a key sshd accepts.
func parseAuthorizedKeyLine(line string) (authorizedKey, bool) {
	// sshd reads each line as a C string: nothing after a NUL counts.
	line, _, _ = strings.Cut(line, "\x00")
	line = strings.TrimSpace(line)
	if k, ok := parseKeyFields(line); ok {
		k.optsValid = true
		return k, true
	}
	opts, rest := splitOptions(line)
	k, ok := parseKeyFields(rest)
	if !ok {
		return authorizedKey{}, false
	}
	k.forced = hasForcedCommand(opts)
	k.optsValid = optionsValid(opts)
	return k, true
}

// optionValueValid checks the values sshd parses when it reads the line
// (auth-options.c); a bad one rejects the whole line. command, from and
// principals take any string (from is matched at login, not parsed here).
func optionValueValid(name, v string) bool {
	switch name {
	case "expiry-time":
		return validExpiryTime(v)
	case "tunnel":
		n, err := strconv.ParseUint(v, 10, 32)
		return err == nil && n <= sshTunIDMax && v[0] != '+'
	case "environment":
		envName, _, ok := strings.Cut(v, "=")
		return ok && validEnvName(envName)
	case "permitopen":
		host, port, ok := cutOptionHostPort(v)
		return ok && host != "" && validOptionPort(port)
	case "permitlisten":
		host, port, ok := cutOptionHostPort(v)
		if !ok {
			return validOptionPort(v)
		}
		return host != "" && validOptionPort(port)
	}
	return true
}

// sshTunIDMax is SSH_TUNID_MAX (misc.h).
const sshTunIDMax = 0x7fffffff - 2

// validExpiryTime mirrors parse_absolute_time: YYYYMMDD, YYYYMMDDHHMM or
// YYYYMMDDHHMMSS, optionally followed by Z, and a real date and time.
func validExpiryTime(v string) bool {
	v = strings.TrimSuffix(strings.TrimSuffix(v, "Z"), "z")
	layout := map[int]string{8: "20060102", 12: "200601021504", 14: "20060102150405"}[len(v)]
	if layout == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	_, err := time.Parse(layout, v)
	return err == nil
}

// validEnvName mirrors valid_env_name: non-empty [A-Za-z0-9_].
func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// cutOptionHostPort splits "host:port" or "[v6]:port" the way sshd's
// hpdelim does.
func cutOptionHostPort(v string) (string, string, bool) {
	if strings.HasPrefix(v, "[") {
		end := strings.Index(v, "]")
		if end < 0 || end+1 >= len(v) || v[end+1] != ':' {
			return "", "", false
		}
		return v[1:end], v[end+2:], true
	}
	return strings.Cut(v, ":")
}

// validOptionPort is "*" or a decimal port 1..65535 (a2port).
func validOptionPort(p string) bool {
	if p == "*" {
		return true
	}
	n, err := strconv.ParseUint(p, 10, 16)
	return err == nil && n > 0 && p[0] != '+'
}

// sshFlagOptions and sshValueOptions are the authorized_keys options sshd
// knows (auth-options.c sshauthopt_parse); names are case-insensitive.
var (
	sshFlagOptions = map[string]bool{
		"agent-forwarding": true, "no-agent-forwarding": true,
		"port-forwarding": true, "no-port-forwarding": true,
		"pty": true, "no-pty": true,
		"user-rc": true, "no-user-rc": true,
		"x11-forwarding": true, "no-x11-forwarding": true,
		"touch-required": true, "no-touch-required": true,
		"verify-required": true, "no-verify-required": true,
		"restrict": true, "cert-authority": true,
	}
	sshValueOptions = map[string]bool{
		"command": true, "environment": true, "expiry-time": true, "from": true,
		"permitopen": true, "permitlisten": true, "principals": true, "tunnel": true,
	}
)

// optionsValid reports whether sshd would accept an options field: a
// comma list of known flags and name="value" options (only \" escapes a
// quote), with nothing after a closing quote but a comma or the end.
// Empty options (leading, doubled or trailing commas) are accepted, as
// sshd accepts them. An option this does not know (from a newer OpenSSH)
// makes it false, which only makes the forced-command flag unknown.
func optionsValid(opts string) bool {
	i := 0
	for {
		j := i
		for j < len(opts) && opts[j] != '=' && opts[j] != ',' {
			j++
		}
		name := strings.ToLower(opts[i:j])
		switch {
		case j < len(opts) && opts[j] == '=':
			if !sshValueOptions[name] || j+1 >= len(opts) || opts[j+1] != '"' {
				return false
			}
			j += 2
			var value strings.Builder
			for j < len(opts) && opts[j] != '"' {
				if isEscapedQuote(opts, j) {
					j++
				}
				value.WriteByte(opts[j])
				j++
			}
			if j >= len(opts) {
				return false // no closing quote
			}
			j++ // past the closing quote
			if !optionValueValid(name, value.String()) {
				return false
			}
		case name != "" && !sshFlagOptions[name]:
			return false
		}
		if j == len(opts) {
			return true
		}
		if opts[j] != ',' {
			return false
		}
		i = j + 1
	}
}

// cutSSHField returns the first field of s and the rest, splitting only on
// spaces and tabs as sshd does (sshkey_read uses strcspn(" \t")).
func cutSSHField(s string) (string, string) {
	s = strings.TrimLeft(s, " \t")
	i := strings.IndexAny(s, " \t")
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.Trim(s[i:], " \t")
}

// minKeyBody is the least a key blob holds after its type: one more SSH
// wire string length. A blob of only the type header is not a key.
const minKeyBody = 4

// parseKeyFields parses "keytype base64 [comment]". The type may be a
// signature-algorithm alias sshd accepts (rsa-sha2-512 for an ssh-rsa key);
// the reported type is the one inside the blob. Whitespace other than space
// and tab inside the base64 field is skipped, as sshd's decoder does.
func parseKeyFields(line string) (authorizedKey, bool) {
	typ, rest := cutSSHField(line)
	b64, comment := cutSSHField(rest)
	blobType, ok := blobKeyType(typ)
	if !ok || b64 == "" {
		return authorizedKey{}, false
	}
	compact := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\v', '\f', '\r':
			return -1
		}
		return r
	}, b64)
	// Strict, like sshd's decoder: non-zero trailing bits are rejected, so
	// one blob has one spelling.
	blob, err := base64.StdEncoding.Strict().DecodeString(compact)
	if err != nil || !blobHasType(blob, blobType) || len(blob) < 4+len(blobType)+minKeyBody {
		return authorizedKey{}, false
	}
	sum := sha256.Sum256(blob)
	comment = allowComment(comment, blob, b64, compact)
	return authorizedKey{
		keyType:     blobType,
		fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]),
		comment:     comment,
	}, true
}

// blobKeyType maps an authorized_keys type field to the type the key blob
// must carry: itself for a key type name, the key type for the signature
// algorithm names sshd also accepts there (rsa-sha2-256/512 for ssh-rsa,
// "webauthn-" + an sk type). There is no list of known types, so a type a
// newer OpenSSH adds is still read: the blob must start with the type.
func blobKeyType(name string) (string, bool) {
	if !isKeyType(name) {
		return "", false
	}
	name = strings.TrimPrefix(name, "webauthn-")
	for _, alg := range []string{"rsa-sha2-256", "rsa-sha2-512"} {
		if rest, ok := strings.CutPrefix(name, alg); ok && (rest == "" || rest == "-cert-v01@openssh.com") {
			return "ssh-rsa" + rest, true
		}
	}
	return name, true
}

// commentRedacted replaces an authorized_keys comment that is not a
// single label or user@host token.
const commentRedacted = "[redacted]"

// commentToken is the only comment shape kept: one label or user@host
// token, as ssh-keygen writes by default (no spaces, no free text).
var commentToken = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*(?:@[A-Za-z0-9][A-Za-z0-9.-]*)?$`)

// allowComment keeps a key comment only when it is one commentToken of at
// most maxCommentWidth bytes that the trace scrubber leaves unchanged and
// that does not hold the key blob (in any base64 spelling); anything else
// is commentRedacted. The
// comment is free text written by whoever added the key, so the allowlist
// is what keeps private words out of the table.
func allowComment(comment string, blob []byte, spellings ...string) string {
	if comment == "" {
		return ""
	}
	if len(comment) > maxCommentWidth || !commentToken.MatchString(comment) || trace.Scrub(comment) != comment {
		return commentRedacted
	}
	if d, err := base64.StdEncoding.DecodeString(comment); err == nil && bytes.Equal(d, blob) {
		return commentRedacted
	}
	for _, sp := range spellings {
		if sp != "" && strings.Contains(comment, sp) {
			return commentRedacted
		}
	}
	return comment
}

// maxLabelWidth bounds a user or process name taken from command or /proc
// output.
const maxLabelWidth = 64

// printable replaces control and format runes (terminal escapes, NUL, bidi
// overrides) and invalid UTF-8 with '?', so text from a file or command
// output cannot drive the terminal a table is printed on.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// label makes a user or process name from command or /proc output safe to
// show: printable and width-bounded.
func label(s string) string {
	return runewidth.Truncate(printable(s), maxLabelWidth, "...")
}

// maxKeyTypeLen bounds a key type name (the longest OpenSSH one,
// sk-ecdsa-sha2-nistp256-cert-v01@openssh.com, is 43 bytes).
const maxKeyTypeLen = 64

// isKeyType reports whether s can be an OpenSSH key type name: 1-64
// bytes of [a-z0-9.@-], so a type shown in a table cannot carry terminal
// control sequences. Whether it is a key is decided by the blob, which must
// start with the same type.
func isKeyType(s string) bool {
	if s == "" || len(s) > maxKeyTypeLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' && c != '@' {
			return false
		}
	}
	return true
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

// isEscapedQuote reports whether s[i] is a backslash escaping a quote. As
// in sshd (auth2-pubkeyfile.c, auth-options.c), \" is the only escape: any
// other backslash is a literal character. i+1 is checked against len(s)
// before s[i+1] is read.
func isEscapedQuote(s string, i int) bool {
	return s[i] == '\\' && i+1 < len(s) && s[i+1] == '"'
}

// splitOptions splits the leading options field (up to the first unquoted
// space or tab) from the rest of the line.
func splitOptions(line string) (string, string) {
	inQuote := false
	for i := 0; i < len(line); i++ {
		switch {
		case isEscapedQuote(line, i):
			i++ // skip the escaped quote; i+1 < len(line) was checked
		case line[i] == '"':
			inQuote = !inQuote
		case (line[i] == ' ' || line[i] == '\t') && !inQuote:
			return line[:i], strings.TrimLeft(line[i:], " \t")
		}
	}
	return line, ""
}

// hasForcedCommand reports whether an options field sets command="..."
// (option names are case-insensitive, as in sshd).
func hasForcedCommand(opts string) bool {
	isCommand := func(opt string) bool {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(opt)), "command=")
	}
	inQuote := false
	start := 0
	for i := 0; i < len(opts); i++ {
		switch {
		case isEscapedQuote(opts, i):
			i++ // skip the escaped quote; i+1 < len(opts) was checked
		case opts[i] == '"':
			inQuote = !inQuote
		case opts[i] == ',' && !inQuote:
			if isCommand(opts[start:i]) {
				return true
			}
			start = i + 1
		}
	}
	return isCommand(opts[start:])
}
