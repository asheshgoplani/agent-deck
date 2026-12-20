package issuereport

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

func TestIssue3695MainConfigCounts(t *testing.T) {
	withConfiguredIdentity(t, "", `
 # Host comment
 Host * !orbit9hidden
 hOsT=orbit9alias orbit9extra
 HostName orbit9server
 User orbit9login
 Include parts/*.conf other/*.conf
 include=unresolved
 IdentityFile	orbit9key
 IdentityFile = "orbit9key2"
 Match host orbit9match
 ProxyJump orbit9jump
`)
	writeSSHFixture(t, "parts/site.conf", "Host orbit9child\nInclude config\nIdentityFile orbit9childkey")
	const want = "SSH config: present, Host lines: 2, Include lines: 2, IdentityFile lines: 2"
	for _, k := range []Kind{KindBug, KindIdea} {
		is := Build(Report{Kind: k, Title: "orbit9alias"}, Diagnostics{})
		if !strings.HasSuffix(is.Body, want+"\n") || strings.Contains(is.Text(), "orbit9") {
			t.Errorf("%s expected only main-file counts", k)
		}
	}
}

func TestIssue3695UnsafeConfig(t *testing.T) {
	// On an older reporter the FIFO open can block. Require the summary
	// policy first so the regression gate can run this test on the base.
	withConfiguredIdentity(t, "", "Host orbit9alias")
	if !strings.Contains(Build(Report{Kind: KindBug}, Diagnostics{}).Body, "SSH config: present") {
		t.Fatal("missing SSH summary")
	}
	for _, name := range []string{"symlink", "directory link", "fifo", "directory", "oversize", "long line"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dir := filepath.Join(home, ".ssh")
			conf := filepath.Join(dir, "config")
			if err := os.Mkdir(filepath.Join(home, "outside"), 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(home, "outside", "config")
			if err := os.WriteFile(target, []byte("Host orbit9outside"), 0600); err != nil {
				t.Fatal(err)
			}
			if name != "directory link" {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			switch name {
			case "symlink":
				err = os.Symlink(target, conf)
			case "directory link":
				err = os.Symlink(filepath.Dir(target), dir)
			case "fifo":
				err = syscall.Mkfifo(conf, 0600)
			case "directory":
				err = os.Mkdir(conf, 0700)
			case "oversize":
				writeSSHFixture(t, "config", "Host orbit9partial\n"+strings.Repeat("#\n", 1<<19))
			case "long line":
				writeSSHFixture(t, "config", "Host orbit9partial\n"+strings.Repeat("x", 65537))
			}
			if err != nil {
				t.Fatal(err)
			}
			is := Build(Report{Kind: KindBug, Title: "orbit9outside orbit9partial"}, Diagnostics{})
			if !strings.HasSuffix(is.Body, "SSH config: unavailable\n") || strings.Contains(is.Text(), "orbit9") {
				t.Error("unsafe configuration exposed text or partial counts")
			}
		})
	}
}

func TestIssue3695RecheckConfigBeforeReplay(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Report{Kind: KindBug, Title: "Retry", WhatHappened: "orbit9example"}
	is := Build(r, Diagnostics{})
	if is.Title != "[bug] Retry" || !strings.Contains(is.Body, "orbit9example") {
		t.Fatal("missing config suppressed ordinary text")
	}
	writeSSHFixture(t, "config", "# no directives\n")
	if got := Build(r, Diagnostics{}); got.Text() != is.Text() {
		t.Fatal("comments suppressed ordinary text")
	}
	writeSSHFixture(t, "config", "User orbit9example")
	clean, err := SanitizeIssue(KindBug, is)
	if err != nil || strings.Contains(clean.Text(), "orbit9example") || !strings.Contains(clean.Body, "SSH config: present") {
		t.Errorf("replay relied on stale configuration: %v", err)
	}
}
