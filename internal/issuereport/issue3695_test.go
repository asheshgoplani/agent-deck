package issuereport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIssue3695ReportSSHPrivacy(t *testing.T) {
	withConfiguredIdentity(t, "", `
Host BuildTower
 HostName "workstation7" # owner's workstation
 User = "maintainer7" # login
 ProxyJump hopuser@jumpserver:2222,relaynode
 ProxyCommand ssh -W %h:%p transitbox
 LocalForward 8080 database7:443
 RemoteForward 9000 reversebox:80
 IdentityFile "/opt/key store/keyfile7"
Match host matchbox,anotherbox originalhost initialbox user matchuser localuser localname
Include parts/*.conf
`)
	home, _ := os.UserHomeDir()
	parts := filepath.Join(home, ".ssh", "parts")
	if err := os.MkdirAll(parts, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parts, "extra.conf"), []byte("Include config\nHost nestedbox\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "outside.conf"), []byte("Host outsidebox\n"), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(home, "debug.log")
	if err := os.WriteFile(logPath, []byte(`{"level":"ERROR","component":"session","msg":"privatenote","path":"/opt/clientproject","error":"privateerror"}
time=2026-01-02T03:04:05Z level=WARN msg=privatemessage component=ui
unstructuredprivate
`), 0600); err != nil {
		t.Fatal(err)
	}
	prev := debugLogPath
	debugLogPath = func() (string, error) { return logPath, nil }
	t.Cleanup(func() { debugLogPath = prev })
	d := CollectDiagnostics("1.2.3", 3)
	r := Report{Kind: KindBug, Title: "buildtower stalled on workstation7 for maintainer7",
		WhatHappened: "hopuser jumpserver relaynode transitbox database7 reversebox",
		Expected:     "matchbox anotherbox initialbox matchuser localname nestedbox",
		Steps:        "outsidebox read /opt/key store/keyfile7 and ~/.ssh/parts/extra.conf"}
	is := Build(r, d)
	for _, private := range strings.Fields("buildtower workstation7 maintainer7 hopuser jumpserver relaynode transitbox database7 reversebox matchbox anotherbox initialbox matchuser localname nestedbox keyfile7 extra.conf privatenote privateerror clientproject privatemessage unstructuredprivate") {
		if strings.Contains(strings.ToLower(is.Text()), private) {
			t.Errorf("final report contains %q", private)
		}
	}
	for _, keep := range []string{"outsidebox", "stalled", "1.2.3", "level=ERROR component=session", "time=2026-01-02T03:04:05Z level=WARN component=ui"} {
		if !strings.Contains(is.Text(), keep) {
			t.Errorf("missing %q", keep)
		}
	}
	clean, err := SanitizeIssue(KindBug, is)
	if err != nil || clean.Text() != is.Text() {
		t.Errorf("preview did not round-trip: %v", err)
	}

	// An outside include must neither be read nor leave the preview relying
	// on a partial list of names. Check confinement separately from prose.
	writeSSHFixture(t, "config", "Include parts/*.conf ../outside.conf")
	resetIdentity()
	for _, name := range configuredIdentity().hosts {
		if name == "outsidebox" {
			t.Fatal("read an SSH include outside the root")
		}
	}
	if strings.Contains(Build(r, d).Text(), "outsidebox") {
		t.Fatal("kept uncertain text after an outside include")
	}
}

func TestIssue3695SSHConfigForms(t *testing.T) {
	const included = "LUNARHOST8 cometuser7 nebulaserver7"
	for _, tc := range []struct{ name, config, private string }{
		{"relative include", "Include parts/*.conf", included},
		{"dot relative include", "Include ./parts/*.conf", included},
		{"embedded dot include", "Include parts//./*.conf", included},
		{"home include", "Include ~/.ssh/parts/config.conf", included},
		{"relative identity filename", "IdentityFile pilotkey7", "pilotkey7"},
		{"other filenames", `CertificateFile pilotcert7
IdentityAgent pilotsock7
ControlPath pilotmux7
UserKnownHostsFile pilotknown7 backupknown7
RevokedHostKeys pilotrevoked7`, "pilotcert7 pilotsock7 pilotmux7 pilotknown7 backupknown7 pilotrevoked7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withConfiguredIdentity(t, "", tc.config)
			dir := filepath.Join(os.Getenv("HOME"), ".ssh")
			if err := os.MkdirAll(filepath.Join(dir, "parts"), 0o700); err != nil {
				t.Fatal(err)
			}
			for file, data := range map[string]string{
				"parts/config.conf": "Host LunarHost8\n User cometuser7\nInclude second.conf\n",
				"second.conf":       "Host nebulaserver7\nInclude ./config\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, kind := range []Kind{KindBug, KindIdea} {
				const keep = "reconnect stalled"
				r := Report{Kind: kind, Title: keep, WhatHappened: "could not connect to " + tc.private, Expected: "ready", Steps: "retry"}
				issue := Build(r, Diagnostics{Version: "1.2.3"})
				clean, err := SanitizeIssue(kind, issue)
				if err != nil || clean.Text() != issue.Text() {
					t.Errorf("%s preview round trip failed: %v", kind, err)
				}
				if !strings.Contains(issue.Text(), keep) {
					t.Errorf("%s lost ordinary prose", kind)
				}
				for _, word := range strings.Fields(tc.private) {
					if strings.Contains(strings.ToLower(issue.Text()), strings.ToLower(word)) {
						t.Errorf("%s retained %q", kind, word)
					}
				}
			}
		})
	}
}

func TestIssue3695LiteralFilenameBoundaries(t *testing.T) {
	withConfiguredIdentity(t, "", "IdentityFile pilotkey7\nIdentityFile none\nIdentityFile git\nIdentityAgent SSH_AUTH_SOCK\n")
	const input = "pilotkey7 and pilotkey70, none, git and SSH_AUTH_SOCK"
	const want = "<path> and pilotkey70, none, git and SSH_AUTH_SOCK"
	if got := Scrub(input, os.Getenv("HOME")); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
