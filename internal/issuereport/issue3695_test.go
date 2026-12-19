package issuereport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIssue3695ReportLogPrivacy(t *testing.T) {
	withConfiguredIdentity(t, "", "")
	home, _ := os.UserHomeDir()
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
	r := Report{Kind: KindBug, Title: "reconnect stalled", Steps: "read ~/.ssh/parts/extra.conf"}
	is := Build(r, d)
	for _, private := range strings.Fields("extra.conf privatenote privateerror clientproject privatemessage unstructuredprivate") {
		if strings.Contains(strings.ToLower(is.Text()), private) {
			t.Errorf("final report contains %q", private)
		}
	}
	for _, keep := range []string{"stalled", "1.2.3", "level=ERROR component=session", "time=2026-01-02T03:04:05Z level=WARN component=ui"} {
		if !strings.Contains(is.Text(), keep) {
			t.Errorf("missing %q", keep)
		}
	}
	clean, err := SanitizeIssue(KindBug, is)
	if err != nil || clean.Text() != is.Text() {
		t.Errorf("preview did not round-trip: %v", err)
	}
}
