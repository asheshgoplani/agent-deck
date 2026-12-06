package security

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
)

// errNoDigestKey reports that authorized_keys option values were not
// compared: Env.DigestKey was empty, so the option tokens carry no values
// and a value change (a different forced command, from= or expiry-time=)
// cannot be seen. The keys themselves are still listed.
var errNoDigestKey = errors.New("authorized_keys option values not compared: no digest key")

// digestKeySize is the size of the option-value digest key.
const digestKeySize = 32

// LoadOrCreateDigestKey returns the option-value digest key stored at
// path, creating it (digestKeySize random bytes, mode 0600) when missing.
// The key must stay outside the signal table and any snapshot: with it, a
// short option value (a forced command) could be guessed from its stored
// digest. A file that is a symlink, not regular, readable or writable by
// group or others, or of the wrong size is refused.
func LoadOrCreateDigestKey(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return createDigestKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("opening digest key: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("checking digest key: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || fi.Size() != digestKeySize {
		return nil, errors.New("digest key file must be a regular 0600 file of 32 bytes")
	}
	key := make([]byte, digestKeySize)
	if _, err := io.ReadFull(f, key); err != nil {
		return nil, fmt.Errorf("reading digest key: %w", err)
	}
	return key, nil
}

func createDigestKey(path string) ([]byte, error) {
	key := make([]byte, digestKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("creating digest key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("creating digest key: %w", err)
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("writing digest key: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("writing digest key: %w", err)
	}
	return key, nil
}

// optionDigest is "=<16 hex>" of HMAC-SHA256(key, name NUL value), or ""
// without a key (the value is then not represented at all).
func optionDigest(key []byte, name, value string) string {
	if len(key) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(name + "\x00" + value))
	return "=" + hex.EncodeToString(m.Sum(nil)[:8])
}

// permissionFlags are sshd's on-by-default permissions that restrict and
// no-<flag> turn off and <flag> turns back on (auth-options.c).
var permissionFlags = []string{"agent-forwarding", "port-forwarding", "pty", "user-rc", "x11-forwarding"}

// lineTokens is one authorized_keys line's access as sorted tokens:
// "r:<name>" for a restriction (a line with more restrictions grants
// less) and "g:<name>" for a grant. Value options carry "=<digest>" of the
// raw value (never the value): command, from, expiry-time, principals and
// tunnel are restrictions; permitopen and permitlisten are one
// restriction over the sorted set of their values (another set may be
// wider); each environment= is a grant. The on-by-default permissions left
// on after restrict / no-<flag> / <flag> (in order) are grants, as are
// cert-authority and no-touch-required; verify-required is a restriction,
// and so is "rejected" when sshd would reject the options (the line then
// grants nothing).
func lineTokens(opts string, optsValid bool, key []byte) []string {
	perm := map[string]bool{}
	for _, f := range permissionFlags {
		perm[f] = true
	}
	var (
		toks                    []string
		certAuth, noTouch, verf bool
	)
	multi := map[string][]string{}
	if opts != "" {
		for _, opt := range splitOptionList(opts) {
			name, value, hasValue := strings.Cut(opt, "=")
			name = strings.ToLower(name)
			if hasValue {
				switch name {
				case "command", "from", "expiry-time", "principals", "tunnel":
					toks = append(toks, "r:"+name+optionDigest(key, name, value))
				case "permitopen", "permitlisten":
					multi[name] = append(multi[name], value)
				case "environment":
					toks = append(toks, "g:environment"+optionDigest(key, name, value))
				}
				continue
			}
			switch name {
			case "restrict":
				for f := range perm {
					perm[f] = false
				}
			case "cert-authority":
				certAuth = true
			case "no-touch-required":
				noTouch = true
			case "touch-required":
				noTouch = false
			case "verify-required":
				verf = true
			case "no-verify-required":
				verf = false
			default:
				if f, ok := strings.CutPrefix(name, "no-"); ok {
					if _, known := perm[f]; known {
						perm[f] = false
					}
				} else if _, known := perm[name]; known {
					perm[name] = true
				}
			}
		}
	}
	for name, values := range multi {
		sort.Strings(values)
		toks = append(toks, "r:"+name+optionDigest(key, name, strings.Join(values, "\x00")))
	}
	for f, on := range perm {
		if on {
			toks = append(toks, "g:"+f)
		}
	}
	if certAuth {
		toks = append(toks, "g:cert-authority")
	}
	if noTouch {
		toks = append(toks, "g:no-touch-required")
	}
	if verf {
		toks = append(toks, "r:verify-required")
	}
	if !optsValid {
		toks = append(toks, "r:rejected")
	}
	sort.Strings(toks)
	return dedupeSorted(toks)
}

func dedupeSorted(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// keyLines returns the key's distinct option lines, sorted.
func (st *keyState) keyLines() [][]string {
	keys := make([]string, 0, len(st.lines))
	for k := range st.lines {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([][]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, st.lines[k])
	}
	return out
}

// lineNoWider reports whether line n grants no more than line o: n has
// every restriction o has and no grant o lacks.
func lineNoWider(n, o map[string]bool) bool {
	for t := range o {
		if strings.HasPrefix(t, "r:") && !n[t] {
			return false
		}
	}
	for t := range n {
		if !strings.HasPrefix(t, "r:") && !o[t] {
			return false // a grant, or a token of unknown shape
		}
	}
	return true
}

// keyLinesChange compares stored and current option lines: changed when
// the sets differ, widened when some current line is wider than every
// stored line (it grants something no earlier line did). Removing a line,
// or adding one no wider than an existing line, is a narrowing. Line order
// (sshd uses the first line whose from= matches) is not modeled.
func keyLinesChange(before, after [][]string) (changed, widened bool) {
	toSets := func(lines [][]string) (map[string]bool, []map[string]bool) {
		joined := map[string]bool{}
		var sets []map[string]bool
		for _, l := range lines {
			joined[strings.Join(l, ",")] = true
			m := map[string]bool{}
			for _, t := range l {
				m[t] = true
			}
			sets = append(sets, m)
		}
		return joined, sets
	}
	bj, bs := toSets(before)
	aj, as := toSets(after)
	changed = len(bj) != len(aj)
	for k := range aj {
		if !bj[k] {
			changed = true
		}
	}
	if !changed {
		return false, false
	}
	for i, a := range as {
		if bj[strings.Join(after[i], ",")] {
			continue
		}
		covered := false
		for _, b := range bs {
			if lineNoWider(a, b) {
				covered = true
				break
			}
		}
		if !covered {
			return true, true
		}
	}
	return true, false
}
