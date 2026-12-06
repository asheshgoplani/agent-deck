package security

import (
	"fmt"
	"strings"
	"testing"
)

// Byte-class rule (project lead, after sealed Claude r9): a line is certain
// only if every byte is printable ASCII (0x21-0x7E), space or tab. Any
// other byte anywhere (control bytes including \r \v \f NUL, DEL, any
// non-ASCII byte, UTF-8 white space) makes it uncertain: the key's forced
// state is unknown, any change is high, and it never hides later lines.
var outsideBytes = []string{"\x00", "\x01", "\r", "\v", "\f", "\x1b", "\x7f", "\x80", "\xff", " ", "\u0085", " ", "　", "é"}

// certainByteClass is the test's own statement of the rule.
func certainByteClass(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c != ' ' && c != '\t' && (c < 0x21 || c > 0x7e) {
			return false
		}
	}
	return true
}

func TestOutsideByteAnywhereIsUncertain(t *testing.T) {
	half := len(edBlob) / 2
	positions := map[string]func(b string) string{
		"lead":                 func(b string) string { return b + "restrict,port-forwarding ssh-ed25519 " + edBlob + " c" },
		"after leading space":  func(b string) string { return " \t" + b + "restrict,port-forwarding ssh-ed25519 " + edBlob + " c" },
		"inside options":       func(b string) string { return "restrict,port-for" + b + "warding ssh-ed25519 " + edBlob + " c" },
		"inside quoted option": func(b string) string { return `restrict,port-forwarding,command="a` + b + `b" ssh-ed25519 ` + edBlob + " c" },
		"between options and type": func(b string) string {
			return "restrict,port-forwarding " + b + "ssh-ed25519 " + edBlob + " c"
		},
		"between type and blob": func(b string) string { return "restrict,port-forwarding ssh-ed25519 " + b + edBlob + " c" },
		"inside base64":         func(b string) string { return "restrict,port-forwarding ssh-ed25519 " + edBlob[:half] + b + edBlob[half:] + " c" },
		"after blob":            func(b string) string { return "restrict,port-forwarding ssh-ed25519 " + edBlob + b },
		"inside comment":        func(b string) string { return "restrict,port-forwarding ssh-ed25519 " + edBlob + " co" + b + "mment" },
		"trailing":              func(b string) string { return "restrict,port-forwarding ssh-ed25519 " + edBlob + " c" + b },
		"trailing after space":  func(b string) string { return "restrict,port-forwarding ssh-ed25519 " + edBlob + " c " + b },
	}
	k := "ssh-ed25519 " + edBlob
	before := parseKeyed([]byte("restrict,port-forwarding "+k+" c\n"), "~/.ssh/authorized_keys")
	for pos, mk := range positions {
		for _, b := range outsideBytes {
			line := mk(b)
			t.Run(fmt.Sprintf("%s/%q", pos, b), func(t *testing.T) {
				if got, ok := parseAuthorizedKeyLine(line); ok && !got.uncertain {
					t.Errorf("parsed as certain: %q", line)
				}
				if strings.Contains(b, "\n") {
					return
				}
				after := parseKeyed([]byte(line+"\n"+k+"\n"), "~/.ssh/authorized_keys")
				got := upsertTwice(t, before, after)
				if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened {
					t.Fatalf("want one high widened alert, got %+v", got)
				}
			})
		}
	}
	// The allowed set alone stays certain.
	if got, ok := parseAuthorizedKeyLine(" \trestrict,port-forwarding " + k + " a~b!c \t"); !ok || got.uncertain {
		t.Fatalf("a line of printable ASCII, space and tab must be certain: %+v %v", got, ok)
	}
}
