package security

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

// Hostile and edge-case authorized_keys input. The parser must never panic,
// must report the forced-command flag the way sshd(8) reads the options
// (auth-options.c: inside a quoted string only \" is an escape), and must
// never return the key blob, the options or the command text.

// edBlob is a well-formed ssh-ed25519 public key blob (fixture, not a key).
var edBlob = base64.StdEncoding.EncodeToString(keyBlob("ssh-ed25519", []byte(strings.Repeat("\x22", 32))))

// tinyRSABlob is the shortest blob that passes the type check, short enough
// that the comment truncation alone cannot hide it.
var tinyRSABlob = base64.StdEncoding.EncodeToString(keyBlob("ssh-rsa", []byte{1}))

// p256Generator is the P-256 base point, uncompressed: a valid public
// point, so fixture ECDSA and sk-ECDSA blobs parse as real keys.
var p256Generator, _ = hex.DecodeString("04" +
	"6b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c296" +
	"4fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5")

// fixtureRSACert is a real, canonical ssh-rsa-cert-v01 blob: the fixture
// RSA public key rsaCanonB64, signed by an ed25519 key from a fixed seed.
func fixtureRSACert() []byte {
	raw, err := base64.StdEncoding.DecodeString(rsaCanonB64)
	if err != nil {
		panic(err)
	}
	pub, err := ssh.ParsePublicKey(raw)
	if err != nil {
		panic(err)
	}
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	if err != nil {
		panic(err)
	}
	cert := &ssh.Certificate{Key: pub, CertType: ssh.UserCert, KeyId: "fixture", ValidPrincipals: []string{"fixture"}, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(strings.NewReader(strings.Repeat("\x00", 64)), signer); err != nil {
		panic(err)
	}
	return cert.Marshal()
}

// rsaRaw, skRaw and rsaCertRaw are blobs that sshd also accepts under the
// signature-algorithm names rsa-sha2-256/512, webauthn-sk-... and
// rsa-sha2-*-cert-v01.
var (
	rsaRaw     = keyBlob("ssh-rsa", []byte{1, 0, 1}, []byte(strings.Repeat("\x7e", 64)))
	skRaw      = keyBlob("sk-ecdsa-sha2-nistp256@openssh.com", []byte("nistp256"), p256Generator, []byte("ssh:"))
	rsaCertRaw = fixtureRSACert()
	edRaw      = keyBlob("ssh-ed25519", []byte(strings.Repeat("\x22", 32)))
	rsaB64     = base64.StdEncoding.EncodeToString(rsaRaw)
	sk384Raw   = keyBlob("sk-ecdsa-sha2-nistp384@openssh.com", []byte("nistp384"), []byte(strings.Repeat("\x04", 97)), []byte("ssh:"))
	skCertRaw  = keyBlob("sk-ecdsa-sha2-nistp256-cert-v01@openssh.com", []byte(strings.Repeat("\x02", 32)))
	mldsaRaw   = keyBlob("ssh-mldsa44-ed25519", []byte(strings.Repeat("\x03", 64)))
)

type keyLineCase struct {
	name    string
	line    string
	ok      bool
	forced  bool
	comment string
	fp      []byte // blob whose fingerprint must be reported, when set
	badOpts bool   // options sshd would reject: forced command is unknown
	// uncertain: the line is listed but sshd may read it differently (a
	// type field that is not the blob's own type or an sshd alias for it).
	uncertain bool
}

func keyLineCases() []keyLineCase {
	k := "ssh-ed25519 " + edBlob
	return []keyLineCase{
		{name: "empty line", line: ""},
		{name: "whitespace only", line: " \t \r "},
		{name: "options only, no key", line: `no-pty,command="x"`},
		{name: "options only, trailing space", line: `no-pty,command="x" `},
		{name: "unterminated quote", line: `command="never closed ` + k + ` c`},
		{name: "quote ending in a backslash", line: `command="x\" ` + k},
		{name: "lone backslash in options at end of line", line: `no-pty\`},
		{name: "lone backslash at end of comment", line: k + ` laptop\`, ok: true, comment: commentRedacted},
		{name: "trailing comma", line: `no-pty, ` + k, ok: true},
		{name: "trailing comma after command", line: `command="x", ` + k, ok: true, forced: true},
		{name: "leading comma", line: `,command="x" ` + k, ok: true, forced: true},
		{name: "only commas", line: `,,, ` + k, ok: true},
		{name: "very long options field", line: strings.Repeat("a", 1<<20) + " " + k, ok: true, badOpts: true},
		{name: "very long comment", line: k + " " + strings.Repeat("ab ", 1<<18), ok: true, comment: commentRedacted},
		{name: "embedded NUL and CR in comment", line: k + " lap\x00top\r", ok: true, comment: commentRedacted},
		{name: "control rune in comment", line: k + " lap\x01top", ok: true, comment: commentRedacted},
		// sshd reads each line as a C string: everything from a NUL on is gone.
		{name: "NUL right after the blob", line: k + "\x00junk", ok: true, fp: edRaw},
		{name: "NUL inside the options", line: "no-pty\x00" + `,command="x" ` + k},
		{name: "NUL inside the blob", line: "ssh-ed25519 " + edBlob[:20] + "\x00" + edBlob[20:]},
		{name: "terminal escape in comment", line: k + " \x1b[2J\x1b[31mroot\x9b", ok: true, comment: commentRedacted},
		{name: "command with escaped quotes", line: `command="echo \"hi, there\"",no-pty ` + k + ` c`, ok: true, forced: true, comment: commentRedacted},
		{name: "environment before command", line: `environment="A=B",command="x" ` + k, ok: true, forced: true},
		{name: "command= inside an environment value", line: `environment="A=B,command=x" ` + k, ok: true},
		{name: "uppercase COMMAND", line: `COMMAND="x" ` + k, ok: true, forced: true},
		{name: "mixed case Command after no-pty", line: `no-pty,Command="x" ` + k, ok: true, forced: true},
		{name: "commandx is not command", line: `commandx="x" ` + k, ok: true, badOpts: true},
		{name: "key with no comment", line: k, ok: true},
		{name: "comment containing quotes", line: k + ` "quoted" it's`, ok: true, comment: commentRedacted},
		{name: "options without quotes", line: `no-pty,no-agent-forwarding ` + k + ` c`, ok: true, comment: commentRedacted},
		{name: "backslash-backslash inside command", line: `command="a\\b" ` + k, ok: true, forced: true},
		// sshd reads \\" as a literal backslash then an escaped quote, so the
		// whole run below is one environment value and there is no command.
		{name: "escaped quote fakes a command", line: `environment="A=\\",command=\"x" ` + k, ok: true},
		// Same reading: the key is valid for sshd and must still be reported.
		{name: "escaped quote hides the key", line: `environment="A=\\",command=",no-pty ` + k, ok: true},
		{name: "key blob repeated in comment", line: "ssh-rsa " + tinyRSABlob + " " + tinyRSABlob, ok: true, comment: commentRedacted},
		{name: "unknown option before command", line: `no-such-option,command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "command value not quoted", line: `command=x ` + k, ok: true, forced: true, badOpts: true},
		{name: "text after the closing quote", line: `command="x"y ` + k, ok: true, forced: true, badOpts: true},
		{name: "doubled commas and uppercase flag", line: `NO-PTY,,command="x" ` + k, ok: true, forced: true},
		{name: "no-verify-required", line: `no-verify-required ` + k, ok: true},
		{name: "command twice", line: `command="one",command="two" ` + k, ok: true, forced: true, badOpts: true},
		{name: "from twice", line: `from="a",from="b" ` + k, ok: true, badOpts: true},
		{name: "principals twice", line: `principals="a",PRINCIPALS="b" ` + k, ok: true, badOpts: true},
		{name: "permitopen twice is fine", line: `permitopen="h:1",permitopen="h:2" ` + k, ok: true},
		// parse_absolute_time strips one trailing Z or UTC, any case
		// (strcasecmp); checked against a real sshd 9.6p1.
		{name: "expiry-time lowercase z", line: `expiry-time="20300101z",command="x" ` + k, ok: true, forced: true},
		{name: "expiry-time UTC suffix", line: `expiry-time="20300101UTC",command="x" ` + k, ok: true, forced: true},
		{name: "expiry-time lowercase utc suffix", line: `expiry-time="203001011230utc",command="x" ` + k, ok: true, forced: true},
		{name: "expiry-time mixed-case Utc suffix", line: `expiry-time="20300101123000Utc",command="x" ` + k, ok: true, forced: true},
		{name: "expiry-time with time and lowercase z", line: `expiry-time="20300101123000z",command="x" ` + k, ok: true, forced: true},
		{name: "expiry-time two suffixes", line: `expiry-time="20300101UTCZ",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time double Z", line: `expiry-time="20300101ZZ",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time space before UTC", line: `expiry-time="20300101 UTC",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time UTC alone", line: `expiry-time="UTC",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time Z alone", line: `expiry-time="z",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time GMT suffix", line: `expiry-time="20300101GMT",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time non-ASCII suffix", line: "expiry-time=\"20300101\u017f\",command=\"x\" " + k, ok: true, forced: true, badOpts: true},
		{name: "tunnel any", line: `tunnel="any",command="x" ` + k, ok: true, forced: true},
		{name: "every option sshd knows", line: `agent-forwarding,cert-authority,command="x",environment="A=B",expiry-time="20300101",from="10.0.0.0/8",no-agent-forwarding,no-port-forwarding,no-pty,no-user-rc,no-x11-forwarding,permitopen="h:1",permitlisten="2",port-forwarding,principals="p",pty,restrict,tunnel="0",user-rc,X11-forwarding,no-touch-required,touch-required,verify-required ` + k, ok: true, forced: true},
		{name: "expiry-time not a date", line: `expiry-time="not-a-date",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time bad month", line: `expiry-time="20301301",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "tunnel not a number", line: `tunnel="x",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "environment without =", line: `environment="NOEQ",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "environment empty name", line: `environment="=x",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "permitopen without port", line: `permitopen="host",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "permitopen port out of range", line: `permitopen="h:99999",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "permitlisten bad port", line: `permitlisten="h:a/b",command="x" ` + k, ok: true, forced: true, badOpts: true},
		// a2port falls back to getservbyname, which is not read here: a
		// name-shaped port counts as rejected (on the safe side).
		{name: "permitlisten service-name port", line: `permitlisten="h:abc",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "expiry-time with time and Z", line: `expiry-time="20300101123000Z",command="x" ` + k, ok: true, forced: true},
		{name: "expiry-time with minutes", line: `expiry-time="203001011230",command="x" ` + k, ok: true, forced: true},
		// Bracketed hosts are split by sshd's hpdelim2, not copied here:
		// uncertain (fail safe).
		{name: "permitopen IPv6 and wildcard port", line: `permitopen="[::1]:*",command="x" ` + k, ok: true, forced: true, badOpts: true},
		{name: "permitlisten port only", line: `permitlisten="8080",command="x" ` + k, ok: true, forced: true},
		{name: "permitlisten host and wildcard", line: `permitlisten="localhost:*",command="x" ` + k, ok: true, forced: true},
		{name: "not base64", line: `ssh-ed25519 !!!not-base64!!! c`},
		// StdEncoding without Strict accepts non-zero trailing bits, so
		// ...AY== decodes like ...AQ==: another spelling of the same blob.
		{name: "non-canonical copy of the blob in the comment", line: "ssh-rsa " + tinyRSABlob + " " + strings.TrimSuffix(tinyRSABlob, "Q==") + "Y==", ok: true, comment: commentRedacted},
		{name: "blob spelling standalone and inside a word", line: "ssh-rsa " + tinyRSABlob + " " + strings.TrimSuffix(tinyRSABlob, "Q==") + "Y== x" + strings.TrimSuffix(tinyRSABlob, "Q==") + "Y==", ok: true, comment: commentRedacted},
		// sshd's decoder refuses it; listed anyway, as uncertain (fail safe).
		{name: "non-canonical blob", line: "ssh-rsa " + strings.TrimSuffix(tinyRSABlob, "Q==") + "Y==", ok: true},
		{name: "header-only blob", line: "ssh-rsa " + base64.StdEncoding.EncodeToString(keyBlob("ssh-rsa"))},
		{name: "rsa-sha2-512 name for an ssh-rsa key", line: "rsa-sha2-512 " + rsaB64 + " c", ok: true, comment: commentRedacted, fp: rsaRaw},
		{name: "rsa-sha2-256 name with options", line: `command="x" rsa-sha2-256 ` + rsaB64, ok: true, forced: true, fp: rsaRaw},
		{name: "webauthn sk name", line: "webauthn-sk-ecdsa-sha2-nistp256@openssh.com " + base64.StdEncoding.EncodeToString(skRaw), ok: true, fp: skRaw},
		{name: "rsa-sha2-512 cert name", line: "rsa-sha2-512-cert-v01@openssh.com " + base64.StdEncoding.EncodeToString(rsaCertRaw), ok: true, fp: rsaCertRaw},
		{name: "vertical tab inside the blob", line: "ssh-ed25519 " + edBlob[:20] + "\v" + edBlob[20:] + " c", ok: true, comment: commentRedacted, fp: edRaw},
		{name: "form feed and CR inside the blob", line: "ssh-ed25519 " + edBlob[:24] + "\f\r" + edBlob[24:], ok: true, fp: edRaw},
		{name: "vertical tab before the comment", line: k + "\vc", ok: false},
		// sshd has no such webauthn names: listed under the blob, uncertain.
		{name: "webauthn nistp384 name", line: "webauthn-sk-ecdsa-sha2-nistp384@openssh.com " + base64.StdEncoding.EncodeToString(sk384Raw), ok: true, fp: sk384Raw, uncertain: true},
		{name: "webauthn cert name", line: "webauthn-sk-ecdsa-sha2-nistp256-cert-v01@openssh.com " + base64.StdEncoding.EncodeToString(skCertRaw), ok: true, fp: skCertRaw, uncertain: true},
		{name: "post-quantum hybrid type", line: "ssh-mldsa44-ed25519 " + base64.StdEncoding.EncodeToString(mldsaRaw), ok: true, fp: mldsaRaw},
		{name: "blob of another type", line: "ssh-rsa " + edBlob, ok: true, fp: edRaw, uncertain: true},
		{name: "escape sequence in key type", line: "ecdsa-sha2-\x1b[2J " + base64.StdEncoding.EncodeToString(keyBlob("ecdsa-sha2-\x1b[2J"))},
	}
}

func TestParseAuthorizedKeyLineHostileInput(t *testing.T) {
	for _, c := range keyLineCases() {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseAuthorizedKeyLine(strings.TrimSpace(c.line))
			if ok != c.ok {
				t.Fatalf("ok: want %v, got %v (%+v)", c.ok, ok, got)
			}
			if !ok {
				return
			}
			if got.forced != c.forced {
				t.Errorf("forced command: want %v, got %v", c.forced, got.forced)
			}
			if got.comment != c.comment {
				t.Errorf("comment: want %q, got %q", c.comment, got.comment)
			}
			if got.optsValid == c.badOpts {
				t.Errorf("options valid: want %v, got %v", !c.badOpts, got.optsValid)
			}
			if c.uncertain && !got.uncertain {
				t.Errorf("want an uncertain line")
			}
			if c.fp != nil && got.fingerprint != fingerprint(c.fp) {
				t.Errorf("fingerprint: want %s, got %s", fingerprint(c.fp), got.fingerprint)
			}
			checkNoKeyMaterial(t, c.line, got)
		})
	}
}

// checkKeyOptionsClass fails unless class is "none" or a sorted, duplicate
// free comma list of the closed token set: no option value can reach it.
func checkKeyOptionsClass(t *testing.T, class string) {
	t.Helper()
	if class == keyOptNone {
		return
	}
	order := []string{keyOptCertAuthority, keyOptExpiry, keyOptForced, keyOptFrom, keyOptNoPortForwarding}
	next := 0
	for _, tok := range strings.Split(class, ",") {
		for next < len(order) && order[next] != tok {
			next++
		}
		if next == len(order) {
			t.Fatalf("key options class %q: token %q unknown, repeated or out of order", class, tok)
		}
		next++
	}
}

// keyLineToken is the only shape an option token may have: a known-shape
// name and at most a 16-hex digest, so no option text can reach it.
var keyLineToken = regexp.MustCompile(`^[rgp]:[a-z0-9-]+(=[0-9a-f]{16})?$`)

// checkKeyLineTokens fails when a key line token is not of keyLineToken's
// shape or its name is not one lineTokens emits.
func checkKeyLineTokens(t *testing.T, lines [][]string) {
	t.Helper()
	known := map[string]bool{"command": true, "from": true, "expiry-time": true, "principals": true, "tunnel": true,
		"permitopen": true, "permitlisten": true, "environment": true, "cert-authority": true, "no-touch-required": true,
		"verify-required": true, "uncertain": true, "restrict": true}
	for _, f := range permissionFlags {
		known[f] = true
	}
	for _, l := range lines {
		for _, tok := range l {
			name, _, _ := strings.Cut(tok[min(2, len(tok)):], "=")
			if !keyLineToken.MatchString(tok) || !known[name] {
				t.Fatalf("key line token %q has an unexpected shape", tok)
			}
		}
	}
}

// checkKeyLinesOrder checks keyLinesChange against edits whose effect is
// known whatever the lines are: a key appearing from nothing widens; adding
// one more restriction to every line in place narrows (it changes no
// condition, so every login gets the same line, now with less), unless a
// line is uncertain (then any change is high, fail safe); taking that
// restriction away again widens. Keys with a cert-authority line widen on
// any change (fail safe).
func checkKeyLinesOrder(t *testing.T, lines [][]string) {
	t.Helper()
	if len(lines) == 0 {
		return
	}
	if _, widened := keyLinesChange(nil, lines); !widened {
		t.Fatalf("a key from nothing must widen: %v", lines)
	}
	const extra = "r:command=0000000000000000"
	narrowed := make([][]string, len(lines))
	for i, l := range lines {
		nl := append(append([]string{}, l...), extra)
		sort.Strings(nl)
		narrowed[i] = dedupeSorted(nl)
	}
	changed, widened := keyLinesChange(lines, narrowed)
	if hasUncertainLine(lines) || hasToken(lines, "g:cert-authority") {
		if !widened {
			t.Fatalf("a change to a key with an uncertain or cert-authority line must widen: %v", lines)
		}
	} else if changed && widened {
		t.Fatalf("one more restriction on every line must not widen: %v -> %v", lines, narrowed)
	}
	if changed {
		if _, widened := keyLinesChange(narrowed, lines); !widened {
			t.Fatalf("dropping a restriction from every line must widen: %v -> %v", narrowed, lines)
		}
	}
}

// The option scanners are also called directly: no input may panic them.
func TestOptionScannersNoPanic(t *testing.T) {
	inputs := []string{"", `\`, `"`, `"\`, `command="x\`, `command="x\\`, `,`, `,,,`, `command=`, `"\"`}
	for _, c := range keyLineCases() {
		inputs = append(inputs, c.line)
	}
	for _, in := range inputs {
		_ = hasForcedCommand(in)
		if parts := splitOptionList(in); strings.Join(parts, ",") != in {
			t.Errorf("splitOptionList(%q) does not rejoin: %q", in, parts)
		}
		opts, rest := splitOptions(in)
		if len(opts)+len(rest) > len(in) {
			t.Errorf("splitOptions(%q) grew the input: %q + %q", in, opts, rest)
		}
	}
}

// A second line for the same key without a forced command (or one whose
// from= sshd skips) gives unrestricted access: the signal must say so.
func TestAuthorizedKeysDuplicateKeyNotForcedWins(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for name, data := range map[string]string{
		"forced first":   `command="x" ` + k + "\n" + k + "\n",
		"unforced first": k + "\n" + `command="x" ` + k + "\n",
	} {
		got := parseAuthorizedKeys([]byte(data), "~/.ssh/authorized_keys")
		if len(got) != 1 {
			t.Fatalf("%s: want one signal per fingerprint, got %d", name, len(got))
		}
		if f := got[0].Meta.ForcedCommand; f == nil || *f {
			t.Errorf("%s: an unrestricted line exists, forced_command must be false, got %v", name, f)
		}
	}
}

// Keys past the read limit are not silently dropped: the probe reports it
// could not check the whole file, and still returns what it parsed.
func TestAuthorizedKeysOversizeFileIsReported(t *testing.T) {
	home := t.TempDir()
	first := "ssh-ed25519 " + edBlob + " first\n"
	junk := strings.Repeat("a", maxAuthorizedKeysSize) + "\n"
	last := "ssh-rsa " + tinyRSABlob + " hidden\n"
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), first+junk+last, 0o600)

	got, err := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversize authorized_keys: want a larger-than-limit error, got %v", err)
	}
	var keys []Signal
	for _, s := range got {
		if s.Kind == KindAuthorizedKey {
			keys = append(keys, s)
		}
	}
	if len(keys) != 1 || keys[0].Meta.KeyType != "ssh-ed25519" {
		t.Fatalf("want the key before the limit, got %v", keysOf(got))
	}

	rep := Collect(t.Context(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: home, Runner: &fakeRunner{}, Now: func() time.Time { return now }})
	for _, p := range rep.Probes {
		if p.Name == probeAuthorizedKeys && (p.Status != ProbeUnavailable || !strings.Contains(p.Reason, "larger than")) {
			t.Errorf("authorized_keys probe: want unavailable/larger than, got %+v", p)
		}
	}
}

// checkNoKeyMaterial asserts no returned text field holds the line's key
// blob (or the type field when it carries control characters).
func checkNoKeyMaterial(t *testing.T, line string, got authorizedKey) {
	t.Helper()
	if !strings.HasPrefix(got.fingerprint, "SHA256:") || len(got.fingerprint) != len("SHA256:")+43 {
		t.Errorf("fingerprint shape %q", got.fingerprint)
	}
	for _, field := range []string{got.keyType, got.comment} {
		for _, r := range field {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				t.Errorf("returned field %q carries control rune %U", field, r)
			}
		}
	}
	for _, tok := range strings.Fields(line) {
		blob, err := base64.StdEncoding.DecodeString(tok)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(blob)
		if "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]) != got.fingerprint {
			continue
		}
		for _, field := range []string{got.keyType, got.comment} {
			if strings.Contains(field, tok) {
				t.Errorf("returned field %q contains the key blob", field)
			}
		}
	}
}

func FuzzParseAuthorizedKeysLine(f *testing.F) {
	for _, c := range keyLineCases() {
		if len(c.line) <= 4096 {
			f.Add(c.line)
		}
	}
	f.Fuzz(func(t *testing.T, line string) {
		_ = hasForcedCommand(line)
		_, _ = splitOptions(line)
		if got, ok := parseAuthorizedKeyLine(line); ok {
			checkNoKeyMaterial(t, line, got)
			// Byte-class rule: any byte other than printable ASCII, space
			// and tab makes the line uncertain.
			if !certainByteClass(line) && !got.uncertain {
				t.Errorf("line with a byte outside printable ASCII/space/tab parsed as certain: %q", line)
			}
		}
		if parts := splitOptionList(line); strings.Join(parts, ",") != line {
			t.Errorf("splitOptionList(%q) does not rejoin: %q", line, parts)
		}
		for _, s := range parseAuthorizedKeys([]byte(line), "~/.ssh/authorized_keys") {
			checkNoKeyMaterial(t, line, authorizedKey{keyType: s.Meta.KeyType, fingerprint: s.Meta.Fingerprint, comment: s.Meta.Comment})
			checkKeyOptionsClass(t, s.Meta.KeyOptions)
			checkKeyLineTokens(t, s.Meta.KeyLines)
		}
		for _, s := range mergeAuthorizedKeys(nil, map[string]*keyState{}, []byte(line), "~/.ssh/authorized_keys", fixtureDigestKey) {
			checkKeyLineTokens(t, s.Meta.KeyLines)
			checkKeyLinesOrder(t, s.Meta.KeyLines)
		}
	})
}

// IPv6 sources start with ':' like an X display (":0") but are remote
// logins; an IPv4-mapped public address must not be dropped.
func TestIsRemoteHostIPv6IsNotAnXDisplay(t *testing.T) {
	for host, want := range map[string]bool{
		":0": false, ":0.0": false, ":10": false, "": false, "tmux(1234).%0": false,
		"::1": true, "::ffff:203.0.113.7": true, "2001:db8::1": true, "203.0.113.7": true,
	} {
		if got := isRemoteHost(host); got != want {
			t.Errorf("isRemoteHost(%q): want %v, got %v", host, want, got)
		}
	}
}

// Usernames from `last` and process names from /proc/<pid>/comm or lsof
// are command output a local user can shape: no control runes reach a
// signal, and their length is bounded.
func TestCommandOutputLabelsAreSanitized(t *testing.T) {
	evil := "ev\x1b[2Jil\u202e" + strings.Repeat("x", 200)
	out := evil + "   pts/3        203.0.113.7      Sun Dec  6 09:00:00 2026   still logged in\n"
	logins, err := parseLast([]byte(out), time.UTC, now, time.Time{})
	if err != nil || len(logins) != 1 {
		t.Fatalf("want one login, got %v", keysOf(logins))
	}
	s := portSignal("tcp", ClassAny, 8080, evil)
	for _, field := range []string{logins[0].Meta.User, logins[0].Key, s.Meta.Process} {
		if len(field) > 128 {
			t.Errorf("label not bounded: %d bytes", len(field))
		}
		for _, r := range field {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				t.Errorf("label %q carries control rune %U", field, r)
			}
		}
	}
}

// A secret-file source that exists but cannot be read must not look like a
// clean result: the probe returns what it could check plus an error, and
// Collect reports it unavailable. Missing files and dirs stay a clean
// result. (A symlink loop fails even as root; a file in place of ~/.ssh is
// a missing dir, see TestSecretFilesSSHPathIsAFileIsNotUnreadable.)
func TestSecretFilesUnreadableSourceIsReported(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), "x", 0o644)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(home, ".codex", "auth.json")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}

	got, err := SecretFiles(Env{Home: home})
	if err == nil || !strings.Contains(err.Error(), "not readable") {
		t.Fatalf("unreadable auth.json: want a not-readable error, got %v", err)
	}
	if strings.Contains(err.Error(), home) {
		t.Errorf("error must not carry absolute paths: %v", err)
	}
	if len(got) != 1 || got[0].Meta.Path != "~/.claude/.credentials.json" {
		t.Errorf("want the readable finding kept, got %v", keysOf(got))
	}

	rep := Collect(t.Context(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: home, Runner: &fakeRunner{}, Now: func() time.Time { return now }})
	for _, p := range rep.Probes {
		if p.Name == probeSecretFiles && p.Status != ProbeUnavailable {
			t.Errorf("secret_files probe: want unavailable, got %+v", p)
		}
	}

	if got, err := SecretFiles(Env{Home: t.TempDir(), ConfigDirs: []string{filepath.Join(t.TempDir(), "missing")}}); err != nil || len(got) != 0 {
		t.Errorf("missing files and dirs: want clean result, got %v, %v", got, err)
	}
}

// sshd's default AuthorizedKeysFile is ".ssh/authorized_keys
// .ssh/authorized_keys2": a key only in the second file is a key too, and a
// key unrestricted in either file is unrestricted.
func TestAuthorizedKeys2IsRead(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), `command="x" ssh-ed25519 `+edBlob+" one\n", 0o600)
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys2"), "ssh-ed25519 "+edBlob+" one-again\nssh-rsa "+rsaB64+" two\n", 0o600)

	got, err := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
	if err != nil {
		t.Fatalf("AuthorizedKeys: %v", err)
	}
	m := byKey(got)
	ed, ok := m["authorized_key|"+fingerprint(edRaw)]
	if !ok || ed.Meta.ForcedCommand == nil || *ed.Meta.ForcedCommand {
		t.Errorf("ed25519 key unrestricted in authorized_keys2: want forced false, got %+v", ed.Meta)
	}
	rsa, ok := m["authorized_key|"+fingerprint(rsaRaw)]
	if !ok || rsa.Meta.Path != "~/.ssh/authorized_keys2" {
		t.Errorf("key only in authorized_keys2: want it reported with its path, got %v", keysOf(got))
	}
	if len(got) != 2 {
		t.Errorf("want 2 keys, got %v", keysOf(got))
	}
}

// File names under ~/.ssh or an agent-deck dir reach Meta.Path: control
// runes are replaced and the length is bounded.
func TestSecretFilePathsAreSanitized(t *testing.T) {
	home := t.TempDir()
	ad := filepath.Join(t.TempDir(), "agent-deck")
	evil := "co\x1b[2Jnf\u202e" + strings.Repeat("y", 230)
	writeFile(t, filepath.Join(ad, evil), "x", 0o644)
	writeFile(t, filepath.Join(home, ".ssh", "id_\x1b]0;x\x07"), "x", 0o644)

	got, err := SecretFiles(Env{Home: home, ConfigDirs: []string{ad}})
	if err != nil {
		t.Fatalf("SecretFiles: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 findings, got %v", keysOf(got))
	}
	for _, s := range got {
		for _, field := range []string{s.Meta.Path, s.Key} {
			if len(field) > 200 {
				t.Errorf("path not bounded: %d bytes", len(field))
			}
			for _, r := range field {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					t.Errorf("path %q carries control rune %U", field, r)
				}
			}
		}
	}
}

// An agent-deck profiles dir that exists but cannot be listed makes the
// check incomplete, like an unreadable ~/.ssh.
func TestSecretFilesUnreadableProfilesIsReported(t *testing.T) {
	// A self-referencing link cannot be listed even as root (a file in its
	// place is a missing dir, not an unreadable one).
	ad := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.MkdirAll(ad, 0o700); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(ad, "profiles")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if _, err := SecretFiles(Env{Home: t.TempDir(), ConfigDirs: []string{ad}}); err == nil {
		t.Fatal("unreadable profiles dir: want an incomplete error, got nil")
	}
}

// Files beside the dirs that are listed (~/.claude.json next to ~/.claude,
// a stray file in profiles/) are not unreadable sources.
func TestSecretFilesFilesBesideDirsAreClean(t *testing.T) {
	home := t.TempDir()
	ad := filepath.Join(t.TempDir(), "agent-deck")
	writeFile(t, filepath.Join(home, ".claude.json"), "{}", 0o600)
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), "x", 0o600)
	writeFile(t, filepath.Join(ad, "profiles", "README"), "x", 0o644)
	writeFile(t, filepath.Join(ad, "profiles", "default", "state.db"), "x", 0o644)
	got, err := SecretFiles(Env{Home: home, ConfigDirs: []string{ad}})
	if err != nil {
		t.Fatalf("files beside listed dirs: want a clean result, got %v", err)
	}
	if len(got) != 1 || got[0].Meta.Path != "<agent-deck>/profiles/default/state.db" {
		t.Errorf("want the 0644 state.db only, got %v", keysOf(got))
	}
}

// The forced-command flag fails safe: any line without command= (whatever
// its options) makes it false, since sshd may use that line; a line with
// command= counts as forced only when sshd accepts its options; with only
// forced lines sshd rejects, the flag is unknown (nil). Checked against a
// real sshd 9.6p1: empty options (",no-pty", "no-pty,", "NO-PTY,,") and
// no-verify-required are accepted.
func TestAuthorizedKeysForcedFlagFailsSafe(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	forced := `command="echo FORCED" ` + k + "\n"
	type want struct{ known, forced bool }
	for name, c := range map[string]struct {
		data string
		want want
	}{
		"only a rejected forced line":  {`no-such-option,command="x" ` + k + "\n", want{false, false}},
		"only an accepted forced line": {forced, want{true, true}},
		// Fail safe: any line sshd may read differently (here options the
		// parser rejects) makes the forced state unknown.
		"accepted forced, rejected unforced": {forced + `bogus ` + k + "\n", want{false, false}},
		"rejected unforced, accepted forced": {`bogus ` + k + "\n" + forced, want{false, false}},
		"accepted forced, accepted unforced": {forced + k + "\n", want{true, false}},
		"rejected forced, accepted unforced": {`command=x ` + k + "\n" + `no-pty ` + k + "\n", want{false, false}},
		"trailing comma, then forced":        {`no-pty, ` + k + "\n" + forced, want{true, false}},
		"leading comma, then forced":         {`,no-pty ` + k + "\n" + forced, want{true, false}},
		"doubled commas, then forced":        {`NO-PTY,, ` + k + "\n" + forced, want{true, false}},
		"no-verify-required, then forced":    {`no-verify-required ` + k + "\n" + forced, want{true, false}},
		"trailing comma alone":               {`no-pty, ` + k + "\n", want{true, false}},
	} {
		got := parseAuthorizedKeys([]byte(c.data), "~/.ssh/authorized_keys")
		if len(got) != 1 {
			t.Fatalf("%s: want one signal, got %d", name, len(got))
		}
		f := got[0].Meta.ForcedCommand
		switch {
		case !c.want.known && f != nil:
			t.Errorf("%s: forced command must be unknown (nil), got %v", name, *f)
		case c.want.known && (f == nil || *f != c.want.forced):
			t.Errorf("%s: forced command want %v, got %v", name, c.want.forced, f)
		}
	}
}

// lsof ports outside 0..65535 are not listeners.
func TestParseLsofRejectsOutOfRangePorts(t *testing.T) {
	out := "p1\ncevil\nf3\ntIPv4\nn*:70000\nf4\ntIPv4\nn*:-1\nf5\ntIPv4\nn*:+22\n"
	if got := parseLsof([]byte(out)); len(got) != 0 {
		t.Errorf("want no listeners, got %v", keysOf(got))
	}
}

// A very long /proc/net/tcp line must not stop the scan of later rows.
func TestParseProcNetLongLine(t *testing.T) {
	row := "   1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 22222 1 0000000000000000 100 0 0 10 0\n"
	data := "header\n" + strings.Repeat("x", 128*1024) + "\n" + row
	if got := parseProcNet([]byte(data), "tcp4"); len(got) != 1 || got[0].port != 22 {
		t.Errorf("want the port 22 row after a long line, got %+v", got)
	}
}

// Only a complete socket:[<digits>] link names a socket owner.
func TestSocketOwnersNeedsWholeSocketLink(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "10", "comm"), "evil\n", 0o444)
	if err := os.MkdirAll(filepath.Join(root, "10", "fd"), 0o700); err != nil {
		t.Fatal(err)
	}
	for fd, target := range map[string]string{"3": "socket:[22222", "4": "socket:[abc]", "5": "socket:[]", "6": "socket:[33333]x"} {
		if err := os.Symlink(target, filepath.Join(root, "10", "fd", fd)); err != nil {
			t.Fatal(err)
		}
	}
	if got := socketOwners(root); len(got) != 0 {
		t.Errorf("malformed socket links must not name owners, got %v", got)
	}
}

// A command= line whose key blob sshd cannot parse grants nothing: it does
// not make the key look forced (the key is still listed).
func TestAuthorizedKeysForcedNeedsParsableKey(t *testing.T) {
	bad := base64.StdEncoding.EncodeToString(keyBlob("ssh-ed25519", []byte{}))
	got := parseAuthorizedKeys([]byte(`command="x" ssh-ed25519 `+bad+"\n"), "~/.ssh/authorized_keys")
	if len(got) != 1 {
		t.Fatalf("want the key listed, got %d signals", len(got))
	}
	if f := got[0].Meta.ForcedCommand; f != nil {
		t.Errorf("unparsable key: forced command must be unknown, got %v", *f)
	}
	good := parseAuthorizedKeys([]byte(`command="x" ssh-ed25519 `+edBlob+"\n"), "~/.ssh/authorized_keys")
	if len(good) != 1 || good[0].Meta.ForcedCommand == nil || !*good[0].Meta.ForcedCommand {
		t.Errorf("valid key with command=: want forced true, got %+v", good)
	}
}
