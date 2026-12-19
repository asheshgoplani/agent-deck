package issuereport

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSSHFixture(t *testing.T, name, data string) {
	t.Helper()
	p := filepath.Join(os.Getenv("HOME"), ".ssh", name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestIssue3695IncludeDoubleSlash(t *testing.T) {
	withConfiguredIdentity(t, "", "Include ~/.ssh//parts/*.conf")
	writeSSHFixture(t, "parts/node.conf", "Host orbitnode7\n User pilotuser7\n IdentityFile orbitkey7")
	checkSSHPreview(t, false)
}

func TestIssue3695IncludeParentTraversal(t *testing.T) {
	withConfiguredIdentity(t, "", "Include ~/.ssh/../.ssh/parts/*.conf")
	writeSSHFixture(t, "parts/node.conf", "Host orbitnode7\n User pilotuser7\n IdentityFile orbitkey7")
	checkSSHPreview(t, false)
}

// Generate a deterministic product of equivalent spellings. Require positive
// redaction and surviving prose so blanket suppression can't pass these cases.
func TestIssue3695PathVariants(t *testing.T) {
	withConfiguredIdentity(t, "", "")
	dir := filepath.Join(os.Getenv("HOME"), ".ssh")
	for _, base := range []string{"", "~/.ssh/", dir + "/", "%d/.ssh/", "${HOME}/.ssh/"} {
		for _, middle := range []string{"", "./", "PaRts///./../", "../.ssh//"} {
			for _, name := range []string{"PaRts", "SiTe Files"} {
				for _, tail := range []string{"", "/"} {
					prefix := base + middle + name + "///./"
					include := prefix + "node[12].conf" + tail
					key := prefix + "orbitkey7" + tail
					if strings.Contains(include, " ") || tail != "" {
						include, key = fmt.Sprintf("%q", include), fmt.Sprintf("%q", key)
					}
					writeSSHFixture(t, "config", "Include = "+include)
					writeSSHFixture(t, name+"/node1.conf", "Host orbitnode7\nUser pilotuser7\nIdentityFile "+key)
					resetIdentity()
					checkSSHPreview(t, false)
					if t.Failed() {
						t.Fatalf("failed for generated include %q", include)
					}
				}
			}
		}
	}
}

func checkSSHPreview(t *testing.T, unresolved bool) {
	t.Helper()
	const names = "orbitnode7 pilotuser7 orbitkey7"
	for _, k := range []Kind{KindBug, KindIdea} {
		raw := "retry " + names
		is := Build(Report{Kind: k, Title: raw, WhatHappened: raw, Steps: raw, Expected: raw, Surface: raw},
			Diagnostics{Terminal: raw, LogExcerpt: raw})
		clean, err := SanitizeIssue(k, is)
		if err != nil || clean.Text() != is.Text() {
			t.Errorf("%s preview changed on replay: %v", k, err)
		}
		for _, preview := range []Issue{is, clean} {
			for _, name := range strings.Fields(names) {
				if strings.Contains(strings.ToLower(preview.Text()), name) {
					t.Errorf("%s preview retained a private name", k)
					break
				}
			}
			want := "retry <host> <user> <path>"
			if unresolved {
				want = "<path>"
				if strings.Contains(preview.Body, "retry") {
					t.Errorf("%s preview retained uncertain free text", k)
				}
			}
			if preview.Title != TitlePrefix(k)+want || !strings.Contains(preview.Body, want) {
				t.Errorf("%s preview missing expected placeholders", k)
			}
		}
		if unresolved {
			is.Title = TitlePrefix(k) + raw
			is.Body += "\nInclude mystery\nHost " + raw
			again, err := SanitizeIssue(k, is)
			if err != nil || again.Text() != clean.Text() {
				t.Errorf("%s replay retained untrusted edits: %v", k, err)
			}
		}
	}
}

func TestIssue3695UnresolvedInclude(t *testing.T) {
	for _, tc := range []struct{ name, config, child string }{
		{"missing", "Include missing", ""},
		{"empty glob", "Include parts/*.conf", ""},
		{"unknown token", "Include %h/foo", ""},
		{"unknown variable", "Include ${OTHER}/foo", ""},
		{"outside", "Include ../outside.conf", ""},
		{"bad pattern", "Include parts/[", ""},
		{"bad quote", "Include \"parts/*", ""},
		{"missing argument", "Include", ""},
		{"nested failure", "Include parts/node", "Host knownnode7\nInclude missing"},
		{"partial glob", "Include parts/*", "User \"unterminated"},
		{"long line", "Include parts/node", strings.Repeat("#", 65537)},
		{"byte limit", "Include parts/node", strings.Repeat("#\n", 1<<19)},
		{"nonregular", "Include parts", ""},
		{"symlink", "Include parts/*", ""},
		{"partial directory glob", "Include groups/*/*.conf", ""},
		{"unreadable", "Include parts/node", ""},
		{"depth", "Include chain0", ""},
		{"file count", "Include many/*", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withConfiguredIdentity(t, "", tc.config)
			writeSSHFixture(t, "parts/node", tc.child)
			switch tc.name {
			case "symlink":
				if err := os.Symlink("../../outside", filepath.Join(os.Getenv("HOME"), ".ssh", "parts", "link")); err != nil {
					t.Fatal(err)
				}
			case "partial directory glob":
				writeSSHFixture(t, "groups/ok/site.conf", "Host knownnode7")
				if err := os.Symlink("../../outside", filepath.Join(os.Getenv("HOME"), ".ssh", "groups", "link")); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				p := filepath.Join(os.Getenv("HOME"), ".ssh", "parts", "node")
				if err := os.Chmod(p, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := os.ReadFile(p); err == nil {
					t.Skip("test process can read mode 000 files")
				}
			case "depth":
				for i := 0; i < 18; i++ {
					writeSSHFixture(t, fmt.Sprintf("chain%d", i), fmt.Sprintf("Include chain%d", i+1))
				}
			case "file count":
				for i := 0; i < 128; i++ {
					writeSSHFixture(t, fmt.Sprintf("many/%d", i), "# test")
				}
			case "partial glob":
				writeSSHFixture(t, "parts/first", "Host knownnode7")
			}
			checkSSHPreview(t, true)
			if got := Scrub("Host orbitnode7", os.Getenv("HOME")); got != "<path>" {
				t.Error("standalone scrub kept uncertain text")
			}
		})
	}
}

func TestIssue3695TitlePrefix(t *testing.T) {
	for _, config := range []string{"IdentityFile feature", "Host Feature", "ProxyJump feature", "User Bug"} {
		t.Run(config, func(t *testing.T) {
			withConfiguredIdentity(t, "", config)
			for _, k := range []Kind{KindBug, KindIdea} {
				is := Build(Report{Kind: k, Title: "Improve navigation"}, Diagnostics{})
				clean, err := SanitizeIssue(k, is)
				if is.Title != TitlePrefix(k)+"Improve navigation" || err != nil || clean.Text() != is.Text() {
					t.Errorf("%s form title did not round-trip: %v", k, err)
				}
			}
		})
	}
}

func TestIssue3695IdentityFileSpellings(t *testing.T) {
	withConfiguredIdentity(t, "", "")
	home := os.Getenv("HOME")
	for _, raw := range []string{"../Key Store/./orbitkey7", "%d//Key Store/orbitkey7", "${HOME}/Key Store/orbitkey7", "~/Key Store/../Key Store/orbitkey7"} {
		writeSSHFixture(t, "config", fmt.Sprintf("IdentityFile %q", raw))
		resetIdentity()
		full := filepath.Join(home, "Key Store", "orbitkey7")
		input := raw + " and " + full + " and orbitkey7"
		if got := Scrub(input, home); got != "<path> and <path> and <path>" {
			t.Error("expected literal, canonical and filename forms to be scrubbed")
		}
	}
}

func TestIssue3695RecheckIncludesBeforeReplay(t *testing.T) {
	withConfiguredIdentity(t, "", "Include parts/site")
	writeSSHFixture(t, "parts/site", "Host knownnode7")
	is := Build(Report{Kind: KindBug, Title: "Retry", WhatHappened: "Example"}, Diagnostics{})
	if is.Title != "[bug] Retry" {
		t.Fatal("expected ordinary text for a resolved include")
	}
	writeSSHFixture(t, "parts/site", "Include missing")
	clean, err := SanitizeIssue(KindBug, is)
	if err != nil || clean.Title != "[bug] <path>" || strings.Contains(clean.Body, "Example") {
		t.Errorf("replay relied on stale configuration: %v", err)
	}
}
