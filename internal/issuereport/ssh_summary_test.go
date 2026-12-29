package issuereport

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Put the same private data in every free-text input, including the ones
// that only appear in the footer, disclosure or diagnostics. Search the
// complete issue and the URL as well as a replay with untrusted edits.
func checkSSHValuesAbsent(t *testing.T, raw, marker string) {
	t.Helper()
	for _, kind := range []Kind{KindBug, KindIdea} {
		r := Report{Kind: kind, Title: raw, WhatHappened: raw, Steps: raw,
			Expected: raw, Tool: raw, Surface: raw, AIAuthored: true, AIModel: raw}
		d := Diagnostics{Version: raw, OS: raw, Arch: raw, Terminal: raw, Tool: raw, LogExcerpt: raw}
		preview := Build(r, d)
		clean, err := SanitizeIssue(kind, preview)
		if err != nil || clean.Text() != preview.Text() {
			t.Errorf("%s replay changed preview: %v", kind, err)
		}
		edited := preview
		edited.Title = TitlePrefix(kind) + marker
		edited.Body += "\n" + raw
		replayed, err := SanitizeIssue(kind, edited)
		if err != nil {
			t.Fatal(err)
		}
		for stage, issue := range map[string]Issue{"preview": preview, "replay": clean, "edited": replayed} {
			u, _ := NewIssueURL(issue)
			text := strings.ToLower(issue.Text() + u)
			if strings.Contains(text, strings.ToLower(marker)) || strings.Contains(text, "real.conf") || strings.Contains(text, "parts/") {
				t.Errorf("%s %s retained SSH value text", kind, stage)
			}
			if !strings.Contains(issue.Body, "SSH config: present") {
				t.Errorf("%s %s missing SSH presence summary", kind, stage)
			}
		}
	}
}

func TestIssue3695NoSSHValues(t *testing.T) {
	for _, tc := range []struct{ name, config, prose string }{
		{"negated host", "Host * !orbit9hidden", "orbit9hidden"},
		{"negated match", "Match host *.orbit9zone,!orbit9hidden user !orbit9login", "orbit9hidden orbit9zone orbit9login"},
		{"link parent", "Include link/../real.conf", "orbit9linked orbit9user orbit9decoy link/../real.conf"},
		{"identity parent", "IdentityFile ~/x/../orbit9dir/orbit9key", "~/orbit9dir/orbit9key"},
		{"certificate token", "CertificateFile %d/orbit9dir/orbit9cert", "~/orbit9dir/orbit9cert"},
		{"known hosts variable", "UserKnownHostsFile ${HOME}/orbit9dir/orbit9known", "~/orbit9dir/orbit9known"},
		{"dot glob", "Include ./parts/*.conf", "orbit9child orbit9login ./parts/orbit9site.conf"},
		{"bare filename", "IdentityFile orbit9key", "orbit9key"},
		{"double slash", "Include ~/.ssh//parts/*.conf", "orbit9child orbit9login orbit9site"},
		{"parent glob", "Include ~/.ssh/../.ssh/parts/*.conf", "orbit9child orbit9login orbit9site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withConfiguredIdentity(t, "", tc.config)
			writeSSHFixture(t, "parts/orbit9site.conf", "Host orbit9child\nUser orbit9login")
			if tc.name == "link parent" {
				writeSSHFixture(t, "sub/deep/file", "")
				writeSSHFixture(t, "real.conf", "Host orbit9decoy")
				writeSSHFixture(t, "sub/real.conf", "Host orbit9linked\nUser orbit9user")
				if err := os.Symlink("sub/deep", filepath.Join(os.Getenv("HOME"), ".ssh", "link")); err != nil {
					t.Fatal(err)
				}
			}
			checkSSHValuesAbsent(t, tc.prose+" "+tc.config, "orbit9")
		})
	}
}

func TestIssue3695GeneratedSSHValues(t *testing.T) {
	withConfiguredIdentity(t, "", "")
	for i := range 48 {
		marker := fmt.Sprintf("lunar%03dx", i)
		var config, prose strings.Builder
		for j, field := range []string{
			"Host * !@alias @other", "HostName @server", "User @user", "HostKeyAlias @keyalias",
			"Match host !@host,*@domain originalhost @original user @match localuser @local",
			"Include ./@part/*.conf", "IdentityFile @key", "CertificateFile %d/@cert",
			"UserKnownHostsFile ${HOME}/@known ~/@backup", "ProxyJump @login:@relay,@hop",
			"ProxyCommand @binary -W @forward @destination", "LocalCommand @cmd @arg",
		} {
			key, value, _ := strings.Cut(field, " ")
			if (i+j)%2 == 0 {
				key = strings.ToUpper(key)
			}
			sep := []string{" ", " = ", "=", "\t"}[(i+j)%4]
			value = strings.NewReplacer("@", marker, ":", "@").Replace(value)
			fmt.Fprintf(&config, "%s%s%s\n", key, sep, value)
			fmt.Fprintln(&prose, value)
		}
		writeSSHFixture(t, "config", config.String())
		writeSSHFixture(t, marker+"part/site.conf", "Host "+marker+"child")
		checkSSHValuesAbsent(t, prose.String()+marker+"child", marker)
		if t.Failed() {
			t.Fatalf("generated case %d", i)
		}
	}
}
