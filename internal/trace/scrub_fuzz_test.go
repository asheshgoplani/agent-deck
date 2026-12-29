package trace

import (
	"strings"
	"testing"
)

// scrubUnguarded is the reference pre-fast-path Scrub implementation: every
// rule runs unconditionally against s. Scrub must return the exact same string
// for every possible input.
func scrubUnguarded(s string) string {
	if s == "" {
		return s
	}
	for _, r := range scrubRules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return namedValueRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := namedValueRe.FindStringSubmatch(m)
		v := strings.ToLower(parts[3])
		if v == "bearer" || v == "basic" || v == redacted || strings.HasPrefix(v, redacted+"@") {
			return m
		}
		return parts[1] + parts[2] + redacted
	})
}

// scrubFuzzSeeds exercises every scrub rule's minimum and typical shapes,
// Unicode case-folding edge cases, invalid UTF-8, very short and very long
// inputs, and secrets at string edges and next to newlines.
func scrubFuzzSeeds() []string {
	longBenign := strings.Repeat("session metadata line without secrets ", 14) // ~532 bytes
	return []string{
		// Very short & boundary lengths
		"",
		"a",
		"ab",
		"abc",
		"abcd",
		"pwd=",
		"pwd:",
		"pwd=x",
		"pwd:x",
		"?k=1",
		"?key=x",
		"&sig=x",
		"a://:x@",
		"https://u:p@h",
		"running",
		"session 42",
		"working on item",
		"/home/u/src/p12",

		// URL credentials and query signing/key parameters
		"https://u:p@h?key=1",
		"push to https://deploy:S3cr3tTokenValue12345@github.example.com/x now",
		"postgres://admin:Tr0ub4dor&3horse!battery@db.internal:5432/app",
		"redis://:hunter2@cache:6379/0",
		"amqp://u:p@ss:w0rd@mq.local/vhost",
		"git clone https://x-access-token:abc123@github.com/o/r.git",
		"GET https://api.example.com/v1/items?key=AbCdEf123&page=2",
		"https://s3.example.com/b/o?X-Amz-Signature=deadbeef42&X-Amz-Credential=cred99",
		"https://g.example.com/o?X-Goog-Signature=sig123&X-Goog-Credential=cred123",
		"https://h/x?signature=abc123#frag",
		"https://h/cb?state=xyz&access_token=tok123abc&id=7",
		"see https://github.com/asheshgoplani/agent-deck/pull/3684",
		"ssh://git@github.com/o/r.git and git@github.com:o/r.git",

		// PEM blocks (terminated and unterminated)
		"-----BEGIN PRIVATE KEY-----",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nabcdef",

		// Authorization Bearer/Basic across every ASCII whitespace character
		// (RE2 \s matches space, \t, \n, \r, \f; \v does not match \s today).
		"basic 123456",
		"BASIC 123456",
		"Bearer abcdef",
		"Bearer\t123456",
		"Basic\t123456",
		"Authorization: Bearer abc.def.ghi-123",
		"Bearer\nabcdef",
		"Basic\n123456",
		"Bearer\rabcdef",
		"Basic\r123456",
		"Bearer\fabcdef",
		"Basic\f123456",
		"Bearer\vabcdef",
		"Basic\v123456",
		"basic\r\n123456",
		"token=Bearer something_secret_val",
		"token=basic something_secret_val",

		// Every provider token shape at minimum length and typical length
		"sk-123456789012",
		"sk-ant-SENTINEL123456789abcdef",
		"sk-proj-abcdefghij1234567890",
		"ghp_123456789012",
		"gho_123456789012",
		"ghu_123456789012",
		"ghs_123456789012",
		"ghr_123456789012",
		"github_pat_12345678901234567890",
		"AKIA" + "0123456789ABCDEF",
		"ASIA" + "0123456789ABCDEF",
		"xoxa-1234567890",
		"xoxb-1234567890",
		"xoxp-1234567890",
		"xoxo-1234567890",
		"xoxs-1234567890",
		"xoxr-1234567890",
		"AIza" + strings.Repeat("a", 30),
		"glpat-" + strings.Repeat("a", 16),
		"eyJ12345678.12345678.12345678",

		// Opaque hex >= 32 and base64 >= 40
		strings.Repeat("ab", 16),
		strings.Repeat("0123456789abcdef", 4),
		strings.Repeat("A", 40),
		strings.Repeat("Ab12+/cd", 5) + "==",
		"sess-8f3c2a1e-0000-4000-8000-000000000001",

		// All namedValueRe keywords
		"password=hunter2 next",
		"passwd: 'zzz'",
		"secret=abc123",
		"token=abc123",
		"API_KEY: 'zzz'",
		"apikey=zzz",
		"access_key=zzz",
		"private_key=zzz",
		"credential:zzz",
		"auth=zzz",
		"password=[redacted]",

		// Unicode case-folding edge cases (long-s U+017F folds to s/S, Kelvin U+212A folds to k/K)
		"ba\u017fic 123456",
		"pa\u017f\u017fword=secret123",
		"\u017fecret=val",
		"?\u017fig=val",
		"&x-amz-\u017fignature=val",
		"api_\u212aey=secret123",
		"?\u212aey=secret123",
		"to\u212aen=secret123",
		"access_\u212aey:secret123",

		// Invalid UTF-8
		"\xff\xfe",
		"\x80pwd=x\xff",
		"https://u:\xff@h",
		"ba\xffsic 123456",
		"\xc3\x28sk-123456789012\xff",
		"\xfe\xff?key=abc\x80",

		// Edges and newlines
		"\nsk-123456789012",
		"sk-123456789012\n",
		"\r\npwd=x\r\n",
		"line1\nbasic\t123456\nline3",
		"\n?key=abc\n",
		"https://u:p@h\n",
		"\n-----BEGIN RSA PRIVATE KEY-----\nMIIE\n",

		// Very long strings (benign, secret at start, middle, and end)
		longBenign,
		"sk-123456789012 " + longBenign,
		longBenign + " " + "pwd=hunter2" + " " + longBenign,
		longBenign + " https://u:pass@example.com/p?key=123",
	}
}

// repoSecretFixtures collects the secret shapes used across the repository's
// test suites (recall/cards, obs/stats, obs/fleet, obs/security, ask, agents,
// voicedesk, triggers, tmux, session, git, trace). Dynamic concatenation avoids
// committing static key literals while matching the exact runtime values.
func repoSecretFixtures() []string {
	aws1 := "AKIA" + "IOSFODNN7EXAMPLE"
	aws2 := "AKIA" + "J7Q2ZK4M5N6P8R0T"
	aws3 := "AKIA" + "ABCDEFGHIJKLMNOP"
	aws4 := "AKIA" + "ABCDEFGHIJ234567"
	gh1 := "ghp_" + strings.Repeat("Ab3d", 9)
	gh2 := "ghp_" + strings.Repeat("a1B2", 9)
	gh3 := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	gh4 := "ghp_" + strings.Repeat("Gh7k", 9)
	gh5 := "ghp_" + strings.Repeat("Q7w8E9r0T1", 3) + "y2U3i4"
	gh6 := "ghp_" + strings.Repeat("A", 36)
	ghPat := "github_pat_" + "11ABCDEFG0123456789_abcdefghijk"
	ant1 := "sk-ant-" + "api03-PLANTEDTOKENabcdefghijklmnopqrstuv"
	ant2 := "sk-ant-" + "api03-" + strings.Repeat("Zy9Xw8Vu7T", 4)
	ant3 := "sk-ant-" + "api03-" + strings.Repeat("Zq9", 12)
	ant4 := "sk-ant-" + "api03-FIXTURESECRETVALUE1234567890"
	proj := "sk-proj-" + "abcdefghij1234567890"
	slack1 := "xoxb-" + "1234-5678-abcdefgh"
	slack2 := "xoxb-" + "4242424242-abcdefgh"
	glpat := "glpat-" + strings.Repeat("Gl4b", 5)
	jwt := "eyJhbGciOiJIUzI1NiJ9." + "eyJzdWIiOiIxMjM0In0." + "c2lnbmF0dXJlc2lnbmF0dXJl"
	awsSecret := "wJalrXUtnFEMI/K7MDENG/" + "bPxRfiCYEXAMPLEKEY"
	pemSSH := "-----BEGIN OPENSSH " + "PRIVATE KEY-----"
	pemRSA := "-----BEGIN RSA " + "PRIVATE KEY-----"

	return []string{
		aws1, aws2, aws3, aws4,
		gh1, gh2, gh3, gh4, gh5, gh6, ghPat,
		"/home/u/src/" + gh3,
		ant1, ant2, ant3, ant4, proj,
		slack1, slack2, glpat, jwt,
		awsSecret,
		"src/" + awsSecret,
		"AWS_SECRET_ACCESS_KEY=" + awsSecret,
		pemSSH, pemRSA,
		"SECRET=hunter2",
		"DB_PASSWORD=hunter22",
		"POSTGRES_PASSWORD: Sup3rS3cret",
		"export STRIPE_SECRET=Abc123xyz",
		"asks: password = hunter2hunter2",
		"password: correct-horse-9",
		`password="hunter2 hunter2" done`,
		"token=abc123def456ghi",
		"sleep 30 # login with PASSWORD='hunter2 SECRET'",
		"export GITHUB_TOKEN=" + gh6 + "\n",
		"export SLACK_TOKEN=" + slack2,
		"token: " + gh6,
		"postgres://svc:hunter2brown@db.example.com:5432/app\n",
		"Bearer " + strings.Repeat("Ab1.", 8),
		"token=" + strings.Repeat("Pw7x", 6),
		"Work out of /home/someone/x\nBox at build.local\nexport GITHUB_TOKEN=" + gh6 + "\n",
	}
}

func TestScrubFastPathMatchesUnguarded_SeedsAndRepoFixtures(t *testing.T) {
	veryLong := strings.Repeat("benign log record without credentials ", 220) // ~8.4 KiB
	longCases := []string{
		veryLong,
		"sk-123456789012\n" + veryLong,
		veryLong + "\nhttps://u:pass@example.com/p?key=123\n" + veryLong,
		veryLong + " pwd=hunter2",
		veryLong + " ba\u017fic 123456",
	}
	all := append(append(scrubFuzzSeeds(), repoSecretFixtures()...), longCases...)
	for _, in := range all {
		if got, want := Scrub(in), scrubUnguarded(in); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", in, got, want)
		}
		// Also test with leading/trailing newlines around every fixture.
		for _, wrapped := range []string{"\n" + in, in + "\n", "\r\n" + in + "\r\n"} {
			if got, want := Scrub(wrapped), scrubUnguarded(wrapped); got != want {
				t.Errorf("Scrub(%q) = %q, want %q", wrapped, got, want)
			}
		}
	}
}

func FuzzScrubMatchesUnguarded(f *testing.F) {
	for _, seed := range scrubFuzzSeeds() {
		f.Add(seed)
	}
	for _, fix := range repoSecretFixtures() {
		f.Add(fix)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			s = s[:4096]
		}
		got := Scrub(s)
		want := scrubUnguarded(s)
		if got != want {
			t.Fatalf("Scrub(%q) = %q, want %q", s, got, want)
		}
	})
}
