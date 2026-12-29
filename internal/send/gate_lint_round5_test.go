package send

import "testing"

// Each shape here compiled, wrote into a pane, and passed the guard on the
// round-4 head (both round-5 reviews). One subtest per shape.
func TestPaneWriteGuard_Round5BypassShapes(t *testing.T) {
	const imports = `import (
	"os/exec"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var _ = strings.Fields
var _ *tmux.Session
`
	cases := []struct {
		name string
		decl string // package-level declarations
		body string
		want map[string]int
	}{
		{"alias after a ; appended to an argv", "",
			`args := []string{"set-option", "-t", n, "escape-time", "10"}
	args = append(args, ";", "send", n, "Enter")
	_ = exec.Command("tmux", args...).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"alias appended to an argv", "",
			`args := []string{"-L", "sock"}
	args = append(args, "send", "-t", n, "Enter")
	_ = exec.Command("tmux", args...).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"alias after an absolute tmux path", "",
			`_ = exec.Command("/usr/bin/tmux", "send", n, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"alias after a tmux binary variable", "",
			`tmuxBin := "tmux"
	_ = exec.Command(tmuxBin, "send", "-t", n, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"alias in a named const", `const verb = "send"`,
			`_ = exec.Command("tmux", verb, n, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"alias in a named var", `var verb = "pasteb"`,
			`_ = exec.Command("tmux", verb, n).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux pasteb": 1}},
		{"alias with no flag inside if-shell", "",
			`_ = exec.Command("tmux", "if", "true", "send y Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"alias with no flag inside set-hook", "",
			`_ = exec.Command("tmux", "set-hook", "-t", n, "pane-focus-in", "send y Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"send-prefix", "",
			`_ = exec.Command("tmux", "send-prefix", "-t", n).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-prefix": 1}},
		{"TrimPrefix", "",
			`_ = exec.Command("tmux", strings.TrimPrefix("xsend-keys", "x"), "-t", n, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-keys": 1}},
		{"not flagged: other commands and ordinary words", `const verb = "display"`,
			`_ = exec.Command("tmux", verb, "-p", "x").Run()
	_ = exec.Command("tmux", "if", "true", "display ok").Run()
	_ = exec.Command("agent-deck", "session", "send", n, "hello").Run()
	args := []string{"session"}
	args = append(args, "send", n)
	_ = exec.Command("git", "log", "--format=%s;%b").Run()
	_ = strings.TrimPrefix("xdisplay", "x")`,
			map[string]int{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\n\n" + imports + "\n" + tc.decl + "\n\nfunc bypass(n string) {\n\t" + tc.body + "\n}\n"
			got := scanInline(t, src)
			for k, n := range tc.want {
				if got[k] != n {
					t.Errorf("%s: guard saw %d use(s), want %d (all: %v)", k, got[k], n, got)
				}
			}
			for k, n := range got {
				if _, ok := tc.want[k]; !ok {
					t.Errorf("%s: %d unexpected use(s) (all: %v)", k, n, got)
				}
			}
		})
	}
}
