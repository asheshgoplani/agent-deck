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
Include parts/*.conf ../outside.conf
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
}
