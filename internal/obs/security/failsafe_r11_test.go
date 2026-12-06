package security

import "testing"

// Sealed Claude r10: one RSA key written two ways. sshd strips leading
// zero bytes from RSA numbers, so a blob whose exponent is 00 01 00 01 is
// the same key as the canonical one, but the raw-blob fingerprint split
// them into two keys and a restricted line of one spelling could shadow
// (or stop shadowing) an unrestricted line of the other without a high
// alert. Keys are fingerprinted by their canonical encoding, and a line
// whose blob is not canonical (or does not parse) is uncertain.
const (
	rsaCanonB64 = "AAAAB3NzaC1yc2EAAAADAQABAAABAQDb9R8BaSECV3R6fpYNu3Bz3zRZ7ccQsz1511Zok0ANJ857OLc7iYwBVegD2iQjGtt5rMCeX0VsRxWx2IKRVLUjHf1TvKVru34Qw+NmCs35xywlcOT8Y47+arz38mduttSG+XRy3ogq09pjE1dndiQgOnAo85MePDCciAihS6g4E8bi1GF71tIz3fGZppQ5BxjvQ5faiLB31alSWu5oBARjMzWhkf//7TMWtFhoCsFW41YIYpwvGSP/rG2w9KIsVs4k4Vh7xDWoIZfIBQzB4km5FSHujSWy9kZbM5BEB4LxOx95fKzBsOUeJDSa1hbPXsjCTCnqjo9ucnPDYBCAfydT"
	// The same key with its exponent padded with a zero byte.
	rsaPaddedB64 = "AAAAB3NzaC1yc2EAAAAEAAEAAQAAAQEA2/UfAWkhAld0en6WDbtwc980We3HELM9eddWaJNADSfOezi3O4mMAVXoA9okIxrbeazAnl9FbEcVsdiCkVS1Ix39U7yla7t+EMPjZgrN+ccsJXDk/GOO/mq89/JnbrbUhvl0ct6IKtPaYxNXZ3YkIDpwKPOTHjwwnIgIoUuoOBPG4tRhe9bSM93xmaaUOQcY70OX2oiwd9WpUlruaAQEYzM1oZH//+0zFrRYaArBVuNWCGKcLxkj/6xtsPSiLFbOJOFYe8Q1qCGXyAUMweJJuRUh7o0lsvZGWzOQRAeC8TsfeXyswbDlHiQ0mtYWz17Iwkwp6o6PbnJzw2AQgH8nUw=="
	// What ssh-keygen -l prints for both spellings.
	rsaCanonFP = "SHA256:+9Dr1SIo8FynZ9MLm5bEs5yl3Axdt78lXTr5WXEpXKA"
)

func TestNonCanonicalBlobIsTheSameKeyAndUncertain(t *testing.T) {
	got, ok := parseAuthorizedKeyLine("ssh-rsa " + rsaPaddedB64 + " c")
	if !ok || got.fingerprint != rsaCanonFP || !got.uncertain {
		t.Fatalf("want the canonical fingerprint and an uncertain line, got %+v %v", got, ok)
	}
	if got, ok := parseAuthorizedKeyLine("ssh-rsa " + rsaCanonB64 + " c"); !ok || got.fingerprint != rsaCanonFP || got.uncertain {
		t.Fatalf("the canonical spelling is certain with ssh-keygen's fingerprint, got %+v %v", got, ok)
	}
	before := `restrict,command="/usr/local/bin/backup" ssh-rsa ` + rsaPaddedB64 + " c\nssh-rsa " + rsaCanonB64 + " c\n"
	for name, after := range map[string]string{
		"shadowing line removed":   "ssh-rsa " + rsaCanonB64 + " c\n",
		"shadowing line narrowed":  `from="10.9.9.9",restrict,command="/usr/local/bin/backup" ssh-rsa ` + rsaPaddedB64 + " c\nssh-rsa " + rsaCanonB64 + " c\n",
		"padded line added before": "ssh-rsa " + rsaPaddedB64 + " c\n" + before,
	} {
		t.Run(name, func(t *testing.T) {
			got := upsertTwice(t, parseKeyed([]byte(before), "~/.ssh/authorized_keys"), parseKeyed([]byte(after), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened || got[0].Key != rsaCanonFP {
				t.Fatalf("want one high widened alert for the key, got %+v", got)
			}
		})
	}
}

// Sealed Claude r10 (nit): sshd refuses an expiry-time before the epoch
// or at it; the parser must not call such a line valid and certain.
func TestExpiryTimeAtOrBeforeEpochIsUncertain(t *testing.T) {
	for _, v := range []string{"19000101", "19691231", "19700101Z", "197001010000", "19700101UTC"} {
		got, ok := parseAuthorizedKeyLine(`expiry-time="` + v + `" ssh-ed25519 ` + edBlob)
		if !ok || !got.uncertain {
			t.Errorf("%s: want an uncertain line, got %+v %v", v, got, ok)
		}
	}
	if got, ok := parseAuthorizedKeyLine(`expiry-time="20300101" ssh-ed25519 ` + edBlob); !ok || got.uncertain {
		t.Errorf("a date after the epoch stays certain, got %+v %v", got, ok)
	}
}
