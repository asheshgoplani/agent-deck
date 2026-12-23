package send

import (
	"os"
	"path/filepath"
	"testing"
)

// Each shape here compiled and passed the guard on the round-3 head (both
// round-4 reviews): tmux command prefixes, a command word built by
// concatenation, Sprintf or ReplaceAll, an argv split from a literal that
// starts with a global flag, reflection, a write chained after ";" in one
// tmux call or shell line, and pipe-pane -I. One subtest per shape.
func TestPaneWriteGuard_Round4BypassShapes(t *testing.T) {
	const imports = `import (
	"fmt"
	"os/exec"
	"reflect"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

var _ = fmt.Sprintf
var _ = strings.Fields
var _ = reflect.ValueOf
`
	cases := []struct {
		name string
		body string
		want map[string]int
	}{
		{"prefix send-k", `_ = exec.Command("tmux", "send-k", "-t", s.Name, "y", "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-k": 1}},
		{"prefix paste-buf", `_ = exec.Command("tmux", "paste-buf", "-t", s.Name).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux paste-buf": 1}},
		{"prefix set-buf and load-b", `_ = exec.Command("tmux", "set-buf", "y").Run()
	_ = exec.Command("tmux", "-L", "sock", "load-b", "-").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux set-buf": 1, "x/bypass.go:bypass:tmux load-b": 1}},
		{"prefix without a dash after tmux", `_ = exec.Command("tmux", "pa", "-t", s.Name).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux pa": 1}},
		{"prefix in a shell line", `_ = exec.Command("sh", "-c", "tmux send-k -t x y Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:shell tmux write": 1}},
		{"concatenation", `_ = exec.Command("tmux", "send"+"-keys", "-t", s.Name, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-keys": 1}},
		{"Sprintf", `_ = exec.Command("tmux", fmt.Sprintf("%s-keys", "send"), "-t", s.Name, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-keys": 1}},
		{"ReplaceAll", `_ = exec.Command("tmux", strings.ReplaceAll("send_keys", "_", "-"), "-t", s.Name, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-keys": 1}},
		{"Fields literal led by a global flag", `_ = exec.Command("tmux", strings.Fields("-L sock send-keys -t x y Enter")...).Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send-keys": 1}},
		{"reflection", `reflect.ValueOf(s).MethodByName("Send" + "Enter").Call(nil)`,
			map[string]int{"x/bypass.go:bypass:reflect MethodByName": 1}},
		{"alias after ; in one tmux call", `_ = exec.Command("tmux", "display", "-p", "x", ";", "send", s.Name, "Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux send": 1}},
		{"write after ; in a shell line", `_ = exec.Command("sh", "-c", "tmux display-message ok ';' send-keys -t "+s.Name+" y Enter").Run()`,
			map[string]int{"x/bypass.go:bypass:shell tmux write": 1}},
		{"pipe-pane -I", `_ = exec.Command("tmux", "pipe-pane", "-I", "-t", s.Name, "printf 'y\\n'").Run()`,
			map[string]int{"x/bypass.go:bypass:tmux pipe-pane": 1}},
		{"not flagged: pipe-pane -o, other prefixes, ordinary words", `_ = exec.Command("tmux", "pipe-pane", "-o", "-t", s.Name, "cat >> log").Run()
	_ = exec.Command("tmux", "display", "-p", "#{pane_id}").Run()
	_ = exec.Command("tmux", "set", "-g", "mouse", "on").Run()
	_ = exec.Command("paste", "-d", ",", "a", "b").Run()
	_ = []string{"load", "save"}
	_ = "send" + " a message"
	_ = fmt.Sprintf("%s sent", "message")`,
			map[string]int{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package p\n\n" + imports + "\nfunc bypass(s *tmux.Session) {\n\t" + tc.body + "\n}\n"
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

// Claude round-4 finding 4f: a production package whose path merely
// contains "testdata" was skipped. Only a directory named testdata is.
func TestPaneWriteGuard_Round4TestdataLikeDirIsScanned(t *testing.T) {
	root := t.TempDir()
	src := "package x\n\nimport \"github.com/asheshgoplani/agent-deck/internal/tmux\"\n\nfunc x(s *tmux.Session) error { return s.SendKeysAndEnter(\"y\") }\n"
	for _, dir := range []string{"internal/r4testdatax", "cmd/mytestdata_tool", "internal/pkg/testdata"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "x.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	found, _ := scanTree(t, root)
	for _, key := range []string{"internal/r4testdatax/x.go:x:SendKeysAndEnter", "cmd/mytestdata_tool/x.go:x:SendKeysAndEnter"} {
		if found[key] != 1 {
			t.Errorf("%s: guard saw %d use(s), want 1 (all: %v)", key, found[key], found)
		}
	}
	if found["internal/pkg/testdata/x.go:x:SendKeysAndEnter"] != 0 {
		t.Errorf("a file under a directory named testdata was scanned (all: %v)", found)
	}
}
