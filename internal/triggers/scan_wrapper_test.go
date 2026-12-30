package triggers

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestScanWrapperVisibility(t *testing.T) {
	d := t.TempDir()
	wrap := filepath.Join(d, "with-env.sh")
	writeFile(t, wrap, "#!/bin/sh\nexec \"$@\"\n")
	body := filepath.Join(d, "poll.sh")
	writeFile(t, body, "#!/bin/sh\nagent-deck session send --timeout 30s ops hi\n")
	one := func(kind, name string, args []string, text, want string) {
		dir := t.TempDir()
		var dirs ScanDirs
		if kind == "launchd" {
			var b strings.Builder
			for _, a := range args {
				b.WriteString("<string>" + strings.NewReplacer("&", "&amp;", "<", "&lt;").Replace(a) + "</string>")
			}
			writeFile(t, filepath.Join(dir, "x.plist"), "<plist><dict><key>Label</key><string>x</string><key>ProgramArguments</key><array>"+b.String()+"</array></dict></plist>")
			dirs.LaunchAgents = dir
		} else {
			writeFile(t, filepath.Join(dir, "x.service"), "[Service]\nExecStart="+text+"\n")
			dirs.SystemdUser = dir
		}
		f := Scan(dirs)
		if len(f) != 1 || f[0].Verb != "send" || f[0].Target != "ops" || f[0].TargetProfile != want {
			t.Errorf("%s %s: got %+v, want ops profile %q", kind, name, f, want)
		}
	}
	ad := []string{"/usr/local/bin/agent-deck", "-p", "work", "session", "send", "ops", "hi"}
	w := func(p ...string) []string { return append(append([]string{}, p...), ad...) }
	L := func(n string, a []string) { one("launchd", n, a, "", "work") }
	S := func(n, s string) { one("systemd", n, nil, s, "") }
	L("plain", ad)
	L("wrapper script exec $@", w(wrap))
	L("bash wrapper script", w("/bin/bash", wrap))
	L("op run --", w("/opt/homebrew/bin/op", "run", "--"))
	L("mise exec --", w("/opt/homebrew/bin/mise", "exec", "--"))
	L("chronic", w("/opt/homebrew/bin/chronic"))
	L("doppler run --", w("/opt/homebrew/bin/doppler", "run", "--"))
	L("ionice/setsid", w("/usr/bin/setsid"))
	const command = "/usr/bin/agent-deck session send --timeout 30s ops hi"
	S("nice", "/usr/bin/nice -n 5 "+command)
	S("timeout", "/usr/bin/timeout 60 "+command)
	S("shell", "/bin/sh -c '"+command+"'")
	one("launchd", "shell", []string{"zsh", "-lc", command}, "", "")
	one("launchd", "script", []string{body}, "", "")
}
