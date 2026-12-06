package security

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode"
)

// Fuzz tests for every parser of command output and /proc: no input may
// panic them, and no returned text field may carry a control rune. Login
// and listen signals are also held to their closed class sets and key
// shapes, which leave no room for a raw address.

// checkSignalsClean fails when a signal text field carries a control rune.
func checkSignalsClean(t *testing.T, sigs []Signal) {
	t.Helper()
	for _, s := range sigs {
		blob, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("marshal %+v: %v", s, err)
		}
		for _, field := range []string{s.Key, s.Meta.User, s.Meta.Process, s.Meta.Comment, s.Meta.KeyType} {
			for _, r := range field {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					t.Errorf("signal field %q carries control rune %U (%s)", field, r, blob)
				}
			}
		}
	}
}

func FuzzParseLast(f *testing.F) {
	f.Add(lastLinux)
	f.Add(lastDarwin)
	f.Add("x Sat Dec  5 10:11:12 2026")
	f.Add(":: :: :: Sun Dec  6 09:00 ")
	f.Fuzz(func(t *testing.T, out string) {
		sigs, err := parseLast([]byte(out), time.UTC, now, time.Time{})
		if err != nil {
			return
		}
		checkSignalsClean(t, sigs)
		for _, s := range sigs {
			switch s.Meta.SourceClass {
			case ClassLoopback, ClassTailscale, ClassPrivate, ClassPublic, ClassAny, ClassUnknown:
			default:
				t.Errorf("source class %q outside the closed set", s.Meta.SourceClass)
			}
		}
	})
}

func FuzzParseJournal(f *testing.F) {
	f.Add(journalSSHD)
	f.Add("2026-12-06T10:01:02Z Invalid user")
	// Year 0 at +0100 is year -1 in UTC: not a valid hour key.
	f.Add("0000-01-01T00:00:00+0100 box sshd[1]: Invalid user x")
	f.Fuzz(func(t *testing.T, out string) {
		sigs, total, err := parseJournal([]byte(out))
		if err != nil {
			return
		}
		sum := 0
		for _, s := range sigs {
			sum += s.Meta.Count
			if s.Meta.Hour != s.Key || len(s.Key) != len("2006-01-02T15") {
				t.Errorf("hour key %q / %q", s.Key, s.Meta.Hour)
			}
		}
		if sum != total {
			t.Errorf("hour counts sum to %d, total %d", sum, total)
		}
		checkSignalsClean(t, sigs)
	})
}

func FuzzParseProcNet(f *testing.F) {
	f.Add(procNetTCP)
	f.Add(procNetTCP6)
	f.Add("0: zz:zz 0 0A 0 0 0 0 0 1")
	f.Fuzz(func(t *testing.T, data string) {
		for _, l := range parseProcNet([]byte(data), "tcp4") {
			if l.port < 0 || l.port > 65535 {
				t.Errorf("port %d out of range", l.port)
			}
			checkSignalsClean(t, []Signal{portSignal(l.family, classifyAddr(l.addr), l.port, "")})
		}
	})
}

func FuzzParseLsof(f *testing.F) {
	f.Add(lsofOut)
	f.Add("p1\nc\x1b[2Jevil\nf1\ntIPv6\nn[::1]:22\n")
	f.Add("n:\nn*:\nn[]:1\n")
	f.Fuzz(func(t *testing.T, out string) {
		sigs := parseLsof([]byte(out))
		checkSignalsClean(t, sigs)
		for _, s := range sigs {
			if strings.Count(s.Key, "/") != 2 {
				t.Errorf("listen key shape %q", s.Key)
			}
		}
	})
}
