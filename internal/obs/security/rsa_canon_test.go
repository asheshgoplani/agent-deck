package security

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"math/big"
	"strings"
	"testing"
)

// Sealed Claude r11 F1: x/crypto refuses ssh-rsa keys whose exponent is
// over 24 bits, under 3 or even, but sshd accepts them, and sshd strips
// leading zero bytes from mpints. Such a key spelled two ways (one with
// zero-padded e or n) must be one key with one fingerprint, else removing a
// restricted line of one spelling lets sshd fall through to an unrestricted
// line of the other with no alert.

// testMpint encodes x as an SSH mpint, independently of the code under
// test: minimal big-endian bytes, one 0x00 first when the high bit is set,
// after pad extra 0x00 bytes.
func testMpint(x *big.Int, pad int) []byte {
	b := x.Bytes()
	if len(b) > 0 && b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}
	b = append(make([]byte, pad), b...)
	out := binary.BigEndian.AppendUint32(nil, uint32(len(b))) //nolint:gosec // G115: test sizes are small
	return append(out, b...)
}

func testRSABlob(e, n *big.Int, padE, padN int) []byte {
	b := binary.BigEndian.AppendUint32(nil, 7)
	b = append(b, "ssh-rsa"...)
	b = append(b, testMpint(e, padE)...)
	return append(b, testMpint(n, padN)...)
}

func testFingerprint(blob []byte) string {
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// bigERSA is an ssh-rsa key x/crypto refuses: e = 2^31+1.
var (
	bigE = new(big.Int).SetUint64(1<<31 + 1)
	bigN = new(big.Int).SetBytes([]byte(strings.Repeat("\xc3", 255) + "\x01"))
)

func TestRSAKeyRefusedByXCryptoIsOneKeyAcrossPadding(t *testing.T) {
	canon := testRSABlob(bigE, bigN, 0, 0)
	padded := testRSABlob(bigE, bigN, 1, 2)
	b := base64.StdEncoding.EncodeToString
	pc, ok1 := parseAuthorizedKeyLine("ssh-rsa " + b(canon))
	pp, ok2 := parseAuthorizedKeyLine("ssh-rsa " + b(padded))
	if !ok1 || !ok2 || pc.fingerprint != testFingerprint(canon) || pp.fingerprint != pc.fingerprint {
		t.Fatalf("both spellings must be one key with the canonical fingerprint: %+v %+v", pc, pp)
	}
	before := `restrict,command="/bin/true" ssh-rsa ` + b(canon) + "\nssh-rsa " + b(padded) + "\n"
	after := "ssh-rsa " + b(padded) + "\n"
	got := upsertTwice(t, parseKeyed([]byte(before), "~/.ssh/authorized_keys"), parseKeyed([]byte(after), "~/.ssh/authorized_keys"))
	if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened || got[0].Key != testFingerprint(canon) {
		t.Fatalf("want one high widened alert for the key, got %+v", got)
	}
}

// Two spellings of an ssh-rsa key that differ only by mpint zero padding
// map to the same fingerprint, whatever e and n are.
func FuzzRSAPaddingSameFingerprint(f *testing.F) {
	f.Add([]byte{0x80, 0, 0, 1}, []byte(strings.Repeat("\xc3", 64)), uint8(1), uint8(0))
	f.Add([]byte{1, 0, 1}, []byte(strings.Repeat("\x7e", 64)), uint8(0), uint8(3))
	f.Add([]byte{3}, []byte{0xff, 1}, uint8(2), uint8(2))
	f.Fuzz(func(t *testing.T, eb, nb []byte, padE, padN uint8) {
		if len(eb) > 64 || len(nb) > 1024 {
			return
		}
		e, n := new(big.Int).SetBytes(eb), new(big.Int).SetBytes(nb)
		if n.BitLen() < 64 { // a blob needs a body; tiny n is not a key
			return
		}
		canon := testRSABlob(e, n, 0, 0)
		padded := testRSABlob(e, n, int(padE%4), int(padN%4))
		b := base64.StdEncoding.EncodeToString
		pc, okc := parseAuthorizedKeyLine("ssh-rsa " + b(canon))
		pp, okp := parseAuthorizedKeyLine("ssh-rsa " + b(padded))
		if !okc || !okp {
			t.Fatalf("both spellings must be listed: %v %v", okc, okp)
		}
		if pc.fingerprint != pp.fingerprint {
			t.Fatalf("padding split one key: %s vs %s", pc.fingerprint, pp.fingerprint)
		}
		if pc.fingerprint != testFingerprint(canon) {
			t.Fatalf("fingerprint is not the canonical encoding's")
		}
	})
}
