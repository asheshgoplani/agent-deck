package agentpaths

import (
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
)

type kauthACE struct {
	who           [16]byte
	flags, rights uint32
}

var (
	testOwner = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	testOther = [16]byte{0xde, 0xad, 0xbe, 0xef, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	testStaff = [16]byte{0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0xab, 0xcd, 0xef, 0, 0, 0, 20}
)

// kauthFilesec builds a kauth_filesec as macOS returns it (little-endian).
func kauthFilesec(count uint32, aces ...kauthACE) []byte {
	b := binary.LittleEndian.AppendUint32(nil, kauthFilesecMagic)
	b = append(b, testOwner[:]...)
	b = append(b, make([]byte, 16)...) // group GUID
	b = binary.LittleEndian.AppendUint32(b, count)
	b = binary.LittleEndian.AppendUint32(b, 0) // ACL flags
	for _, a := range aces {
		b = append(b, a.who[:]...)
		b = binary.LittleEndian.AppendUint32(b, a.flags)
		b = binary.LittleEndian.AppendUint32(b, a.rights)
	}
	return b
}

func aces(a ...kauthACE) []byte { return kauthFilesec(uint32(len(a)), a...) }

const (
	kAllow, kDeny                 = 1, 2
	kFileInherit, kDirInherit     = 1 << 5, 1 << 6
	kOnlyInherit                  = 1 << 8
	rightRead, rightList          = 1 << 1, 1 << 1
	rightWrite, rightDelete       = 1 << 2, 1 << 4
	rightAppend, rightDeleteChild = 1 << 5, 1 << 6
	rightReadAttr, rightWriteAttr = 1 << 7, 1 << 8
	rightWriteExt, rightWriteSec  = 1 << 10, 1 << 12
	rightChown                    = 1 << 13
	rightGenericAll               = 1 << 21
	rightGenericWrite             = 1 << 23
	rightGenericRead              = 1 << 24
)

func TestKauthWriteGrant(t *testing.T) {
	refused := map[string][]byte{
		"everyone write":           aces(kauthACE{kauthEveryone, kAllow, rightWrite}),
		"staff add_subdirectory":   aces(kauthACE{testStaff, kAllow, rightAppend}),
		"other delete_child":       aces(kauthACE{testOther, kAllow, rightDeleteChild}),
		"other delete":             aces(kauthACE{testOther, kAllow, rightDelete}),
		"other writeattr":          aces(kauthACE{testOther, kAllow, rightWriteAttr}),
		"other writeextattr":       aces(kauthACE{testOther, kAllow, rightWriteExt}),
		"other writesecurity":      aces(kauthACE{testOther, kAllow, rightWriteSec}),
		"other chown":              aces(kauthACE{testOther, kAllow, rightChown}),
		"other generic all":        aces(kauthACE{testOther, kAllow, rightGenericAll}),
		"other generic write":      aces(kauthACE{testOther, kAllow, rightGenericWrite}),
		"inherited":                aces(kauthACE{kauthEveryone, kAllow | 1<<4, rightWrite}),
		"inherit only":             aces(kauthACE{kauthEveryone, kAllow | kOnlyInherit | kFileInherit | kDirInherit, rightWrite}),
		"deny then allow":          aces(kauthACE{testOther, kDeny, rightWrite}, kauthACE{testOther, kAllow, rightWrite}),
		"the owner's own entry":    aces(kauthACE{testOwner, kAllow, rightWrite}),
		"after harmless entries":   aces(kauthACE{testOther, kAllow, rightRead}, kauthACE{testOther, kDeny, rightWrite}, kauthACE{testStaff, kAllow, rightDeleteChild}),
		"compat uid of a non-root": aces(kauthACE{[16]byte{0xff, 0xff, 0xee, 0xee, 0xdd, 0xdd, 0xcc, 0xcc, 0xbb, 0xbb, 0xaa, 0xaa, 0, 0, 0x01, 0xf5}, kAllow, rightWrite}),
	}
	for name, fsec := range refused {
		t.Run("refused: "+name, func(t *testing.T) {
			who, err := kauthWriteGrant(fsec)
			if err != nil || who == "" {
				t.Fatalf("kauthWriteGrant() = %q, %v; want a grantee", who, err)
			}
		})
	}
	accepted := map[string][]byte{
		"no ACL":           kauthFilesec(kauthNoACL),
		"no entries":       aces(),
		"deny only":        aces(kauthACE{kauthEveryone, kDeny, rightDelete}),
		"read only":        aces(kauthACE{kauthEveryone, kAllow, rightList | rightReadAttr | rightGenericRead}),
		"root":             aces(kauthACE{kauthRoot(), kAllow, rightWrite}),
		"audit, not allow": aces(kauthACE{kauthEveryone, 3, rightWrite}),
	}
	for name, fsec := range accepted {
		t.Run("accepted: "+name, func(t *testing.T) {
			if who, err := kauthWriteGrant(fsec); err != nil || who != "" {
				t.Fatalf("kauthWriteGrant() = %q, %v; want none", who, err)
			}
		})
	}
	malformed := map[string][]byte{
		"empty":         nil,
		"short header":  kauthFilesec(0)[:40],
		"bad magic":     append([]byte{0, 0, 0, 0}, kauthFilesec(0)[4:]...),
		"big-endian":    binary.BigEndian.AppendUint32(nil, kauthFilesecMagic),
		"count too big": kauthFilesec(2, kauthACE{kauthEveryone, kDeny, rightDelete}),
		"huge count":    kauthFilesec(0xfffffffe),
	}
	for name, fsec := range malformed {
		t.Run("malformed: "+name, func(t *testing.T) {
			if who, err := kauthWriteGrant(fsec); err == nil {
				t.Fatalf("kauthWriteGrant() = %q, nil; want an error", who)
			}
		})
	}
}

func TestKauthName(t *testing.T) {
	for g, want := range map[[16]byte]string{
		kauthEveryone: "everyone",
		testStaff:     "group 20",
		{0xff, 0xff, 0xee, 0xee, 0xdd, 0xdd, 0xcc, 0xcc, 0xbb, 0xbb, 0xaa, 0xaa, 0, 0, 0x01, 0xf5}: "uid 501",
		{0xaa, 0xaa, 0xbb, 0xbb, 0xcc, 0xcc, 0xdd, 0xdd, 0xee, 0xee, 0xff, 0xff, 0, 0, 0, 12}:      "gid 12",
	} {
		if got := kauthName(g); got != want {
			t.Errorf("kauthName(%x) = %q, want %q", g, got, want)
		}
	}
	if got := kauthName(testOther); !strings.Contains(got, "DEADBEEF-0506-0708-090A-0B0C0D0E0F10") {
		t.Errorf("kauthName(other) = %q; want the UUID", got)
	}
}

// attrReply builds a getattrlist reply holding fsec (none when nil).
func attrReply(returned uint32, fsec []byte) []byte {
	le := binary.LittleEndian
	b := make([]byte, attrReplyFixed, attrReplyFixed+len(fsec))
	le.PutUint32(b[4:], returned)
	if fsec != nil {
		le.PutUint32(b[attrReplyExtSec:], uint32(attrReplyFixed-attrReplyExtSec))
		le.PutUint32(b[attrReplyExtSec+4:], uint32(len(fsec)))
	}
	b = append(b, fsec...)
	le.PutUint32(b, uint32(len(b)))
	return append(b, make([]byte, 64)...) // the rest of the caller's buffer
}

func TestParseAttrReply(t *testing.T) {
	fsec := aces(kauthACE{kauthEveryone, kAllow, rightWrite})
	got, err := parseAttrReply(attrReply(attrCmnExtendedSecurity, fsec))
	if err != nil || string(got) != string(fsec) {
		t.Fatalf("parseAttrReply() = %x, %v", got, err)
	}
	if got, err := parseAttrReply(attrReply(0, nil)); err != nil || got != nil {
		t.Fatalf("no ACL returned: parseAttrReply() = %x, %v; want nil, nil", got, err)
	}
	if got, err := parseAttrReply(attrReply(attrCmnExtendedSecurity, nil)); err != nil || got != nil {
		t.Fatalf("empty ACL reference: parseAttrReply() = %x, %v; want nil, nil", got, err)
	}
	set := func(off int, v uint32) []byte {
		b := attrReply(attrCmnExtendedSecurity, fsec)
		binary.LittleEndian.PutUint32(b[off:], v)
		return b
	}
	bad := map[string][]byte{
		"short buffer":              make([]byte, attrReplyFixed-1),
		"length too small":          set(0, 8),
		"length past buffer":        set(0, uint32(attrReplyFixed+len(fsec)+64+1)),
		"ACL past length":           set(attrReplyExtSec+4, uint32(len(fsec)+1)),
		"ACL inside the fixed part": set(attrReplyExtSec, 0),
		"negative offset":           set(attrReplyExtSec, 0xfffffff0),
	}
	for name, b := range bad {
		t.Run(name, func(t *testing.T) {
			if got, err := parseAttrReply(b); err == nil {
				t.Fatalf("parseAttrReply() = %x, nil; want an error", got)
			}
		})
	}
}

// A reply captured on macOS 26.6 (APFS, arm64) for a directory after
// chmod +a "user:<me> allow add_file", requested with ATTR_CMN_UUID too
// (which came back null, hence no owner exception). Its fixed part held
// 16 more bytes (the UUID), so the ACL reference points 16 bytes further.
func TestParseAttrReplyCapturedOnMac(t *testing.T) {
	b, _ := hex.DecodeString("74000000" + "0000c080" + strings.Repeat("00", 16) + "18000000" + "44000000" +
		strings.Repeat("00", 16) + "6dc12c01" + strings.Repeat("00", 32) + "01000000" + "00000000" +
		"e3210dda89f147fb86ef611a31b963f6" + "01000000" + "04000000" + strings.Repeat("00", 32))
	// The fixed part this build asks for is 16 bytes shorter: drop the UUID.
	b = append(b[:attrReplyFixed:attrReplyFixed], b[attrReplyFixed+16:]...)
	binary.LittleEndian.PutUint32(b, 0x74-16)
	binary.LittleEndian.PutUint32(b[attrReplyExtSec:], 0x18-16)
	fsec, err := parseAttrReply(b)
	if err != nil {
		t.Fatal(err)
	}
	who, err := kauthWriteGrant(fsec)
	if err != nil || !strings.Contains(who, "E3210DDA-89F1-47FB-86EF-611A31B963F6") {
		t.Fatalf("kauthWriteGrant() = %q, %v; want the add_file entry", who, err)
	}
}
