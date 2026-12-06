package security

import "testing"

// Sealed Claude r9: strings.TrimSpace strips Unicode white space from the
// end of a line, but sshd splits the blob only on space and tab and its
// base64 decoder fails on those bytes, so it rejects the line. A line with
// trailing white space other than ASCII is uncertain and never hides the
// key's later lines.
func TestTrailingUnicodeSpaceLineDoesNotHideWidening(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, sp := range []string{" ", "\u0085", "　", " ", "  \t"} {
		t.Run(sp, func(t *testing.T) {
			before := "restrict,port-forwarding " + k + "\n"
			after := "restrict,port-forwarding " + k + sp + "\n" + k + "\n"
			got := upsertTwice(t, parseKeyed([]byte(before), "~/.ssh/authorized_keys"), parseKeyed([]byte(after), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened {
				t.Fatalf("want one high widened alert, got %+v", got)
			}
		})
	}
}
