package triggers

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Scan caps: the scan runs on demand and from `triggers` at most once a day,
// never from a render path.
const (
	MaxScanFiles  = 500
	MaxScriptSize = 256 << 10
)

// Found is one unit the scan found that calls agent-deck.
type Found struct {
	Kind          string // launchd | systemd
	Unit          string // launchd label or systemd unit name without suffix
	ConfigPath    string
	Verb          string // send | start | restart | launch | ""
	Target        string // as written; "" when the scan could not read it
	TargetBy      string // title | id
	TargetProfile string
	Schedule      string
	// Source is the --source the unit passes ("" when none or unreadable). A
	// named kind (heartbeat:ops) becomes the row's id, so the scanned unit
	// and the sends it tags are one row.
	Source string
}

// ID uses a named source unless it names a scheduler. Scheduler keys
// always identify the actual unit, even if --source names another unit.
func (f Found) ID() string {
	if src := f.namedSource(); src != nil {
		return src.ID()
	}
	return f.Kind + ":" + f.Unit
}

// TriggerKind is the kind shown for the row.
func (f Found) TriggerKind() string {
	if src := f.namedSource(); src != nil {
		return src.Kind
	}
	return f.Kind
}

// Name is the row's display name.
func (f Found) Name() string {
	if src := f.namedSource(); src != nil {
		return src.Name
	}
	return f.Unit
}

func (f Found) namedSource() *Source {
	if f.Source == "" {
		return nil
	}
	src := ParseExplicit(f.Source)
	if src.Kind == "job" || src.Name == "" || src.Kind == KindLaunchd || src.Kind == KindSystemd {
		return nil
	}
	return &src
}

// ScanDirs are the places a scan looks; tests point them at fixtures.
type ScanDirs struct {
	LaunchAgents string // ~/Library/LaunchAgents
	SystemdUser  string // ~/.config/systemd/user
}

// DefaultScanDirs returns the per-user unit directories under home.
func DefaultScanDirs(home string) ScanDirs {
	return ScanDirs{
		LaunchAgents: filepath.Join(home, "Library", "LaunchAgents"),
		SystemdUser:  filepath.Join(home, ".config", "systemd", "user"),
	}
}

// Scan reads both unit directories and returns every unit whose command, or
// the script it runs (followed one level, size-capped), mentions agent-deck.
func Scan(dirs ScanDirs) []Found {
	found, _ := ScanWithStatus(dirs)
	return found
}

// ScanWithStatus reports real read errors (Failed) and unparseable/unreadable
// probes (Probes) separately from verified discoveries. Normal files such as
// masked units (/dev/null), dangling links, deleted scripts, and binary plists
// of unrelated apps never keep a scan incomplete.
func ScanWithStatus(dirs ScanDirs) ([]Found, statedb.TriggerScanStatus) {
	budget := MaxScanFiles
	s := sourceScan{status: statedb.TriggerScanStatus{
		Failed: make(map[string]bool), Probes: make(map[string]bool),
	}}
	out := s.scanLaunchd(dirs.LaunchAgents, &budget)
	out = append(out, s.scanSystemd(dirs.SystemdUser, &budget)...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID() < out[j].ID() })
	return out, s.status
}

type sourceScan struct {
	status      statedb.TriggerScanStatus
	complete    bool
	probeFailed bool
}

func (s *sourceScan) listDir(dir string, budget *int, suffixes ...string) []string {
	entries, err := os.ReadDir(dir)
	s.complete = err == nil || os.IsNotExist(err)
	if !s.complete {
		s.status.Failed[dir] = true
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		for _, suf := range suffixes {
			if strings.HasSuffix(name, suf) {
				if *budget <= 0 {
					path := filepath.Join(dir, name)
					if suf == ".timer" || suf == ".path" {
						path = strings.TrimSuffix(path, suf) + ".service"
					}
					s.status.Failed[path] = true
					break
				}
				*budget--
				out = append(out, filepath.Join(dir, name))
				break
			}
		}
	}
	return out
}

// readUnitFile reads a unit or plist file. Missing files (dangling links),
// masked units (/dev/null), and FIFOs are skipped cleanly without marking the
// scan incomplete; real I/O or permission errors, directories in place of a
// unit file, and files over MaxScriptSize mark the unit incomplete.
func (s *sourceScan) readUnitFile(path string) (string, bool) {
	st, err := os.Stat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			s.complete = false
		}
		return "", false
	}
	if !st.Mode().IsRegular() {
		if st.IsDir() {
			s.complete = false
		}
		return "", false
	}
	if st.Size() > MaxScriptSize {
		s.complete = false
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			s.complete = false
		}
		return "", false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > MaxScriptSize {
		s.complete = false
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxScriptSize+1))
	if err != nil || len(b) > MaxScriptSize {
		s.complete = false
		return "", false
	}
	return string(b), true
}

// readTruncated reads up to MaxScriptSize bytes of a regular file (matching
// 45fc169a's truncated read for large scripts and schedule files).
func readTruncated(path string) (string, bool, error) {
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if !st.Mode().IsRegular() {
		return "", false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", false, err
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxScriptSize))
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

// --- what the command does ---

var (
	// agent-deck as a command word (bare or at the end of a path), not as
	// part of a path (~/.agent-deck/...) or a name (agent-deck-autoupdate).
	agentDeckCall = regexp.MustCompile(`(?m)(?:^|[\s;&|("'/=])agent-deck(?:$|[\s"';|&)])`)
	// agent-deck [-p P] session send|start|restart <target> / launch
	verbPattern = regexp.MustCompile(`agent-deck(?:"|')?((?:\s+(?:-p|--profile)(?:\s+|=)(?:"[^"]*"|'[^']*'|\S+))*)\s+(?:session\s+(send|start|restart)|(launch))\b((?:\s+-{1,2}[A-Za-z-]+(?:=\S+)?)*)\s+("[^"]*"|'[^']*'|\S+)`)
	sourceArg   = regexp.MustCompile(`--source(?:\s+|=)("[^"]*"|'[^']*'|\S+)`)
	assignment  = regexp.MustCompile(`(?m)^\s*(?:export\s+|readonly\s+|local\s+)?([A-Za-z_][A-Za-z0-9_]*)=("[^"\n]*"|'[^'\n]*'|[^\s;#]+)`)
	varRef      = regexp.MustCompile(`^\$\{?([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}?$`)
	sessionIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9]{6,}$|^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// describe fills verb, target and profile from a command line plus the
// script it runs. A target held in a shell variable is resolved from a plain
// assignment in the same script (VAR=x, VAR=${VAR:-x}); otherwise it stays
// unknown rather than guessed.
func (s *sourceScan) describe(f *Found, command string) bool {
	if f.Kind == KindSystemd {
		words := unwrapEnvArgs(splitQuotedWords(command))
		if len(words) == 0 || strings.HasPrefix(words[0], "-") {
			return false // env runs nothing, or something unknown
		}
		if filepath.Base(words[0]) == "agent-deck" {
			return describeAgentDeckArgs(f, words[1:])
		}
	}
	args := splitCommandTokens(command)
	for i := range args {
		args[i] = unquote(args[i])
	}
	text := command
	if script := s.scriptPathFromArgs(args); script != "" {
		if body, ok := s.readScript(script); ok {
			text = command + "\n" + body
		}
	}
	return describeText(f, text)
}

func describeText(f *Found, text string) bool {
	text = stripComments(text)
	if !agentDeckCall.MatchString(text) {
		return false
	}
	m := verbPattern.FindStringSubmatch(text)
	if m == nil {
		// agent-deck runs, but not a send/start/restart/launch: a trigger only
		// when it names itself with --source (update or notes jobs never wake
		// a session).
		if s := sourceArg.FindStringSubmatch(text); s != nil {
			f.Source = resolveWord(text, s[1])
			return f.Source != ""
		}
		return false
	}
	// Parse the command after the executable, including separate option
	// values. Keep assignments available for script-local names.
	tail := text[strings.Index(text, m[0])+len("agent-deck"):]
	tail = strings.TrimPrefix(strings.TrimPrefix(tail, "\""), "'")
	if !describeDeckCommand(f, shellCommandWords(tail), false) {
		return false
	}
	f.TargetProfile = resolveWord(text, f.TargetProfile)
	f.Source = resolveWord(text, f.Source)
	f.Target = resolveWord(text, f.Target)
	if f.Target == "" {
		f.TargetBy = ""
	} else if sessionIDRe.MatchString(f.Target) {
		f.TargetBy = "id"
	}
	return true
}

// describeArgs inspects structured execve arguments (such as launchd
// ProgramArguments) directly without re-quoting or shell re-tokenizing.
func (s *sourceScan) describeArgs(f *Found, args []string) bool {
	// Prefer a known command operand. Preserve explicit deck invocations
	// passed through custom executables, including exec "$@" scripts.
	remote, shell := false, false
	for depth := 0; depth < 16 && len(args) > 0; depth++ {
		base := filepath.Base(args[0])
		switch base {
		case "agent-deck":
			return describeDeckCommand(f, args[1:], shell || f.Kind == KindSystemd)
		case "env":
			args = unwrapEnvArgs(args)
		case "direnv":
			if len(args) < 4 || args[1] != "exec" {
				return false
			}
			args = args[3:]
		case "nice", "caffeinate", "timeout", "gtimeout", "nohup", "arch", "sudo", "flock", "ssh", "time":
			remote = remote || base == "ssh"
			args = wrappedCommand(base, args[1:])
			if base == "ssh" || base == "flock" && len(args) == 2 && (args[0] == "-c" || args[0] == "--command") {
				if base == "flock" {
					args = args[1:]
				}
				shell = true
				args = shellCommandWords(strings.Join(args, " "))
			}
		default:
			if isShellBinary(base) {
				rest, command := shellOperands(args[1:])
				if len(rest) == 0 {
					return false
				}
				if command {
					if remote {
						return describeText(f, rest[0])
					}
					return s.describe(f, rest[0])
				}
				args = rest
			} else if scriptInterpreter.MatchString(base) {
				args = interpreterScript(base, args[1:])
			}
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				return false
			}
			switch filepath.Base(args[0]) {
			case "echo", "printf", "true", "false":
				return false
			}
			if !remote {
				if path := s.scriptPathFromArgs(args[:1]); path != "" {
					if body, ok := s.readScript(path); ok {
						if describeText(f, body) {
							return true
						}
					}
				}
			}
			for i := 1; i < len(args); i++ {
				if filepath.Base(args[i]) == "agent-deck" && describeDeckCommand(f, args[i+1:], shell) {
					return true
				}
			}
			return false
		}
	}
	return false
}

var scriptInterpreter = regexp.MustCompile(`^(python([0-9]+(\.[0-9]+)*)?|node|ruby|perl|osascript)$`)

// Locate the script operand without treating arguments to inline code or a
// module as a script file.
func interpreterScript(base string, args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0]
		args = args[1:]
		switch opt {
		case "--":
			return args
		case "-E", "-I", "-s":
			if strings.HasPrefix(base, "python") {
				continue
			}
			if opt == "-E" {
				return nil
			}
			if opt == "-I" || base == "osascript" {
				args = args[min(1, len(args)):]
			}
		case "-", "-m", "-c", "-e", "--eval", "--print":
			return nil
		case "-X", "-W", "-r", "--require", "-l":
			args = args[min(1, len(args)):]
		}
	}
	return args
}

// ssh and flock -c take shell text. Follow a directory change before
// the command without searching the argument list of an unrelated program.
func shellCommandWords(text string) []string {
	words, rest := quotedPrefix(text, true)
	if len(words) == 2 && words[0] == "cd" {
		for _, sep := range []string{"&&", ";", "\n"} {
			if next, ok := strings.CutPrefix(rest, sep); ok {
				words, _ = quotedPrefix(next, true)
				break
			}
		}
	}
	return words
}

// wrappedCommand locates the command operand. The duration, lock path and
// remote destination are operands of the wrapper, never executable names.
func wrappedCommand(base string, args []string) []string {
	var values string
	switch base {
	case "time":
		values = "fo"
	case "nice":
		values = "n"
	case "caffeinate":
		values = "tw"
	case "timeout", "gtimeout":
		values = "ks"
	case "sudo":
		values = "ugphCDrtRTU"
	case "flock":
		values = "wE"
	case "ssh":
		values = "BbcDEeFIiJLlmOoPpQRSWw"
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		a := args[0]
		args = args[1:]
		if a == "--" {
			break
		}
		// In a short option group, a value can be attached to its flag.
		consume := !strings.HasPrefix(a, "--") && strings.IndexAny(a, values) == len(a)-1
		switch base {
		case "arch":
			consume = a == "-arch" || a == "-e" || a == "-d"
		case "sudo":
			consume = consume || a == "--user" || a == "--group"
		case "nice":
			consume = consume || a == "--adjustment"
		case "timeout", "gtimeout":
			consume = consume || a == "--kill-after" || a == "--signal"
		case "flock":
			consume = consume || a == "--timeout" || a == "--conflict-exit-code"
		}
		if consume {
			args = args[min(1, len(args)):]
		}
	}
	if len(args) == 0 {
		return nil
	}
	switch base {
	case "timeout", "gtimeout":
		return args[1:]
	case "flock", "ssh":
		return args[1:]
	case "sudo":
		for len(args) > 0 && strings.Contains(args[0], "=") {
			args = args[1:]
		}
	}
	return args
}

// Shell options may continue after -c. Only the first operand contains
// shell code, the remaining arguments supply $0, $1, etc.
func shellOperands(args []string) ([]string, bool) {
	command := false
	for len(args) > 0 {
		a := args[0]
		if len(a) < 2 || (a[0] != '-' && a[0] != '+') {
			break
		}
		args = args[1:]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "--") {
			if a == "--rcfile" || a == "--init-file" {
				args = args[min(1, len(args)):]
			}
			continue
		}
		if strings.ContainsRune(a[1:], 'c') {
			command = true
		}
		if strings.HasSuffix(a, "o") || strings.HasSuffix(a, "O") {
			args = args[min(1, len(args)):]
		}
	}
	return args, command
}

// unwrapEnvArgs returns the command that a leading env runs, or nil when that
// cannot be known. env reads options, then assignments, then the command.
func unwrapEnvArgs(args []string) []string {
	if len(args) == 0 || filepath.Base(args[0]) != "env" {
		return args
	}
	args = args[1:]
	splits := 0
options:
	for len(args) > 0 {
		a := args[0]
		switch {
		case a == "--":
			args = args[1:]
			break options
		case a == "--unset" || a == "--chdir" || a == "--argv0":
			args = args[min(2, len(args)):]
		case a == "--split-string" || strings.HasPrefix(a, "--split-string="):
			_, text, inline := strings.Cut(a, "=")
			args = args[1:]
			if !inline {
				if len(args) == 0 {
					return nil
				}
				text, args = args[0], args[1:]
			}
			if args = splitEnvString(text, args, &splits); args == nil {
				return nil
			}
		case strings.HasPrefix(a, "--") || a == "-":
			args = args[1:]
		case strings.HasPrefix(a, "-"):
			args = args[1:]
			// Short options may be joined; u, C, a, P and S take the rest
			// of the word or the next word.
			if at := strings.IndexAny(a, "uCaPS"); at > 0 {
				value := a[at+1:]
				if value == "" {
					if len(args) == 0 {
						return nil
					}
					value, args = args[0], args[1:]
				}
				if a[at] == 'S' {
					if args = splitEnvString(value, args, &splits); args == nil {
						return nil
					}
				}
			}
		default:
			break options
		}
	}
	for len(args) > 0 && strings.Contains(args[0], "=") {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil
	}
	return args
}

// splitEnvString puts the words of an env -S string before rest. A string
// with variables outside its assignments is unknown, never guessed.
func splitEnvString(text string, rest []string, splits *int) []string {
	*splits++
	if *splits > 8 {
		return nil
	}
	words := splitQuotedWords(text)
	for _, w := range words {
		name, _, assigned := strings.Cut(w, "=")
		if strings.Contains(name, "$") || strings.Contains(w, "$") && (!assigned || strings.HasPrefix(w, "-")) {
			return nil
		}
	}
	return append(words, rest...)
}

// splitQuotedWords splits text into words and removes one layer of quotes, also
// inside a word. A backslash takes the next character literally, except in
// single quotes, where it only escapes a quote or a backslash.
func splitQuotedWords(text string) []string {
	words, _ := quotedPrefix(text, false)
	return words
}

// In shell text, stop before a control operator or comment so options from
// later commands cannot change this trigger. Literal argv and systemd words
// keep these characters. Return the suffix for a leading cd command.
func quotedPrefix(text string, shell bool) ([]string, string) {
	var out []string
	var word strings.Builder
	var quote byte
	inWord := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case shell && quote == 0 && (strings.IndexByte(";&|\n", c) >= 0 || c == '#' && !inWord):
			if inWord {
				out = append(out, word.String())
			}
			return out, text[i:]
		case c == '\\' && i+1 < len(text) && (quote != '\'' || text[i+1] == '\'' || text[i+1] == '\\'):
			i++
			word.WriteByte(text[i])
			inWord = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
			inWord = true
		case quote == 0 && strings.IndexByte(" \t\r\n", c) >= 0:
			if inWord {
				out = append(out, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, word.String())
	}
	return out, ""
}

func describeAgentDeckArgs(f *Found, rest []string) bool {
	return describeDeckCommand(f, rest, f.Kind == KindSystemd)
}

func describeDeckCommand(f *Found, rest []string, dynamic bool) bool {
	var verb, profile, source, target string
	haveTarget, restartAll := false, false
	seenSubcmd := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		name, value, inline := strings.Cut(a, "=")
		switch {
		case !seenSubcmd && (name == "-p" || name == "--profile"):
			// Global flags stop at dispatch. For launch, -p names the parent.
			if inline {
				profile = value
			} else if i+1 < len(rest) {
				profile = rest[i+1]
				i++
			}
		case a == "--":
			i = len(rest)
		case !seenSubcmd && a == "orders" && i+1 < len(rest) && rest[i+1] == "tick":
			// The standing-orders timer names its wakes without a target.
			seenSubcmd = true
			i++
		case seenSubcmd && verb == "" && (name == "--source" || name == "-source"):
			if inline {
				source = value
			} else if i+1 < len(rest) {
				i++
				source = rest[i]
			}
		case !seenSubcmd && a == "session" && i+1 < len(rest):
			seenSubcmd = true
			sub := rest[i+1]
			if sub == "send" || sub == "start" || sub == "restart" {
				verb = sub
				afterDoubleDash := false
				for j := i + 2; j < len(rest); j++ {
					tok := rest[j]
					if !afterDoubleDash {
						switch {
						case tok == "--":
							afterDoubleDash = true
							continue
						case tok == "--source" || tok == "-source":
							if j+1 < len(rest) {
								source = rest[j+1]
								j++
							}
							continue
						case strings.HasPrefix(tok, "--source=") || strings.HasPrefix(tok, "-source="):
							_, source, _ = strings.Cut(tok, "=")
							continue
						case dynamic && strings.HasPrefix(tok, "-") && strings.Contains(tok, "$") && !strings.Contains(tok, "="):
							// An option that is not known yet may take the next word.
							haveTarget = true
							continue
						case strings.HasPrefix(tok, "-") && tok != "-":
							name, value, inline := strings.Cut(tok, "=")
							if verb == "restart" && (name == "--all" || name == "-all") {
								restartAll = true
								if inline {
									restartAll, _ = strconv.ParseBool(value)
								}
								continue
							}
							if name == "-p" || name == "--profile" {
								return false // These session verbs reject profile flags even after the target.
							}
							if !inline && sessionFlagTakesValue(verb, strings.TrimLeft(name, "-")) && j+1 < len(rest) {
								j++
							}
							continue
						}
					}
					if !haveTarget {
						target = tok
						haveTarget = true
					}
				}
				i = len(rest)
			} else {
				return false
			}
		case !seenSubcmd && a == "launch":
			seenSubcmd = true
			verb = "launch"
		case !seenSubcmd:
			return false
		}
	}
	if dynamic {
		// splitQuotedWords already removed the quotes. Dynamic references
		// stay unknown: there are no script assignments to resolve.
		for _, v := range []*string{&profile, &source, &target} {
			if strings.ContainsAny(*v, "$`") {
				*v = ""
			}
		}
	}
	if restartAll {
		// No single target to resolve for a profile-wide restart.
		target = ""
	}
	if verb == "" || (verb != "launch" && !restartAll && !haveTarget) {
		if verb == "" && source != "" {
			f.Source = source
			return true
		}
		return false
	}
	f.Verb = verb
	f.TargetProfile = profile
	f.Source = source
	if verb == "launch" {
		return true
	}
	f.Target = target
	if target != "" {
		f.TargetBy = "title"
		if sessionIDRe.MatchString(target) {
			f.TargetBy = "id"
		}
	}
	return true
}

// sessionFlagTakesValue reports whether flag name (without leading dashes)
// consumes the next argv token for `agent-deck session <verb>`. Matches the
// flag sets in cmd/agent-deck/session_send_cmd.go and session_lifecycle_cmd.go.
func sessionFlagTakesValue(verb, name string) bool {
	switch verb {
	case "send":
		switch name {
		case "message-file", "defer-timeout", "timeout", "stream-idle",
			"stream-char-budget", "stream-tool-budget", "source",
			"idempotency-key", "message-sha256", "image":
			return true
		}
	case "start":
		switch name {
		case "message", "m", "message-file":
			return true
		}
	case "restart":
		switch name {
		case "env":
			return true
		}
	}
	return false
}

// resolveWord unquotes a shell word and resolves a plain $VAR / ${VAR:-x}
// from an assignment in the same script. Anything still dynamic is
// unknown (""), never guessed.
func resolveWord(text, word string) string {
	w := unquote(word)
	if v := varRef.FindStringSubmatch(w); v != nil {
		w = lookupVar(text, v[1], v[2])
	}
	if strings.ContainsAny(w, "$`") {
		return ""
	}
	return w
}

// stripComments drops shell comment lines, so a script that only mentions
// agent-deck in a comment is not a trigger.
func stripComments(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func lookupVar(text, name, fallback string) string {
	val := ""
	for _, m := range assignment.FindAllStringSubmatch(text, -1) {
		if m[1] == name {
			val = unquote(m[2])
		}
	}
	if v := varRef.FindStringSubmatch(val); v != nil && v[1] == name {
		val = v[2] // VAR=${VAR:-default}
	}
	if val == "" {
		val = fallback
	}
	return val
}

func (s *sourceScan) readScript(path string) (string, bool) {
	body, ok, err := readTruncated(path)
	if err != nil {
		s.probeFailed = true
	}
	return body, ok
}

func (s *sourceScan) scriptPathFromArgs(args []string) string {
	for _, tok := range args {
		if !strings.HasPrefix(tok, "/") && !strings.HasPrefix(tok, "~/") {
			continue
		}
		if strings.HasPrefix(tok, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				tok = filepath.Join(home, tok[2:])
			}
		}
		switch filepath.Base(tok) {
		case "sh", "bash", "zsh", "dash", "env", "python", "python3", "agent-deck":
			continue
		}
		st, err := os.Stat(tok)
		if err != nil {
			if !os.IsNotExist(err) {
				s.probeFailed = true
			}
			continue
		}
		if st.Mode().IsRegular() {
			return tok
		}
	}
	return ""
}

type tokenSpan struct {
	start int
	end   int
}

// splitCommandTokenSpans splits command on whitespace while keeping single- or
// double-quoted tokens intact. Systemd accepts escapes and quotes within a word.
// Script lookup preserves literal apostrophes in paths.
func splitCommandTokenSpans(command string, systemd bool) []tokenSpan {
	var out []tokenSpan
	var quote byte
	inTok := false
	start := 0
	for i := 0; i < len(command); i++ {
		c := command[i]
		if systemd && c == '\\' && i+1 < len(command) && (quote != '\'' || command[i+1] == '\'' || command[i+1] == '\\') {
			if !inTok {
				inTok, start = true, i
			}
			i++
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			if !inTok {
				quote = c
				inTok = true
				start = i
			} else if systemd || command[i-1] == '=' {
				quote = c
			}
		case ' ', '\t', '\r', '\n':
			if inTok {
				out = append(out, tokenSpan{start: start, end: i})
				inTok = false
			}
		default:
			if !inTok {
				inTok = true
				start = i
			}
		}
	}
	if inTok {
		out = append(out, tokenSpan{start: start, end: len(command)})
	}
	return out
}

func splitCommandTokens(command string) []string {
	spans := splitCommandTokenSpans(command, false)
	out := make([]string, len(spans))
	for i, sp := range spans {
		out[i] = command[sp.start:sp.end]
	}
	return out
}

// stripSystemdArgv0 removes the explicit argv[0] token (second token) that
// systemd passes when ExecStart uses the '@' prefix.
func stripSystemdArgv0(command string) string {
	spans := splitCommandTokenSpans(command, true)
	if len(spans) < 2 {
		return command
	}
	execTok := command[spans[0].start:spans[0].end]
	if len(spans) == 2 {
		return execTok
	}
	return execTok + " " + command[spans[2].start:]
}

func isShellBinary(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash", "fish":
		return true
	}
	return false
}

// --- systemd ---

// joinSystemdLines joins backslash-continued lines per systemd.syntax(7):
// comment lines (# or ;) are ignored (including inside continuations), and a
// trailing backslash plus newline is replaced with a single space.
func joinSystemdLines(body string) []string {
	var out []string
	var buf strings.Builder
	continuing := false

	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && (trimmed[0] == '#' || trimmed[0] == ';') {
			continue
		}
		if continuing {
			buf.WriteByte(' ')
		}
		if strings.HasSuffix(line, `\`) {
			buf.WriteString(line[:len(line)-1])
			continuing = true
			continue
		}
		buf.WriteString(line)
		out = append(out, buf.String())
		buf.Reset()
		continuing = false
	}
	if continuing {
		out = append(out, buf.String())
	}
	return out
}

func unitKeys(body string) map[string][]string {
	keys := map[string][]string{}
	for _, line := range joinSystemdLines(body) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' || line[0] == '[' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		keys[strings.TrimSpace(k)] = append(keys[strings.TrimSpace(k)], strings.TrimSpace(v))
	}
	return keys
}

func (s *sourceScan) scanSystemd(dir string, budget *int) []Found {
	if dir == "" {
		return nil
	}
	files := s.listDir(dir, budget, ".service", ".timer", ".path")
	present := map[string]bool{}
	for _, f := range files {
		present[filepath.Base(f)] = true
	}
	var out []Found
	for _, path := range files {
		if !strings.HasSuffix(path, ".service") {
			continue
		}
		if f, ok := s.scanOne(path, func() (Found, bool) { return s.systemdUnit(dir, path, present) }); ok {
			out = append(out, f)
		}
	}
	return out
}

// scanOne reads one unit file; a file that makes the parser panic is
// skipped, so one bad file written by another app never breaks the scan.
func (s *sourceScan) scanOne(path string, read func() (Found, bool)) (f Found, ok bool) {
	if s.status.Failed[path] {
		return Found{}, false
	}
	s.complete, s.probeFailed = true, false
	defer func() {
		if recover() != nil {
			s.complete = false
		}
		if !s.complete {
			s.status.Failed[path] = true
			f, ok = Found{}, false
		} else if !ok && s.probeFailed {
			s.status.Probes[path] = true
		}
	}()
	return read()
}

func (s *sourceScan) systemdUnit(dir, path string, present map[string]bool) (Found, bool) {
	body, ok := s.readUnitFile(path)
	if !ok {
		return Found{}, false
	}
	keys := unitKeys(body)
	unit := strings.TrimSuffix(filepath.Base(path), ".service")
	f := Found{Kind: KindSystemd, Unit: unit, ConfigPath: path}
	var execLines []string
	home, homeErr := os.UserHomeDir()
	for _, line := range keys["ExecStart"] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			// An empty ExecStart= resets earlier ExecStart entries in systemd.
			execLines = nil
			continue
		}
		rest := strings.TrimLeft(trimmed, "-@:+!")
		prefix := trimmed[:len(trimmed)-len(rest)]
		cmd := strings.TrimSpace(rest)
		if cmd == "" {
			continue
		}
		if strings.ContainsRune(prefix, '@') {
			cmd = stripSystemdArgv0(cmd)
		}
		if homeErr == nil {
			cmd = strings.ReplaceAll(cmd, "%h", home)
		}
		execLines = append(execLines, cmd)
	}
	var matched Found
	haveMatch := false
	for _, cmd := range execLines {
		cand := f
		if s.describe(&cand, cmd) {
			if cand.Verb != "" {
				matched = cand
				haveMatch = true
				break
			}
			if !haveMatch {
				matched = cand
				haveMatch = true
			}
		}
	}
	if !haveMatch {
		return Found{}, false
	}
	f = matched
	f.Schedule = s.systemdSchedule(dir, unit, present)
	return f, true
}

func (s *sourceScan) systemdSchedule(dir, unit string, present map[string]bool) string {
	var parts []string
	if present[unit+".timer"] {
		if body, ok, _ := readTruncated(filepath.Join(dir, unit+".timer")); ok {
			k := unitKeys(body)
			for _, key := range []string{"OnCalendar", "OnUnitActiveSec", "OnUnitInactiveSec", "OnBootSec", "OnStartupSec", "OnActiveSec"} {
				for _, v := range k[key] {
					parts = append(parts, timerPhrase(key, v))
				}
			}
		}
	}
	if present[unit+".path"] {
		if body, ok, _ := readTruncated(filepath.Join(dir, unit+".path")); ok {
			k := unitKeys(body)
			for _, key := range []string{"PathChanged", "PathModified", "PathExists", "DirectoryNotEmpty"} {
				for _, v := range k[key] {
					parts = append(parts, "on change of "+filepath.Base(v))
				}
			}
		}
	}
	return strings.Join(parts, ", ")
}

func timerPhrase(key, v string) string {
	switch key {
	case "OnCalendar":
		return v
	case "OnUnitActiveSec", "OnUnitInactiveSec":
		return "every " + v
	case "OnBootSec", "OnStartupSec":
		return v + " after boot"
	}
	return v
}

// --- launchd ---

type plistValue struct {
	kind  string // string | integer | true | false | array | dict
	str   string
	array []plistValue
	dict  map[string]plistValue
}

// parsePlist reads the top-level dict of an XML property list.
func parsePlist(body []byte) (map[string]plistValue, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "dict" {
			v, err := plistDict(dec)
			return v.dict, err
		}
	}
}

func plistDict(dec *xml.Decoder) (plistValue, error) {
	v := plistValue{kind: "dict", dict: map[string]plistValue{}}
	key := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			return v, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "dict" {
				return v, nil
			}
		case xml.StartElement:
			if t.Name.Local == "key" {
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return v, err
				}
				key = strings.TrimSpace(s)
				continue
			}
			child, err := plistElem(dec, t)
			if err != nil {
				return v, err
			}
			v.dict[key] = child
		}
	}
}

func plistElem(dec *xml.Decoder, t xml.StartElement) (plistValue, error) {
	switch t.Name.Local {
	case "dict":
		return plistDict(dec)
	case "array":
		v := plistValue{kind: "array"}
		for {
			tok, err := dec.Token()
			if err != nil {
				return v, err
			}
			if et, ok := tok.(xml.EndElement); ok && et.Name.Local == "array" {
				return v, nil
			}
			if st, ok := tok.(xml.StartElement); ok {
				child, err := plistElem(dec, st)
				if err != nil {
					return v, err
				}
				v.array = append(v.array, child)
			}
		}
	case "true", "false":
		return plistValue{kind: t.Name.Local}, dec.Skip()
	case "string":
		var s string
		err := dec.DecodeElement(&s, &t)
		return plistValue{kind: "string", str: s}, err
	default:
		var s string
		err := dec.DecodeElement(&s, &t)
		return plistValue{kind: t.Name.Local, str: strings.TrimSpace(s)}, err
	}
}

func (s *sourceScan) scanLaunchd(dir string, budget *int) []Found {
	if dir == "" {
		return nil
	}
	var out []Found
	for _, path := range s.listDir(dir, budget, ".plist") {
		if f, ok := s.scanOne(path, func() (Found, bool) { return s.launchdJob(path) }); ok {
			out = append(out, f)
		}
	}
	return out
}

func (s *sourceScan) launchdJob(path string) (Found, bool) {
	body, ok := s.readUnitFile(path)
	if !ok {
		return Found{}, false
	}
	pl, err := parsePlist([]byte(body))
	if err != nil {
		// Binary plists from unrelated apps are normal; only fail the scan
		// stamp if this path was previously listed as an agent-deck job.
		s.probeFailed = true
		return Found{}, false
	}
	label := strings.TrimSpace(pl["Label"].str)
	if label == "" {
		label = strings.TrimSuffix(filepath.Base(path), ".plist")
	}
	var args []string
	for _, a := range pl["ProgramArguments"].array {
		args = append(args, a.str)
	}
	if p := pl["Program"].str; p != "" {
		if len(args) == 0 {
			args = []string{p}
		} else {
			args = append([]string{p}, args[1:]...)
		}
	}
	f := Found{Kind: KindLaunchd, Unit: label, ConfigPath: path}
	if !s.describeArgs(&f, args) {
		return Found{}, false
	}
	f.Schedule = launchdSchedule(pl)
	return f, true
}

func launchdSchedule(pl map[string]plistValue) string {
	var parts []string
	if v := pl["StartInterval"]; v.str != "" {
		if n, err := strconv.Atoi(v.str); err == nil {
			parts = append(parts, "every "+humanSeconds(n))
		}
	}
	if v, ok := pl["StartCalendarInterval"]; ok {
		cals := []plistValue{v}
		if v.kind == "array" {
			cals = v.array
		}
		for _, c := range cals {
			parts = append(parts, calendarPhrase(c.dict))
		}
	}
	for _, w := range pl["WatchPaths"].array {
		parts = append(parts, "on change of "+filepath.Base(w.str))
	}
	if pl["RunAtLoad"].kind == "true" && len(parts) == 0 {
		parts = append(parts, "at login")
	}
	if pl["KeepAlive"].kind == "true" {
		parts = append(parts, "always running")
	}
	return strings.Join(parts, ", ")
}

func humanSeconds(n int) string {
	switch {
	case n%3600 == 0:
		return fmt.Sprintf("%dh", n/3600)
	case n%60 == 0:
		return fmt.Sprintf("%dm", n/60)
	}
	return fmt.Sprintf("%ds", n)
}

func calendarPhrase(d map[string]plistValue) string {
	get := func(k string) (int, bool) {
		n, err := strconv.Atoi(d[k].str)
		return n, err == nil
	}
	h, hasH := get("Hour")
	m, hasM := get("Minute")
	wd, hasWD := get("Weekday")
	day := "daily"
	if hasWD {
		// launchd: 0 and 7 are Sunday; anything else out of range is not
		// trusted (another app's plist), so it never indexes out of range.
		day = "weekly " + []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}[((wd%7)+7)%7]
	}
	switch {
	case hasH:
		return fmt.Sprintf("%s %02d:%02d", day, h, m)
	case hasM:
		return fmt.Sprintf("hourly at :%02d", m)
	}
	return day
}
