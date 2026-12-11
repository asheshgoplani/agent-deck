package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTmuxQuote_NeverEmitsRawControlBytes checks that a quoted argument holds
// no raw C0 control byte or DEL. The key sender writes one command per line
// to a tmux control-mode client, which ends a command at LF; a raw LF in the
// quoted text would end the line early.
func TestTmuxQuote_NeverEmitsRawControlBytes(t *testing.T) {
	for c := 1; c < 0x100; c++ {
		in := "a" + string([]byte{byte(c)}) + "b"
		got := tmuxQuote(in)
		for i := 0; i < len(got); i++ {
			if got[i] < 0x20 || got[i] == 0x7f || got[i] == 0xff {
				t.Errorf("tmuxQuote(%q) = %q: raw byte 0x%02x at %d", in, got, got[i], i)
				break
			}
		}
	}
}

// TestTmuxQuote_EncodesControlBytes pins the exact encoding.
func TestTmuxQuote_EncodesControlBytes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a\nb", `'a'"\n"'b'`},
		{"\r", `''"\r"''`},
		{"\t", `''"\t"''`},
		{"x\x1by", `'x'"\e"'y'`},
		{"\x01", `''"\001"''`},
		{"\x7f", `''"\177"''`},
		{"\xff", `''"\377"''`},
		{"it's\n", `'it'"'"'s'"\n"''`},
	}
	for _, tc := range cases {
		if got := tmuxQuote(tc.in); got != tc.want {
			t.Errorf("tmuxQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// startRawCatPane starts an isolated tmux server whose pane copies its raw
// input bytes into a file, and returns the socket, the target and the file.
func startRawCatPane(t *testing.T) (socket, target, out string) {
	t.Helper()
	socket, target = makeIsolatedSocket(t)
	dir := t.TempDir()
	out = filepath.Join(dir, "out")
	ready := filepath.Join(dir, "ready")
	script := fmt.Sprintf("stty raw -echo; : > %q; touch %q; exec cat > %q", out, ready, out)
	if b, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-x", "200", "-y", "50", "-s", target, "bash", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("create tmux session: %v: %s", err, b)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pane never became ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return socket, target, out
}

// makeIsolatedSocket is makeIsolatedServer without the session: the caller
// starts the session with its own command.
func makeIsolatedSocket(t *testing.T) (socket, target string) {
	t.Helper()
	socket, target = makeIsolatedServer(t)
	if b, err := exec.Command("tmux", "-L", socket, "rename-session", "-t", target, target+"-idle").CombinedOutput(); err != nil {
		t.Fatalf("rename idle session: %v: %s", err, b)
	}
	return socket, target
}

// TestKeySender_LineBreakInTextDoesNotRunTmuxCommand sends text whose line
// break (or other control byte) is followed by a tmux command, one fresh
// pane per variant. The text must be typed into the pane, never parsed as a
// second command.
func TestKeySender_LineBreakInTextDoesNotRunTmuxCommand(t *testing.T) {
	requireTmux(t)
	cases := []struct {
		name, sep string
		named     bool
	}{
		{name: "lf", sep: "\n"},
		{name: "crlf", sep: "\r\n"},
		{name: "cr", sep: "\r"},
		{name: "lf-after-quote", sep: "'\n"},
		{name: "lf-after-dquote", sep: "\"\n"},
		{name: "lf-after-backslash", sep: "\\\n"},
		{name: "lf-after-semicolon", sep: ";\n"},
		{name: "esc-lf", sep: "\x1b\n"},
		{name: "byte-ff", sep: "\xff ; "},
		{name: "named-key-ff", sep: "\xff ; ", named: true},
		{name: "vt", sep: "\x0b"},
		{name: "ff", sep: "\x0c"},
		{name: "named-key-lf", sep: "\n", named: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			socket, target, out := startRawCatPane(t)
			sender, err := OpenKeySender(socket, target)
			if err != nil {
				t.Fatalf("OpenKeySender: %v", err)
			}
			defer sender.Close()
			marker := filepath.Join(t.TempDir(), "ran")
			payload := tc.sep + `run-shell "touch ` + marker + `" #`
			if tc.named {
				_ = sender.SendNamedKey("Up" + payload)
			} else if err := sender.SendKeys("x" + payload); err != nil {
				t.Errorf("SendKeys: %v", err)
			}
			// Text typed afterwards is a barrier: the control client runs
			// its lines in order, so once the pane has it every earlier
			// line was parsed.
			_ = sender.SendKeys("BARRIER")
			deadline := time.Now().Add(3 * time.Second)
			for {
				if b, _ := os.ReadFile(out); strings.Contains(string(b), "BARRIER") {
					break
				}
				if time.Now().After(deadline) {
					t.Error("barrier text never reached the pane: the client stopped typing")
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			// run-shell starts its job asynchronously; give it time to land.
			time.Sleep(300 * time.Millisecond)
			if _, err := os.Stat(marker); err == nil {
				t.Error("text after the control byte ran as a tmux command")
			}
		})
	}
}

// TestKeySender_RunShellAfterNewlineIsTyped is the single-variant form:
// "x", LF, then a run-shell line. The marker file must never appear.
func TestKeySender_RunShellAfterNewlineIsTyped(t *testing.T) {
	requireTmux(t)
	socket, target, out := startRawCatPane(t)
	sender, err := OpenKeySender(socket, target)
	if err != nil {
		t.Fatalf("OpenKeySender: %v", err)
	}
	defer sender.Close()
	marker := filepath.Join(t.TempDir(), "ran")
	text := "x\nrun-shell \"touch " + marker + "\" #"
	if err := sender.SendKeys(text); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the line after the newline ran as a tmux command")
		}
		if b, _ := os.ReadFile(out); string(b) == text {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the line after the newline ran as a tmux command")
	}
	if b, _ := os.ReadFile(out); string(b) != text {
		t.Fatalf("pane received %q, want %q", b, text)
	}
}

// TestKeySender_MultiLinePasteTypesEveryByte checks that a multi-line paste
// with control bytes reaches the pane byte for byte, so escaping does not
// change what the user typed.
func TestKeySender_MultiLinePasteTypesEveryByte(t *testing.T) {
	requireTmux(t)
	socket, target, out := startRawCatPane(t)
	sender, err := OpenKeySender(socket, target)
	if err != nil {
		t.Fatalf("OpenKeySender: %v", err)
	}
	defer sender.Close()

	want := "first line\nsecond 'quoted' \"line\"\n\tindented $HOME ~ #{pane_id} \\ ;\nCR\rTAB\tDEL\x7fFF\xffend é ✓ \\012\x01\n"
	if err := sender.SendKeys(want); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	var got []byte
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ = os.ReadFile(out)
		if string(got) == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("pane received %q, want %q", got, want)
}

// TestKeySender_RefusesNUL: a NUL cannot be a tmux argument byte.
func TestKeySender_RefusesNUL(t *testing.T) {
	requireTmux(t)
	socket, target := makeIsolatedServer(t)
	sender, err := OpenKeySender(socket, target)
	if err != nil {
		t.Fatalf("OpenKeySender: %v", err)
	}
	defer sender.Close()
	if err := sender.SendKeys("a\x00b"); err == nil {
		t.Fatal("SendKeys with NUL: want an error, got nil")
	}
	if !strings.Contains(tmuxQuote("a\x00b"), "ab") {
		t.Fatalf("tmuxQuote should drop NUL, got %q", tmuxQuote("a\x00b"))
	}
}

// TestKeySender_NamedKeyThatLooksLikeAFlagIsAKey checks that a key name is
// never read as a send-keys option: "-R" must reach the pane as text, not
// reset the terminal.
func TestKeySender_NamedKeyThatLooksLikeAFlagIsAKey(t *testing.T) {
	requireTmux(t)
	socket, target, out := startRawCatPane(t)
	sender, err := OpenKeySender(socket, target)
	if err != nil {
		t.Fatalf("OpenKeySender: %v", err)
	}
	defer sender.Close()
	if err := sender.SendNamedKey("-R"); err != nil {
		t.Fatalf("SendNamedKey: %v", err)
	}
	if err := sender.SendKeys("|"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	var got []byte
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _ = os.ReadFile(out)
		if strings.Contains(string(got), "|") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if string(got) != "-R|" {
		t.Fatalf("pane received %q, want %q", got, "-R|")
	}
}
