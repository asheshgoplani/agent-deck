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
	"path/filepath"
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

// createDigestKey writes a new key to a temporary 0600 file in the same
// directory and hard-links it into place, so path only ever holds a whole
// key; when another process linked its key first, that key is loaded.
func createDigestKey(path string) ([]byte, error) {
	key := make([]byte, digestKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("creating digest key: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".obs-digest-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("creating digest key: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) //nolint:errcheck // best effort: the temp name is unlinked once linked or on failure
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("writing digest key: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("writing digest key: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("writing digest key: %w", err)
	}
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return LoadOrCreateDigestKey(path)
		}
		return nil, fmt.Errorf("creating digest key: %w", err)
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
// tunnel are restrictions; permitopen and permitlisten are allow lists
// ("r:<name>" plus one "p:<name>=<digest>" per entry); each environment=
// is a grant. The on-by-default permissions left
// on after restrict / no-<flag> / <flag> (in order) are grants, as are
// cert-authority and no-touch-required; verify-required is a restriction,
// and so is "uncertain" when the parser cannot be sure how sshd reads the
// line (options it cannot parse or past an sshd limit, a leading character
// other than space or tab; see authorizedKey.uncertain), digesting the
// whole raw line.
func lineTokens(opts string, uncertain bool, rawLine string, key []byte) []string {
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
				// restrict also sets sshd's restricted flag (no tunnel
				// forwarding, future restrictions), which no per-flag
				// option turns back on.
				toks = append(toks, "r:restrict")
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
		// An allow list: "r:<name>" says the line has one, and each entry
		// is "p:<name>=<digest>"; a line is no wider when its entries are
		// a subset of the other line's (lineNoWider).
		toks = append(toks, "r:"+name)
		for _, v := range values {
			toks = append(toks, "p:"+name+optionDigest(key, name, v))
		}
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
	if uncertain {
		// The digest covers the whole line as sshd sees it, so any edit to
		// an uncertain line changes the token.
		toks = append(toks, "r:uncertain"+optionDigest(key, "uncertain", rawLine))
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

// keyLines returns the key's distinct option lines in file order.
func (st *keyState) keyLines() [][]string {
	return st.lines
}

func tokenSet(line []string) map[string]bool {
	m := make(map[string]bool, len(line))
	for _, t := range line {
		m[t] = true
	}
	return m
}

// lineNoWider reports whether line n grants no more than line o: n has
// every restriction o has and no grant o lacks.
func lineNoWider(n, o []string) bool {
	ns, osSet := tokenSet(n), tokenSet(o)
	for t := range osSet {
		if strings.HasPrefix(t, "r:") && !ns[t] {
			return false
		}
	}
	for t := range ns {
		switch {
		case strings.HasPrefix(t, "r:") || osSet[t]:
		case strings.HasPrefix(t, "p:"):
			// An allow-list entry o lacks widens only when o has that
			// list; o without it allows everything.
			name, _, _ := strings.Cut(t[2:], "=")
			if osSet["r:"+name] {
				return false
			}
		default:
			return false // a grant, or a token of unknown shape
		}
	}
	return true
}

func joinLine(l []string) string { return strings.Join(l, ",") }

// lineCondition is the part of a line that decides whether sshd uses it
// for a login, as one opaque key: from=, expiry-time= and principals= (a
// non-matching one makes sshd move on to the next line), whether sshd
// rejects the options (it then skips the line; the parser may be unsure,
// so this is a condition too), and cert-authority (such a line matches
// certificates, not the key). "" is a line every login matches.
func lineCondition(line []string) string {
	var parts []string
	for _, t := range line {
		name, _, _ := strings.Cut(t, "=")
		switch name {
		case "r:from", "r:expiry-time", "r:principals", "r:uncertain", "g:cert-authority":
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, ",")
}

// maxLinePairs bounds the pairwise comparison; past it a change counts as
// widened (on the safe side).
const maxLinePairs = 1 << 20

// keyLinesChange compares the stored and current option lines, both in
// file order. changed when the lists differ. widened when some login could
// get more than it did before. sshd uses the first line whose condition
// (lineCondition) holds for the login. The conditions are opaque digests,
// so each distinct condition is taken as true or false independently, a
// superset of what a real login can meet; lines with the same condition
// hold or fail together, in both lists. widened when, for some such choice,
// the line a login gets now is wider than the line it got before
// (lineNoWider), or it gets a line now and got none before.
func keyLinesChange(before, after [][]string) (changed, widened bool) {
	changed = len(before) != len(after)
	for i := 0; !changed && i < len(after); i++ {
		changed = joinLine(after[i]) != joinLine(before[i])
	}
	if !changed {
		return false, false
	}
	// Fail safe: any change to a key with a line the parser is not sure
	// about is a widening, and so is any change to a key with a
	// cert-authority line (certificate logins skip plain lines and plain
	// logins skip CA lines; the model below does not split the two).
	if hasUncertainLine(before) || hasUncertainLine(after) || hasToken(before, "g:cert-authority") || hasToken(after, "g:cert-authority") {
		return true, true
	}
	if (len(before)+1)*len(after) > maxLinePairs {
		return true, true
	}
	conds := func(lines [][]string) ([]string, map[string]int) {
		out := make([]string, len(lines))
		first := map[string]int{}
		for i, l := range lines {
			out[i] = lineCondition(l)
			if _, ok := first[out[i]]; !ok {
				first[out[i]] = i
			}
		}
		return out, first
	}
	oldConds, oldFirst := conds(before)
	newConds, newFirst := conds(after)
	// mustFail reports whether cond is the condition of a line before
	// position at, so it has to fail for the line at to be used.
	mustFail := func(first map[string]int, cond string, at int) bool {
		i, ok := first[cond]
		return ok && i < at
	}
	for j, nc := range newConds {
		// The new line j is used: its condition holds, every earlier new
		// condition fails ("" never fails, and a condition cannot both).
		if mustFail(newFirst, nc, j) || mustFail(newFirst, "", j) {
			continue
		}
		// Before, no line matched: every old condition failed.
		if _, uncond := oldFirst[""]; !uncond {
			if _, clash := oldFirst[nc]; !clash {
				return true, true
			}
		}
		for i, oc := range oldConds {
			if mustFail(oldFirst, oc, i) || mustFail(oldFirst, "", i) {
				continue // never used
			}
			// Both used: nc and oc hold; earlier conditions of each list
			// fail, which must not include nc or oc.
			if mustFail(oldFirst, nc, i) || mustFail(newFirst, oc, j) {
				continue
			}
			if !lineNoWider(after[j], before[i]) {
				return true, true
			}
		}
	}
	return true, false
}

// hasUncertainLine reports whether any line carries the r:uncertain token.
func hasUncertainLine(lines [][]string) bool {
	for _, l := range lines {
		for _, t := range l {
			if name, _, _ := strings.Cut(t, "="); name == "r:uncertain" {
				return true
			}
		}
	}
	return false
}

// hasToken reports whether any line carries tok exactly.
func hasToken(lines [][]string, tok string) bool {
	for _, l := range lines {
		for _, t := range l {
			if t == tok {
				return true
			}
		}
	}
	return false
}

// unkeyedValueOption reports whether lines hold an option value token
// without a digest (collected without a digest key): a change of that
// value cannot be seen.
func unkeyedValueOption(lines [][]string) bool {
	for _, l := range lines {
		for _, t := range l {
			switch t {
			case "r:command", "r:from", "r:expiry-time", "r:principals", "r:tunnel",
				"p:permitopen", "p:permitlisten", "g:environment", "r:uncertain":
				return true
			}
		}
	}
	return false
}
