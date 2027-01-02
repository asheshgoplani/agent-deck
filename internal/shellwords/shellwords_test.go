package shellwords

import (
	"reflect"
	"testing"
)

func TestSplitSimple(t *testing.T) {
	if got, ok := SplitSimple(`a --model opus[1m] --model=sonnet[1m]`); !ok || !reflect.DeepEqual(got, []string{"a", "--model", "opus[1m]", "--model=sonnet[1m]"}) {
		t.Fatalf("model arguments: %q, %t", got, ok)
	}
	for _, command := range []string{"a --model opus[abc]", "a config[1m].json"} {
		if _, ok := SplitSimple(command); ok {
			t.Errorf("accepted glob in %q", command)
		}
	}
	for _, command := range []string{"a&b", "a;b", "a\nb", "a # comment", "a|b", "a>log", "a `b`", `a "$(b)"`, `a ~/x`, `a "$HOME/x"`, `a ${VAR}`, `a *.json`, `a {1,2}`} {
		if _, ok := SplitSimple(command); ok {
			t.Errorf("accepted shell syntax in %q", command)
		}
	}
	got, ok := SplitSimple(`a '$(b)' "a && b" \> '$HOME' "\$HOME" "~/x" \*`)
	if !ok || !reflect.DeepEqual(got, []string{"a", "$(b)", "a && b", ">", "$HOME", "$HOME", "~/x", "*"}) {
		t.Fatalf("quoted or escaped literals: %q, %t", got, ok)
	}
}

func TestSplit(t *testing.T) {
	tests := []struct {
		command string
		want    []string
		ok      bool
	}{
		{`"/opt/AI Tools/pi" --profile dev`, []string{"/opt/AI Tools/pi", "--profile", "dev"}, true},
		{`'/opt/AI Tools/pi'`, []string{"/opt/AI Tools/pi"}, true},
		{`/opt/AI\ Tools/pi`, []string{"/opt/AI Tools/pi"}, true},
		{`env PROFILE='team dev' /opt/AI\ Tools/pi`, []string{"env", "PROFILE=team dev", "/opt/AI Tools/pi"}, true},
		{`"" pi`, []string{"", "pi"}, true},
		{`"unterminated`, nil, false},
		{`trailing\`, nil, false},
		// Inside double quotes a backslash escapes only $ ` " \ and newline (POSIX).
		{`"a\b"`, []string{`a\b`}, true},
		{`sh -c "sed 's/\./x/'"`, []string{"sh", "-c", `sed 's/\./x/'`}, true},
		{`"C:\Users\me"`, []string{`C:\Users\me`}, true},
		{`"a\$b"`, []string{"a$b"}, true},
		{"\"a\\`b\"", []string{"a`b"}, true},
		{`"a\"b"`, []string{`a"b`}, true},
		{`"a\\b"`, []string{`a\b`}, true},
		{"\"a\\\nb\"", []string{"ab"}, true},
		{`"a\`, nil, false},
	}
	for _, tt := range tests {
		got, ok := Split(tt.command)
		if ok != tt.ok || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Split(%q) = (%q, %v), want (%q, %v)", tt.command, got, ok, tt.want, tt.ok)
		}
	}
}

func TestCommands(t *testing.T) {
	tests := []struct {
		command string
		want    []string
		ok      bool
	}{
		{`cd -- /src && unset CLAUDE_JOB_DIR && pi --continue`, []string{"cd -- /src", "unset CLAUDE_JOB_DIR", "pi --continue"}, true},
		{`a; b || c | d`, []string{"a", "b", "c", "d"}, true},
		{"a\nb", []string{"a", "b"}, true},
		{`export X='1;2' && echo "a && b"`, []string{`export X='1;2'`, `echo "a && b"`}, true},
		{`printf '%s\n' "$code" > /x`, []string{`printf '%s\n' "$code" > /x`}, true},
		{`echo a\;b; c`, []string{`echo a\;b`, "c"}, true},
		{"printf 'one' # it's a comment\nagy --prompt-interactive 'two'", []string{"printf 'one'", "agy --prompt-interactive 'two'"}, true},
		{`echo 'a # b' # comment with ; && and a ' quote
x`, []string{`echo 'a # b'`, "x"}, true},
		{`a#b ; c`, []string{`a#b`, "c"}, true},
		{"echo a\u00a0#b; exec claude", []string{"echo a\u00a0#b", "exec claude"}, true},
		{`echo a\ #b; exec agy`, []string{`echo a\ #b`, "exec agy"}, true},
		{`echo 'a'#b; exec claude`, []string{`echo 'a'#b`, "exec claude"}, true},
		{`echo "a"#b; exec claude`, []string{`echo "a"#b`, "exec claude"}, true},
		{`echo \a#b; exec claude`, []string{`echo \a#b`, "exec claude"}, true},
		{`echo \ #b; exec claude`, []string{`echo \ #b`, "exec claude"}, true},
		{"echo \\\n#b", []string{"echo"}, true},
		{"echo a\\\n#b", []string{"echo a\\\n#b"}, true},
		{"agy \xff", []string{"agy \xff"}, true},
		{"source ./env.sh # exec agy\n exec agy", []string{"source ./env.sh", "exec agy"}, true},
		{`a;# note with an apostrophe
b`, []string{"a", "b"}, true},
		{`"unterminated && x`, nil, false},
		{``, nil, true},
	}
	for _, tt := range tests {
		got, ok := Commands(tt.command)
		if ok != tt.ok || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Commands(%q) = (%q, %v), want (%q, %v)", tt.command, got, ok, tt.want, tt.ok)
		}
	}
}

func TestExecutableBase(t *testing.T) {
	words, ok := Split(`env PROFILE='team dev' sudo "/opt/AI Tools/pi" --profile dev`)
	if !ok {
		t.Fatal("Split rejected valid command")
	}
	if got := ExecutableBase(words); got != "pi" {
		t.Fatalf("ExecutableBase() = %q, want pi", got)
	}
}

// exec, env and command run the program that follows them, so neither they nor
// their options are the executable.
func TestExecutableBaseSkipsLaunchPrefixes(t *testing.T) {
	tests := []struct {
		command string
		want    string
	}{
		{`exec env -u TELEGRAM_STATE_DIR claude --session-id 1`, "claude"},
		{`exec -a agent codex --yolo`, "codex"},
		{`env -i -u FOO PATH=/bin codex`, "codex"},
		{`env -iu FOO codex`, "codex"},
		{`env --unset=FOO --ignore-environment pi`, "pi"},
		{`env --unset FOO pi`, "pi"},
		{`env - PATH=/bin pi`, "pi"},
		{`env -- codex`, "codex"},
		{`env -C /src codex`, "codex"},
		{`env -c /src codex`, "codex"},
		{`env -iC /src codex`, "codex"},
		{`env -s 'FOO=1' codex`, "codex"},
		{`command -p pi --continue`, "pi"},
		{`nice codex`, "codex"},
		{`nice -n 10 codex`, "codex"},
		{`nice -10 codex`, "codex"},
		{`nice --adjustment=5 pi`, "pi"},
		{`nice --adjustment 5 pi`, "pi"},
		{`env -u FOO nice -n 5 codex`, "codex"},
		{`env -C/etc codex`, "codex"},
		{`env -iC/Users/alice/projects claude`, "claude"},
		{`env -uAWS_KEYS codex`, "codex"},
		{`env -iuFOO_u pi`, "pi"},
		{`exec -amya codex`, "codex"},
		{`nice -n10 codex`, "codex"},
		{`exec`, ""},
		{`env -u`, ""},
		{`nice -n`, ""},
	}
	for _, tt := range tests {
		words, ok := Split(tt.command)
		if !ok {
			t.Fatalf("Split(%q) rejected a valid command", tt.command)
		}
		if got := ExecutableBase(words); got != tt.want {
			t.Errorf("ExecutableBase(%q) = %q, want %q", tt.command, got, tt.want)
		}
	}
}

func TestCommandWords(t *testing.T) {
	words, ok := Split(`FOO=1 exec env -u BAR bash -c 'pi --continue'`)
	if !ok {
		t.Fatal("Split rejected valid command")
	}
	got := CommandWords(words)
	if len(got) != 3 || got[0] != "bash" || got[1] != "-c" || got[2] != "pi --continue" {
		t.Fatalf("CommandWords() = %q, want [bash -c pi --continue]", got)
	}

	attached := CommandWords([]string{"env", "-C/etc", "codex", "--yolo"})
	if len(attached) != 2 || attached[0] != "codex" || attached[1] != "--yolo" {
		t.Fatalf("CommandWords(attached) = %q, want [codex --yolo]", attached)
	}
}
