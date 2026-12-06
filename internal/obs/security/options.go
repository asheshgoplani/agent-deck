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
	if !optsValid {
		// The digest covers the whole options field, so any edit to a
		// rejected line (the edit that makes sshd accept it included, even
		// one this parser still cannot validate) changes the token.
		toks = append(toks, "r:rejected"+optionDigest(key, "rejected", opts))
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

// unconditional reports whether sshd would use the line for every source:
// options it accepts, no from=, no expiry-time= (both make sshd move on to
// the next line) and not a cert-authority line (it matches certificates,
// not the key). Lines after an unconditional line are never used.
func unconditional(line []string) bool {
	for _, t := range line {
		name, _, _ := strings.Cut(t, "=")
		switch name {
		case "r:from", "r:expiry-time", "r:rejected", "g:cert-authority":
			return false
		}
	}
	return true
}

func joinLine(l []string) string { return strings.Join(l, ",") }

// keyLinesChange compares the stored and current option lines, both in
// file order (sshd uses the first line whose from= and expiry-time= let
// the login through). changed when the lists differ. The change is a
// narrowing (not widened) only in these shapes, each checked for every
// source:
//   - same length, each line no wider than the line it replaces;
//   - lines removed, the rest unchanged in order: a removed line that an
//     earlier unconditional line already shadowed is fine, else every later
//     remaining line must be no wider than it (its sources fall through);
//   - lines inserted, the rest unchanged in order: an inserted line behind
//     an unconditional line is never used, else it must be no wider than
//     every later line, and a later line must be unconditional (otherwise
//     sources that matched no line before now get in).
//
// Anything else (reordering, mixed edits) counts as widened, on the safe
// side.
func keyLinesChange(before, after [][]string) (changed, widened bool) {
	if len(before) == len(after) {
		same, pointwise := true, true
		for i := range after {
			if joinLine(after[i]) != joinLine(before[i]) {
				same = false
				if !lineNoWider(after[i], before[i]) {
					pointwise = false
				}
			}
		}
		if same {
			return false, false
		}
		return true, !pointwise
	}
	if len(after) < len(before) {
		return true, !removalNoWider(before, after)
	}
	return true, !insertionNoWider(before, after)
}

// subsequence returns, for each line of short, its index in long, matching
// identical lines in order; ok is false when short is not a subsequence.
func subsequence(long, short [][]string) (idx []int, ok bool) {
	j := 0
	for i := 0; i < len(long) && j < len(short); i++ {
		if joinLine(long[i]) == joinLine(short[j]) {
			idx = append(idx, i)
			j++
		}
	}
	return idx, j == len(short)
}

func removalNoWider(before, after [][]string) bool {
	idx, ok := subsequence(before, after)
	if !ok {
		return false
	}
	kept := make(map[int]bool, len(idx))
	for _, i := range idx {
		kept[i] = true
	}
	shadowed := false
	for d := range before {
		if !kept[d] && !shadowed {
			for _, i := range idx {
				if i > d && !lineNoWider(before[i], before[d]) {
					return false
				}
			}
		}
		if unconditional(before[d]) {
			shadowed = true
		}
	}
	return true
}

func insertionNoWider(before, after [][]string) bool {
	idx, ok := subsequence(after, before)
	if !ok {
		return false
	}
	old := make(map[int]bool, len(idx))
	for _, i := range idx {
		old[i] = true
	}
	shadowed := false
	for k := range after {
		if !old[k] && !shadowed {
			laterUnconditional := false
			for j := k + 1; j < len(after); j++ {
				if !lineNoWider(after[k], after[j]) {
					return false
				}
				if unconditional(after[j]) {
					laterUnconditional = true
				}
			}
			if !laterUnconditional {
				return false
			}
		}
		if unconditional(after[k]) {
			shadowed = true
		}
	}
	return true
}

// unkeyedValueOption reports whether lines hold an option value token
// without a digest (collected without a digest key): a change of that
// value cannot be seen.
func unkeyedValueOption(lines [][]string) bool {
	for _, l := range lines {
		for _, t := range l {
			switch t {
			case "r:command", "r:from", "r:expiry-time", "r:principals", "r:tunnel",
				"p:permitopen", "p:permitlisten", "g:environment", "r:rejected":
				return true
			}
		}
	}
	return false
}
