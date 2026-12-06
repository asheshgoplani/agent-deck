package security

import "testing"

// Sealed Claude r3: an edit that leaves the line count the same can still
// unmask a wider line behind it (from=, expiry-time= or a rejected option
// added to the first line); a line sshd rejects (port 0, a service name
// that may not resolve) must not shadow the lines after it; and without a
// digest key a value change hidden behind a narrowing edit is still high.
func TestFallThroughAndShadowingWidenings(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct {
		name, before, after string
		keyed               bool
	}{
		{"from= added to the first line unmasks a plain line", `command="backup" ` + k + "\n" + k, `from="10.0.0.1",command="backup" ` + k + "\n" + k, true},
		{"expiry-time= added to the first line", `command="backup" ` + k + "\n" + k, `expiry-time="20990101",command="backup" ` + k + "\n" + k, true},
		{"first line made rejected", `command="backup" ` + k + "\n" + k, `command="backup",bogus-opt ` + k + "\n" + k, true},
		{"port 0 line does not shadow", `command="c",permitopen="h:0" ` + k, `command="c",permitopen="h:0" ` + k + "\n" + `command="other" ` + k, true},
		{"service-name port line does not shadow", `command="c",permitopen="h:nosuchsvc" ` + k, `command="c",permitopen="h:nosuchsvc" ` + k + "\n" + `command="other" ` + k, true},
		{"unkeyed value change behind a narrowing", `command="/usr/bin/rsync-only" ` + k, `command="/bin/bash",no-pty ` + k, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			parse := parseAuthorizedKeys
			if c.keyed {
				parse = parseKeyed
			}
			got := upsertTwice(t, parse([]byte(c.before+"\n"), "~/.ssh/authorized_keys"), parse([]byte(c.after+"\n"), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != SeverityHigh {
				t.Fatalf("want one high alert, got %+v", got)
			}
		})
	}
}
