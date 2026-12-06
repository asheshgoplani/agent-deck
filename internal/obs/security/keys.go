package security

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/mattn/go-runewidth"
	"golang.org/x/crypto/ssh"
)

// maxAuthorizedKeysSize bounds how much of authorized_keys is read.
const maxAuthorizedKeysSize = 1 << 20

// errAuthorizedKeysTooLarge reports an authorized_keys file past the read
// limit: keys after it were not checked.
var errAuthorizedKeysTooLarge = errors.New("authorized_keys file larger than 1 MiB, the rest was not checked")

// errAuthorizedKeysOutsideHome reports an authorized_keys path that is a
// symlink resolving out of home: it was not read, so its keys were not
// checked.
var errAuthorizedKeysOutsideHome = errors.New("authorized_keys links outside home, it was not checked")

// authorizedKeysFiles are sshd's default AuthorizedKeysFile entries.
var authorizedKeysFiles = []string{"authorized_keys", "authorized_keys2"}

// AuthorizedKeys returns one signal per key in ~/.ssh/authorized_keys and
// ~/.ssh/authorized_keys2 (sshd's default AuthorizedKeysFile): SHA256
// fingerprint (as ssh-keygen -l prints it), key type, "[redacted]" when
// the key has a comment, and whether a forced command is set. The key
// blob, the comment text, the options and the command itself are never
// returned. A symlink is followed only while it stays inside home; one
// that resolves out of home is not read and is a high authorized_keys_link
// signal (plus errAuthorizedKeysOutsideHome). Missing files are no
// signals. A file past maxAuthorizedKeysSize, or one that cannot be read,
// returns the keys that were read plus an error, so a key is never hidden
// silently. Each key also carries its per-line option tokens (KeyLines),
// with option values as digests keyed by env.DigestKey; without a key the
// values are left out and errNoDigestKey is returned with the keys.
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
		display := "~/.ssh/" + name
		data, skippable, err := readAuthorizedKeys(env.Home, filepath.Join(env.Home, ".ssh", name))
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if errors.Is(err, errAuthorizedKeysTooLarge) {
			// Keys past the read limit are not listed: the file itself
			// is a high signal, so padding it to hide a key still alerts.
			signals = append(signals, Signal{
				Kind:     KindAuthorizedKeysOversize,
				Key:      display,
				Severity: SeverityHigh,
				Meta:     Meta{Path: display, Note: NoteOversize},
			})
		}
		if errors.Is(err, errAuthorizedKeysOutsideHome) {
			// Not read, so its keys are unknown: a high signal under the
			// in-home name, never the target path.
			signals = append(signals, Signal{
				Kind:     KindAuthorizedKeysLink,
				Key:      display,
				Severity: SeverityHigh,
				Meta:     Meta{Path: display, Note: NoteSymlinkOutsideHome},
			})
		}
		signals = mergeAuthorizedKeysFile(signals, index, data, display, env.DigestKey, skippable)
	}
	if firstErr == nil && len(env.DigestKey) == 0 && len(index) > 0 {
		firstErr = errNoDigestKey
	}
	return signals, firstErr
}

// readAuthorizedKeys reads at most maxAuthorizedKeysSize bytes of whole
// lines. A missing file is nil, nil. Symlinks are resolved first and a
// path that resolves out of home is not opened (errAuthorizedKeysOutsideHome).
// The resolved path is opened with O_NOFOLLOW and O_NONBLOCK and checked on
// the open descriptor, so a path swapped for a link or a FIFO after the
// check is never read and cannot block. A path that is not a regular file
// (a FIFO, a directory) is skipped, as sshd skips it.
//
// skippable reports a file sshd with StrictModes may refuse (see
// strictModesMayRefuse): its lines are then uncertain.
func readAuthorizedKeys(home, path string) (data []byte, skippable bool, err error) {
	resolved, err := filepath.EvalSymlinks(path)
	if isMissing(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("checking authorized_keys: %w", err)
	}
	if !underAny(homeRoots(home), resolved) {
		return nil, false, errAuthorizedKeysOutsideHome
	}
	f, err := openNoFollow(resolved)
	if isMissing(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("opening authorized_keys: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false, nil
	}
	// O_NOFOLLOW guards only the last component: a parent directory
	// swapped for a link between the check and the open could point the
	// open elsewhere. Resolve again and require the same file, in home.
	if err := verifyOpened(home, path, fi); err != nil {
		return nil, false, err
	}
	skippable = strictModesMayRefuse(home, resolved, fi)
	data, err = io.ReadAll(io.LimitReader(f, maxAuthorizedKeysSize+1))
	if err != nil {
		return nil, skippable, fmt.Errorf("reading authorized_keys: %w", err)
	}
	if len(data) <= maxAuthorizedKeysSize {
		return data, skippable, nil
	}
	// Drop the (possibly cut) last line: only whole lines are parsed.
	data = data[:maxAuthorizedKeysSize]
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		return data[:i], skippable, errAuthorizedKeysTooLarge
	}
	return nil, skippable, errAuthorizedKeysTooLarge
}

// strictModesMayRefuse reports whether sshd with StrictModes may skip the
// authorized_keys file fi (at resolved): the file, or a directory from its
// own up to home, is group or world writable or owned by someone other
// than this user or root (sshd's safe_path), or its owner or mode cannot
// be read. sshd then goes on to the next file, so the file's lines must
// not be taken to shadow later ones (fail-safe rule).
func strictModesMayRefuse(home, resolved string, fi os.FileInfo) bool {
	if unsafeOwnerOrMode(fi) {
		return true
	}
	roots := homeRoots(home)
	for dir := filepath.Dir(resolved); ; dir = filepath.Dir(dir) {
		di, err := os.Stat(dir)
		if err != nil || unsafeOwnerOrMode(di) {
			return true
		}
		for _, r := range roots {
			if dir == r {
				return false
			}
		}
		if parent := filepath.Dir(dir); parent == dir {
			return false
		}
	}
}

// unsafeOwnerOrMode is sshd's per-path StrictModes test: a 022 mode bit,
// or an owner other than this user and root.
func unsafeOwnerOrMode(fi os.FileInfo) bool {
	if fi.Mode().Perm()&0o022 != 0 {
		return true
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return st.Uid != 0 && int64(st.Uid) != int64(os.Getuid())
}

// errAuthorizedKeysChanged reports an authorized_keys path that resolved
// to another file after it was opened: what was opened is not read.
var errAuthorizedKeysChanged = errors.New("authorized_keys changed while it was opened")

// verifyOpened checks that path still resolves inside home to the file fi
// describes (the open descriptor's file).
func verifyOpened(home, path string, fi os.FileInfo) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("checking authorized_keys: %w", err)
	}
	if !underAny(homeRoots(home), resolved) {
		return errAuthorizedKeysOutsideHome
	}
	now, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("checking authorized_keys: %w", err)
	}
	if !os.SameFile(fi, now) {
		return errAuthorizedKeysChanged
	}
	return nil
}

// homeRoots is home as given and with its own symlinks resolved.
func homeRoots(home string) []string {
	roots := []string{filepath.Clean(home)}
	if real, err := filepath.EvalSymlinks(home); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	return roots
}

// openNoFollow opens path read-only without following a final symlink and
// without blocking on a FIFO (O_NONBLOCK does not change reads of a
// regular file).
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// parseAuthorizedKeys parses data without a digest key: option values are
// not in the tokens.
func parseAuthorizedKeys(data []byte, display string) []Signal {
	return mergeAuthorizedKeys(nil, map[string]*keyState{}, data, display, nil)
}

// keyState is what the lines seen so far say about one key.
type keyState struct {
	pos int // index in signals
	// acceptedForced: some line whose options sshd accepts sets command=.
	// unforced: some line, whatever its options, does not set command=.
	acceptedForced, unforced bool
	// Like unforced, each is set by any line, whatever its options, so the
	// key's options class is the widest any line could grant: some line
	// has no from=, no expiry-time=, port forwarding left on, or
	// cert-authority.
	unsourced, unexpiring, portForwarding, certAuthority bool
	// uncertain: some line the parser is not sure sshd reads the same way
	// (see authorizedKey.uncertain); the forced state is then unknown.
	uncertain bool
	// lines are the distinct per-line option token lists in file order
	// (first occurrence; a later identical line is shadowed by it), seen
	// keys them by their joined form.
	lines [][]string
	seen  map[string]bool
}

// Key options class tokens (Meta.KeyOptions). The restrictions narrow what
// a key may do; losing one widens access. cert-authority is a grant:
// gaining it widens access (any certificate the key signs may log in).
const (
	keyOptCertAuthority    = "cert-authority"
	keyOptExpiry           = "expiry"
	keyOptForced           = "forced"
	keyOptFrom             = "from"
	keyOptNoPortForwarding = "no-port-forwarding"
	// keyOptNone is the class of a key with no restriction and no grant.
	keyOptNone = "none"
)

// keyOptions is the key's options class: a sorted comma list of the
// restrictions every line has (forced only when forcedCommand is true) and
// the grants any line has, or "none".
func (st *keyState) keyOptions() string {
	var toks []string
	if st.certAuthority {
		toks = append(toks, keyOptCertAuthority)
	}
	if !st.unexpiring {
		toks = append(toks, keyOptExpiry)
	}
	if f := st.forcedCommand(); f != nil && *f {
		toks = append(toks, keyOptForced)
	}
	if !st.unsourced {
		toks = append(toks, keyOptFrom)
	}
	if !st.portForwarding {
		toks = append(toks, keyOptNoPortForwarding)
	}
	if len(toks) == 0 {
		return keyOptNone
	}
	return strings.Join(toks, ",")
}

// keyOptionsOf is the options class stored in m; a row written before the
// class existed falls back to its forced-command flag alone.
func keyOptionsOf(m Meta) string {
	if m.KeyOptions != "" {
		return m.KeyOptions
	}
	if m.ForcedCommand != nil && *m.ForcedCommand {
		return keyOptForced
	}
	return keyOptNone
}

// keyAccessChange compares two options classes: changed when they differ,
// widened when the new one lost a restriction or gained a grant (or a
// class token is unknown). A change that is not a widening is a narrowing.
func keyAccessChange(before, after string) (changed, widened bool) {
	if before == after {
		return false, false
	}
	set := func(class string) map[string]bool {
		m := map[string]bool{}
		for _, t := range strings.Split(class, ",") {
			if t != keyOptNone && t != "" {
				m[t] = true
			}
		}
		return m
	}
	b, a := set(before), set(after)
	for t := range b {
		switch t {
		case keyOptExpiry, keyOptForced, keyOptFrom, keyOptNoPortForwarding:
			if !a[t] {
				return true, true // a restriction was lost
			}
		case keyOptCertAuthority:
		default:
			return true, true // unknown token: fail toward alerting
		}
	}
	for t := range a {
		switch t {
		case keyOptExpiry, keyOptForced, keyOptFrom, keyOptNoPortForwarding:
		case keyOptCertAuthority:
			if !b[t] {
				return true, true // a grant was gained
			}
		default:
			return true, true
		}
	}
	return true, false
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
	case st.uncertain:
		return nil // fail safe: some line may be read differently by sshd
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
// index tracks each fingerprint's signal, forced-command state and option
// lines. digestKey keys the option-value digests (nil: no values).
func mergeAuthorizedKeys(signals []Signal, index map[string]*keyState, data []byte, display string, digestKey []byte) []Signal {
	return mergeAuthorizedKeysFile(signals, index, data, display, digestKey, false)
}

// mergeAuthorizedKeysFile is mergeAuthorizedKeys for one file; skippable
// (a file sshd with StrictModes may refuse) makes every line uncertain.
func mergeAuthorizedKeysFile(signals []Signal, index map[string]*keyState, data []byte, display string, digestKey []byte, skippable bool) []Signal {
	for _, raw := range strings.Split(string(data), "\n") {
		// sshd skips space and tab, then a comment or an empty line.
		if line := strings.TrimLeft(raw, " \t"); line == "" || line[0] == '#' {
			continue
		}
		e, ok := parseAuthorizedKeyLine(raw)
		if !ok {
			continue
		}
		if skippable {
			e.uncertain = true
		}
		st, dup := index[e.fingerprint]
		if !dup {
			st = &keyState{pos: len(signals), seen: map[string]bool{}}
			index[e.fingerprint] = st
		}
		toks := lineTokens(e.opts, e.uncertain, raw, digestKey)
		st.uncertain = st.uncertain || e.uncertain
		if j := strings.Join(toks, ","); !st.seen[j] {
			st.seen[j] = true
			st.lines = append(st.lines, toks)
		}
		switch {
		case !e.forced:
			st.unforced = true
		case e.optsValid && e.keyParses:
			st.acceptedForced = true
		}
		st.unsourced = st.unsourced || !e.from
		st.unexpiring = st.unexpiring || !e.expiry
		st.portForwarding = st.portForwarding || !e.noPortForwarding
		st.certAuthority = st.certAuthority || e.certAuthority
		if dup {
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
				KeyOptions:    st.keyOptions(),
				Path:          display,
			},
		})
	}
	for _, st := range index {
		m := &signals[st.pos].Meta
		m.ForcedCommand, m.KeyOptions, m.KeyLines = st.forcedCommand(), st.keyOptions(), st.keyLines()
	}
	return signals
}

type authorizedKey struct {
	keyType, fingerprint, comment string
	// forced: the options set command=. optsValid: sshd would accept the
	// options (always true without options).
	forced, optsValid bool
	// from, expiry: the options set from= / expiry-time=.
	// noPortForwarding: restrict or no-port-forwarding, not re-enabled by
	// a later port-forwarding. certAuthority: the line is a CA key.
	from, expiry, noPortForwarding, certAuthority bool
	// opts is the raw options field, kept in memory only to derive the
	// line's option tokens; it is never returned.
	opts string
	// uncertain: the parser cannot be sure sshd reads this line the same
	// way: a byte other than printable ASCII, space or tab anywhere in the
	// line; options it cannot parse or that pass an sshd limit; a key blob
	// that only a lenient base64 decoder reads, is not canonical, or does
	// not parse; a type field that is not the blob's own type or an sshd
	// alias for it; or (set by the caller) a file sshd with StrictModes may
	// skip. Fail safe: the key's forced state is unknown, any change to the
	// key is a widening, and the line never shadows later lines.
	uncertain bool
	// keyParses: the blob parses as a public key of its type (x/crypto/ssh).
	// Used only to trust a forced command: x/crypto is stricter than sshd
	// in places (RSA exponent > 24 bits), so it never decides whether a key
	// is listed.
	keyParses bool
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
	// Byte-class rule: the line is certain only when every byte is
	// printable ASCII, space or tab. Any other byte (a control byte such as
	// \r, \v, \f or NUL, DEL, any non-ASCII byte) is somewhere sshd may read
	// differently, so the line is uncertain. It is still parsed leniently
	// (ASCII white space trimmed, the blob read past it) so a key is listed
	// rather than hidden.
	outside := !printableASCIILine(line)
	// sshd reads each line as a C string: nothing after a NUL counts.
	line, _, _ = strings.Cut(line, "\x00")
	line = strings.Trim(line, asciiSpace)
	k, ok := parseAuthorizedKeyFields(line)
	// The parser models OpenSSH 7.8+. Older sshd split fields only at a
	// space, so a tab inside the line (between fields) is read differently
	// there: fail safe, the line is uncertain.
	if ok && (outside || strings.ContainsRune(line, '\t')) {
		k.uncertain = true
	}
	return k, ok
}

// asciiSpace is the white space trimmed from a line's ends: ASCII only,
// never Unicode white space.
const asciiSpace = " \t\n\v\f\r"

// printableASCIILine reports whether every byte of s is printable ASCII
// (0x21-0x7E), space or tab.
func printableASCIILine(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c != ' ' && c != '\t' && (c < 0x21 || c > 0x7e) {
			return false
		}
	}
	return true
}

// parseAuthorizedKeyFields parses a trimmed line: a key alone, or options
// then a key.
func parseAuthorizedKeyFields(line string) (authorizedKey, bool) {
	if k, ok := parseKeyFields(line); ok {
		k.optsValid = true
		return k, true
	}
	opts, rest := splitOptions(line)
	k, ok := parseKeyFields(rest)
	if !ok {
		return authorizedKey{}, false
	}
	k.opts = opts
	k.forced = hasForcedCommand(opts)
	k.optsValid = optionsValid(opts)
	k.uncertain = k.uncertain || !k.optsValid
	for _, opt := range splitOptionList(opts) {
		name, _, hasValue := strings.Cut(strings.ToLower(opt), "=")
		switch {
		case hasValue && name == "from":
			k.from = true
		case hasValue && name == "expiry-time":
			k.expiry = true
		case hasValue:
		case name == "restrict", name == "no-port-forwarding":
			k.noPortForwarding = true
		case name == "port-forwarding":
			k.noPortForwarding = false
		case name == "cert-authority":
			k.certAuthority = true
		}
	}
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
		if v == "any" { // a2tun: SSH_TUNID_ANY
			return true
		}
		return strtonumOK(v, 0, sshTunIDMax) // a2tun
	case "environment":
		envName, _, ok := strings.Cut(v, "=")
		return ok && validEnvName(envName)
	case "permitopen", "permitlisten":
		// sshd splits with hpdelim2 (at the first ':' or '/', the host
		// keeping its brackets, which count toward NI_MAXHOST). That is
		// not copied: a value with '/', '[' or ']' is uncertain (fail
		// safe; see the fail-safe rule in the docs).
		if strings.ContainsAny(v, "/[]") {
			return false
		}
	}
	switch name {
	case "permitopen":
		host, port, ok := cutOptionHostPort(v)
		return ok && host != "" && len(host) < sshMaxHost && validOptionPort(port)
	case "permitlisten":
		host, port, ok := cutOptionHostPort(v)
		if !ok {
			return validOptionPort(v)
		}
		return host != "" && len(host) < sshMaxHost && validOptionPort(port)
	}
	return true
}

// sshTunIDMax is SSH_TUNID_MAX (misc.h).
const sshTunIDMax = 0x7fffffff - 2

// validExpiryTime mirrors parse_absolute_time: YYYYMMDD, YYYYMMDDHHMM or
// YYYYMMDDHHMMSS, optionally followed by one Z or UTC suffix in any case
// (sshd compares it with strcasecmp). The fields are range-checked the way
// glibc strptime reads them (month 1-12, day 1-31, hour 0-23, minute
// 0-59, second 0-61); mktime then normalizes a day past the month's end,
// so 20270231 is accepted, as sshd accepts it.
func validExpiryTime(v string) bool {
	switch {
	case len(v) > 1 && asciiEqualFold(v[len(v)-1:], "z"):
		v = v[:len(v)-1]
	case len(v) > 3 && asciiEqualFold(v[len(v)-3:], "utc"):
		v = v[:len(v)-3]
	}
	if len(v) != 8 && len(v) != 12 && len(v) != 14 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	// sshd refuses a time at or before the epoch; any local time zone
	// could put a date before 1970-01-02 there, so it is refused here too
	// (the line is then uncertain).
	if v[:8] < "19700102" {
		return false
	}
	field := func(i int) int { return int(v[i]-'0')*10 + int(v[i+1]-'0') }
	if m, d := field(4), field(6); m < 1 || m > 12 || d < 1 || d > 31 {
		return false
	}
	if len(v) >= 12 && (field(8) > 23 || field(10) > 59) {
		return false
	}
	return len(v) < 14 || field(12) <= 61
}

// asciiEqualFold compares s with the lowercase ASCII string lower,
// ignoring ASCII case only, as strcasecmp does in the C locale (no
// Unicode folding: U+017F is not an s).
func asciiEqualFold(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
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
	// a2port also resolves a service name (getservbyname); the services
	// database is not read here, so a name is not taken as valid: the line
	// then counts as rejected, which keeps it from shadowing later lines
	// and makes a forced command on it unknown, both on the safe side.
	// handle_permit refuses port 0.
	return strtonumOK(p, 1, 65535)
}

// strtonumOK mirrors OpenBSD strtonum over strtoll in base 10: optional
// leading white space and sign, then digits only, within [lo, hi].
func strtonumOK(s string, lo, hi int64) bool {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	if s == "" {
		return false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return false
	}
	return n >= lo && n <= hi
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
	sshOnceOptions  = map[string]bool{"command": true, "from": true, "principals": true}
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
	seen := map[string]bool{}
	count := map[string]int{}
	envNames := map[string]bool{}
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
			// sshd refuses a second command, from or principals clause.
			if sshOnceOptions[name] && seen[name] {
				return false
			}
			seen[name] = true
			count[name]++
			// Order-dependent duplicates (sshd: the last tunnel= wins, the
			// first environment= for a name wins) are not modeled: the
			// line is uncertain.
			if name == "tunnel" && count[name] > 1 {
				return false
			}
			if name == "environment" {
				envName, _, _ := strings.Cut(value.String(), "=")
				if envNames[envName] {
					return false
				}
				envNames[envName] = true
			}
		case name != "" && !sshFlagOptions[name]:
			return false
		}
		if j == len(opts) {
			// sshd's limits (auth-options.c): SSH_AUTHOPT_ENV_MAX
			// environment strings, SSH_AUTHOPT_PERMIT_MAX permit entries.
			return count["environment"] <= sshEnvMax && count["permitopen"] <= sshPermitMax && count["permitlisten"] <= sshPermitMax
		}
		if opts[j] != ',' {
			return false
		}
		i = j + 1
	}
}

// sshd limits on one options field (auth-options.c, misc.h).
const (
	sshEnvMax    = 1024 // SSH_AUTHOPT_ENV_MAX
	sshPermitMax = 4096 // SSH_AUTHOPT_PERMIT_MAX
	sshMaxHost   = 1025 // NI_MAXHOST: a permit host must be shorter
)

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
	// The type field may be any type-like token: older sshd accepted short
	// names (RSA, DSA, ED25519, ECDSA) in any case, and a name this parser
	// does not know is still listed under the blob's key. Anything but the
	// blob's own type or an sshd alias makes the line uncertain (below).
	if !isTypeToken(typ) || b64 == "" {
		return authorizedKey{}, false
	}
	compact := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\v', '\f', '\r':
			return -1
		}
		return r
	}, b64)
	// Strict first, like sshd's decoder (non-zero trailing bits are
	// rejected). A spelling only a lenient decoder reads (non-zero trailing
	// bits, missing padding) is still listed, as uncertain: how a blob is
	// spelled never hides a key (fail-safe rule).
	uncertain := false
	blob, err := base64.StdEncoding.Strict().DecodeString(compact)
	if err != nil {
		uncertain = true
		blob, err = base64.StdEncoding.DecodeString(compact)
		if err != nil {
			blob, err = base64.RawStdEncoding.DecodeString(compact)
		}
	}
	if err != nil {
		return authorizedKey{}, false
	}
	blobType, ok := blobOwnType(blob)
	if !ok || len(blob) < 4+len(blobType)+minKeyBody {
		return authorizedKey{}, false
	}
	// Certain only when the type field is exactly the blob's own type or an
	// alias sshd accepts for it. Any other name (webauthn-ssh-ed25519, a
	// type of another key) may be refused by sshd, so the line is listed
	// under the blob's key as uncertain and never hides later lines.
	if typ != blobType && keyTypeAliases[typ] != blobType {
		uncertain = true
	}
	// Fingerprint the key's canonical encoding, as ssh-keygen -l does: sshd
	// compares key values, so one key spelled two ways (an RSA number
	// padded with zero bytes) is one key. A blob that is not already
	// canonical, or that does not parse, is uncertain (fail-safe rule).
	pk, perr := ssh.ParsePublicKey(blob)
	switch {
	case perr != nil:
		uncertain = true
		// x/crypto refuses some ssh-rsa keys sshd accepts (exponent over
		// 24 bits, under 3, or even): canonicalize those by hand so one
		// key spelled with padded numbers is still one key.
		if blobType == "ssh-rsa" {
			if canon, ok := canonicalRSABlob(blob); ok {
				blob = canon
			}
		}
	default:
		if canon := pk.Marshal(); !bytes.Equal(canon, blob) {
			uncertain = true
			blob = canon
		}
	}
	sum := sha256.Sum256(blob)
	return authorizedKey{
		uncertain:   uncertain,
		keyParses:   perr == nil,
		keyType:     blobType,
		fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]),
		comment:     redactComment(comment),
	}, true
}

// sshMaxBignum is sshd's bound on an mpint (SSHBUF_MAX_BIGNUM, 16384 bits),
// plus the one 0x00 a positive number with its high bit set carries.
const sshMaxBignum = 16384/8 + 1

// canonicalRSABlob re-encodes an ssh-rsa blob (string "ssh-rsa", mpint e,
// mpint n, nothing after) the way sshd reads it: leading zero bytes of e
// and n stripped, one 0x00 kept when the high bit is set. ok is false when
// the blob is not exactly that shape, an mpint is negative (high bit set
// with no 0x00 first) or past sshd's size bound: sshd refuses those, and
// the blob is then fingerprinted as written (still uncertain).
func canonicalRSABlob(blob []byte) ([]byte, bool) {
	rest := blob
	next := func() ([]byte, bool) {
		if len(rest) < 4 {
			return nil, false
		}
		n := binary.BigEndian.Uint32(rest)
		if n > sshMaxBignum+16 || int(n) > len(rest)-4 {
			return nil, false
		}
		v := rest[4 : 4+int(n)]
		rest = rest[4+int(n):]
		return v, true
	}
	typ, ok := next()
	if !ok || string(typ) != "ssh-rsa" {
		return nil, false
	}
	out := binary.BigEndian.AppendUint32(nil, uint32(len(typ))) //nolint:gosec // G115: "ssh-rsa"
	out = append(out, typ...)
	for i := 0; i < 2; i++ {
		v, ok := next()
		if !ok || len(v) > sshMaxBignum || (len(v) > 0 && v[0]&0x80 != 0) {
			return nil, false
		}
		for len(v) > 0 && v[0] == 0 {
			v = v[1:]
		}
		if len(v) > 0 && v[0]&0x80 != 0 {
			v = append([]byte{0}, v...)
		}
		out = binary.BigEndian.AppendUint32(out, uint32(len(v))) //nolint:gosec // G115: bounded by sshMaxBignum
		out = append(out, v...)
	}
	if len(rest) != 0 {
		return nil, false
	}
	return out, true
}

// keyTypeAliases are the type-field names sshd accepts for a key blob of
// another type: the RSA signature algorithms and the one webauthn name.
// The list is exact; there is no prefix rule.
var keyTypeAliases = map[string]string{
	"rsa-sha2-256":                                "ssh-rsa",
	"rsa-sha2-512":                                "ssh-rsa",
	"rsa-sha2-256-cert-v01@openssh.com":           "ssh-rsa-cert-v01@openssh.com",
	"rsa-sha2-512-cert-v01@openssh.com":           "ssh-rsa-cert-v01@openssh.com",
	"webauthn-sk-ecdsa-sha2-nistp256@openssh.com": "sk-ecdsa-sha2-nistp256@openssh.com",
}

// blobOwnType returns the type name a decoded key blob starts with (an SSH
// wire string), when it has the shape of a type name, so random base64 is
// not fingerprinted.
func blobOwnType(blob []byte) (string, bool) {
	if len(blob) < 4 {
		return "", false
	}
	n := binary.BigEndian.Uint32(blob)
	if n == 0 || n > maxKeyTypeLen || int(n) > len(blob)-4 {
		return "", false
	}
	t := string(blob[4 : 4+int(n)])
	return t, isKeyType(t)
}

// commentRedacted stands for an authorized_keys comment. The comment is
// free text written by whoever added the key, and no shape check can tell
// a label from a private word or a token the scrubber does not know, so
// its text is never kept: only whether there is one.
const commentRedacted = "[redacted]"

// redactComment returns commentRedacted for a present comment and "" for
// none.
func redactComment(comment string) string {
	if comment == "" {
		return ""
	}
	return commentRedacted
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
// isTypeToken reports whether s looks like a key type field of any sshd
// version: letters of either case, digits and - . @ _ +, bounded. It never
// reaches a signal (the reported type is the blob's own).
func isTypeToken(s string) bool {
	if s == "" || len(s) > maxKeyTypeLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '.' && c != '@' && c != '_' && c != '+' {
			return false
		}
	}
	return true
}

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
	for _, opt := range splitOptionList(opts) {
		if strings.HasPrefix(strings.ToLower(strings.Trim(opt, " \t")), "command=") {
			return true
		}
	}
	return false
}

// splitOptionList splits an options field at the commas outside quotes
// (only \" escapes a quote, as in sshd). It always returns at least one
// element.
func splitOptionList(opts string) []string {
	var out []string
	inQuote := false
	start := 0
	for i := 0; i < len(opts); i++ {
		switch {
		case isEscapedQuote(opts, i):
			i++ // skip the escaped quote; i+1 < len(opts) was checked
		case opts[i] == '"':
			inQuote = !inQuote
		case opts[i] == ',' && !inQuote:
			out = append(out, opts[start:i])
			start = i + 1
		}
	}
	return append(out, opts[start:])
}
