package tmux

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestShellQuoteArgv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		argv []string
		want string
	}{
		{[]string{"agent-deck", "session", "attach", "x-1"}, `'agent-deck' 'session' 'attach' 'x-1'`},
		{[]string{"/opt/my dir/agent-deck", "-p", "it's"}, `'/opt/my dir/agent-deck' '-p' 'it'\''s'`},
		{[]string{"$(rm -rf /)", "`x`;y", ""}, `'$(rm -rf /)' '` + "`x`;y" + `' ''`},
	}
	for _, tc := range tests {
		if got := ShellQuoteArgv(tc.argv); got != tc.want {
			t.Errorf("ShellQuoteArgv(%q) = %s, want %s", tc.argv, got, tc.want)
		}
	}
}

// The quoted line must come back as the same argv through a real POSIX shell.
func TestShellQuoteArgv_RoundTripsThroughSh(t *testing.T) {
	t.Parallel()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	argv := []string{"a b", "it's", "$HOME", "`id`", "x;y", ""}
	out, err := exec.Command(sh, "-c", "printf '%s\\n' "+ShellQuoteArgv(argv)).Output()
	if err != nil {
		t.Fatalf("sh: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if strings.Join(got, "|") != strings.Join(argv, "|") {
		t.Fatalf("round trip = %q, want %q", got, argv)
	}
}

func TestPickViewer(t *testing.T) {
	t.Parallel()
	v := func(name, user string, at int64) Viewer {
		return Viewer{Name: name, TTY: name, User: user, Activity: time.Unix(at, 0)}
	}
	tests := []struct {
		name    string
		viewers []Viewer
		user    string
		want    string
		ok      bool
	}{
		{"empty", nil, "alice", "", false},
		{"most recent of the user", []Viewer{v("a", "alice", 1), v("b", "alice", 3), v("c", "alice", 2)}, "alice", "b", true},
		{"other user never picked", []Viewer{v("a", "bob", 9), v("b", "alice", 1)}, "alice", "b", true},
		{"unknown user never picked", []Viewer{v("a", "", 9), v("b", "alice", 1)}, "alice", "b", true},
		{"only others", []Viewer{v("a", "bob", 9), v("b", "", 8)}, "alice", "", false},
		{"empty caller user picks nothing", []Viewer{v("a", "", 9)}, "", "", false},
		{"tie goes to the lower name", []Viewer{v("b", "alice", 5), v("a", "alice", 5)}, "alice", "a", true},
		{"tie is order independent", []Viewer{v("a", "alice", 5), v("b", "alice", 5)}, "alice", "a", true},
	}
	for _, tc := range tests {
		got, ok := PickViewer(tc.viewers, tc.user)
		if ok != tc.ok || got.Name != tc.want {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, got.Name, ok, tc.want, tc.ok)
		}
	}
}

func TestParseViewers_PIDColumn(t *testing.T) {
	t.Parallel()
	out := strings.Join([]string{
		"s\t/dev/pts/1\t/dev/pts/1\t80x24\t100\talice\t0\t4242",
		"s\t/dev/pts/2\t/dev/pts/2\t80x24\t50\talice\t0\tnot-a-pid",
		"s\t/dev/pts/3\t/dev/pts/3\t80x24\t10\talice\t0",
	}, "\n")
	got := parseViewers(out, nil)["s"]
	if len(got) != 3 {
		t.Fatalf("parsed %d viewers, want 3", len(got))
	}
	for i, want := range []int{4242, 0, 0} {
		if got[i].PID != want {
			t.Errorf("%s PID = %d, want %d", got[i].Name, got[i].PID, want)
		}
	}
}

func TestViewerSwitchArgsValidated(t *testing.T) {
	t.Parallel()
	if err := SwitchClient("x", "", "t"); err == nil {
		t.Error("SwitchClient without a client must fail before running tmux")
	}
	if err := SwitchClient("x", "/dev/pts/1", ""); err == nil {
		t.Error("SwitchClient without a target must fail before running tmux")
	}
	if err := ReplaceClient("x", "", []string{"a"}); err == nil {
		t.Error("ReplaceClient without a client must fail before running tmux")
	}
	if err := ReplaceClient("x", "/dev/pts/1", nil); err == nil {
		t.Error("ReplaceClient without a command must fail before running tmux")
	}
}
