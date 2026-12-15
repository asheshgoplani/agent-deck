//go:build unix

package agentpaths

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// Round-4 review: the private-group exception must fail closed. Every shape
// here puts another account into the user's group (or leaves the account
// database not fully known), and group write must then be refused for the
// home, config.toml and an ancestor alike. glibc 2.39 behaviour behind the
// shapes: fgetgrent/fgetpwent read the gid with strtoul ("01001", "+1001"
// and " 1001" are 1001), and nss_database.c / nss_action_parse.c read
// nsswitch.conf (a database name ends at white space or ':', an action
// ends at ']' and needs no space after it, initgroups decides supplementary
// groups).

func runRefused(t *testing.T, shapes map[string]func(gid string) accounts) {
	t.Helper()
	for layout, build := range groupWriteLayouts {
		for name, acct := range shapes {
			t.Run(layout+"/"+name, func(t *testing.T) {
				setupHome(t)
				home, obj, want := build(t)
				fakeAccounts(t, acct(gidOf(t, obj)))
				wantHomeRefused(t, home, want)
			})
		}
	}
}

// Fable's 8 break shapes (x 3 layouts = 24 probes).
func TestR4PrivateGroupBreaks(t *testing.T) {
	runRefused(t, map[string]func(gid string) accounts{
		"second group entry, gid with leading zero, bob listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nshared:x:0" + gid + ":bob\n", passwd: meLine(gid)}
		},
		"second group entry, gid with plus sign, bob listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nshared:x:+" + gid + ":bob\n", passwd: meLine(gid)}
		},
		"second group entry, gid with leading space, bob listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nshared:x: " + gid + ":bob\n", passwd: meLine(gid)}
		},
		"bob's primary gid written with leading zero": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:0" + gid + "::/home/bob:/bin/sh\n"}
		},
		"bob's primary gid written with plus sign": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:+" + gid + "::/home/bob:/bin/sh\n"}
		},
		"nsswitch: no space after the action bracket": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files\ngroup: files [NOTFOUND=continue]ldap\n"}
		},
		"nsswitch: database line without a colon": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd files sss\ngroup files sss\n"}
		},
		"nsswitch: initgroups from sss": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files\ngroup: files\ninitgroups: files sss\n"}
		},
	})
}

// Fable's controls: shapes that were already refused or accepted and must
// stay so.
func TestR4PrivateGroupControls(t *testing.T) {
	runRefused(t, map[string]func(gid string) accounts{
		"nsswitch: tab separated, sss": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd:\tfiles\tsss\ngroup:\tfiles\n"}
		},
		"nsswitch: no space before bracket": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files\ngroup: files[NOTFOUND=continue]ldap\n"}
		},
		"nsswitch: no space after colon, ldap": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd:files\ngroup:ldap\n"}
		},
		"nsswitch: space before colon, ldap": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd : files\ngroup : files ldap\n"}
		},
		"nsswitch: multi-word action then ldap": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files\ngroup: files [ NOTFOUND=continue UNAVAIL=continue ] ldap\n"}
		},
		"two group entries with the gid, second lists bob": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nalias:x:" + gid + ":bob\n", passwd: meLine(gid)}
		},
		"member list has me and bob": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":me,bob\n", passwd: meLine(gid)}
		},
		"group file empty": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "\n", passwd: meLine(gid)}
		},
		"group line longer than the scanner buffer": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "big:x:77:" + strings.Repeat("a", 70000) + "\nme:x:" + gid + ":\n", passwd: meLine(gid)}
		},
		"gid is another group's, user primary differs": func(gid string) accounts {
			return accounts{gid: "999999", nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine("999999")}
		},
	})
	accepted := map[string]func(gid string) accounts{
		"group NOT named after the user, no member": func(gid string) accounts {
			return accounts{gid: gid, nssName: "zebra", group: "zebra:x:" + gid + ":\n", passwd: meLine(gid)}
		},
		"nsswitch: comment mentions sss": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: "passwd: files # sss\ngroup: files\n"}
		},
	}
	for layout, build := range groupWriteLayouts {
		for name, acct := range accepted {
			t.Run("accepted/"+layout+"/"+name, func(t *testing.T) {
				setupHome(t)
				home, obj, want := build(t)
				fakeAccounts(t, acct(gidOf(t, obj)))
				wantPrivateGroupAccepted(t, home, want)
			})
		}
	}
}

// Claude's probe A: 3 spellings x 3 layouts x (listed member, other
// account's primary gid) = 18 probes.
func TestR4_NonCanonicalGidFieldRefused(t *testing.T) {
	for _, prefix := range []string{"0", " ", "+"} {
		pad := func(gid string) string { return prefix + gid }
		runRefused(t, map[string]func(gid string) accounts{
			"spelling " + strconv.Quote(prefix) + ", listed member": func(gid string) accounts {
				return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nalias:x:" + pad(gid) + ":bob\n", passwd: meLine(gid)}
			},
			"spelling " + strconv.Quote(prefix) + ", other primary gid": func(gid string) accounts {
				return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:" + pad(gid) + "::/home/bob:/bin/sh\n"}
			},
		})
	}
}

// Claude's probe B: initgroups on sss (3 probes).
func TestR4_InitgroupsNotLocalRefused(t *testing.T) {
	runRefused(t, map[string]func(gid string) accounts{
		"initgroups: files sss": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid),
				nss: "passwd: files\ngroup: files\ninitgroups: files sss\n"}
		},
	})
}

// Claude's probe C, under the locked rule: any systemd userdb record (a
// "bob:me.membership", a bob.user with "memberOf" or "gid", a .group), an
// unlistable drop-in dir, or a systemd-homed service means accounts may
// exist that the file scans cannot see: refused, even with files-only
// nsswitch. With none, a clean private group is accepted.
func TestR4_SystemdUserdbDropInRefused(t *testing.T) {
	clean := func(gid string) accounts {
		return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid)}
	}
	with := func(userdb, svcs []string) func(gid string) accounts {
		return func(gid string) accounts {
			a := clean(gid)
			a.userdb, a.userdbServices = userdb, svcs
			return a
		}
	}
	runRefused(t, map[string]func(gid string) accounts{
		"membership drop-in (/etc/userdb)":   with([]string{"0/bob:me.membership"}, nil),
		"user drop-in (/run/userdb)":         with([]string{"1/bob.user"}, nil),
		"group drop-in (/run/host/userdb)":   with([]string{"2/shared.group"}, nil),
		"user drop-in (/usr/lib/userdb)":     with([]string{"3/bob.user"}, nil),
		"user drop-in (/usr/local/lib)":      with([]string{"4/bob.user"}, nil),
		"drop-in dir cannot be listed":       with([]string{"0/"}, nil),
		"systemd-homed service":              with(nil, []string{"io.systemd.Home"}),
		"homed service beside dynamic users": with(nil, []string{"io.systemd.DynamicUser", "io.systemd.Home"}),
	})
	for layout, build := range groupWriteLayouts {
		t.Run("accepted/"+layout+"/no records, dynamic-user service only (deckbox)", func(t *testing.T) {
			setupHome(t)
			home, obj, want := build(t)
			fakeAccounts(t, with(nil, []string{"io.systemd.DynamicUser", "io.systemd.Multiplexer"})(gidOf(t, obj)))
			wantPrivateGroupAccepted(t, home, want)
		})
	}
}

// The locked rule's other conditions: only "files" counts as local (systemd,
// compat and directory services do not), nsswitch.conf must parse cleanly
// with explicit passwd and group lines, every gid and uid field must parse
// as a base-10 number in range, every line must be well formed, and the
// user's own passwd entry must be there, once, with this uid and the gid.
func TestR4_LockedRuleRefusals(t *testing.T) {
	nss := func(body string) func(gid string) accounts {
		return func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid), nss: body}
		}
	}
	uid := strconv.Itoa(os.Getuid())
	runRefused(t, map[string]func(gid string) accounts{
		// Sources other than files.
		"nsswitch: files systemd (Ubuntu default)": nss("passwd: files systemd\ngroup: files [SUCCESS=merge] systemd\n"),
		"nsswitch: compat":                         nss("passwd: compat\ngroup: compat\n"),
		"nsswitch: winbind":                        nss("passwd: files winbind\ngroup: files winbind\n"),
		"nsswitch: initgroups from systemd":        nss("passwd: files\ngroup: files\ninitgroups: files systemd\n"),
		"nsswitch: database name in capitals":      nss("passwd: files\ngroup: files\nGroup: ldap\n"),
		"nsswitch: source in capitals":             nss("passwd: files\ngroup: FILES\n"),
		// nsswitch lines glibc would not read cleanly.
		"nsswitch: unclosed action":           nss("passwd: files\ngroup: files [NOTFOUND=continue ldap\n"),
		"nsswitch: unknown action":            nss("passwd: files\ngroup: files [NOTFOUND=maybe] files\n"),
		"nsswitch: action before any source":  nss("passwd: files\ngroup: [NOTFOUND=return] files\n"),
		"nsswitch: two actions in a row":      nss("passwd: files\ngroup: files [NOTFOUND=return] [UNAVAIL=return] files\n"),
		"nsswitch: database with no sources":  nss("passwd: files\ngroup:\n"),
		"nsswitch: line starting with colon":  nss("passwd: files\ngroup: files\n: ldap\n"),
		"nsswitch: no passwd line":            nss("group: files\n"),
		"nsswitch: no group line":             nss("passwd: files\n"),
		"nsswitch: missing, no /usr/etc copy": nss("-"),
		// gid and uid fields that do not parse cleanly, and malformed lines.
		"gid past 32 bits wraps to the gid, bob listed": func(gid string) accounts {
			n, _ := strconv.ParseUint(gid, 10, 32)
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nwrap:x:" + strconv.FormatUint(n+1<<32, 10) + ":bob\n", passwd: meLine(gid)}
		},
		"group line with an empty gid, bob listed": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\nodd:x::bob\n", passwd: meLine(gid)}
		},
		"group line with three fields": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\njunk:x:" + gid + "\n", passwd: meLine(gid)}
		},
		"group line with five fields": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + "::\n", passwd: meLine(gid)}
		},
		"passwd line with four fields": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:7\n"}
		},
		"passwd uid not a number": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:abc:7::/home/bob:/bin/sh\n"}
		},
		"passwd gid with trailing space": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "bob:x:4242:" + gid + " ::/home/bob:/bin/sh\n"}
		},
		// The user's own entry.
		"user's name on a second entry with another uid": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: meLine(gid) + "me:x:4242:" + gid + "::/home/me2:/bin/sh\n"}
		},
		"user's own entry missing from /etc/passwd": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: "root:x:0:0:root:/root:/bin/sh\n"}
		},
		"user's own entry has another primary gid": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":\n", passwd: "me:x:" + uid + ":4242::/home/me:/bin/sh\n"}
		},
		"group member list has a spaced name": func(gid string) accounts {
			return accounts{gid: gid, nssName: "me", group: "me:x:" + gid + ":me, bob\n", passwd: meLine(gid)}
		},
	})
}

// A group-write refusal says how to fix it: chmod g-w on the very object.
func TestR4_GroupWriteRefusalNamesChmodGW(t *testing.T) {
	for layout, build := range groupWriteLayouts {
		t.Run(layout, func(t *testing.T) {
			setupHome(t)
			sharedGroup(t)
			home, obj, _ := build(t)
			wantHomeRefused(t, home, "chmod g-w "+DisplayPath(obj))
		})
	}
}
