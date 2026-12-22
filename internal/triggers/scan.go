package triggers

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Scan caps: the scan runs on demand and from `triggers` when stale,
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

// ScanWithStatus reports failed paths separately from verified discoveries.
// A failed script probe might just be an unrelated executable. The store
// checks those paths against the previous scan before counting a miss.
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
	status          statedb.TriggerScanStatus
	complete        bool // reset for each unit, including its script and schedule
	probeFailed     bool
	explicitProfile bool // -p/--profile was present (even if dynamic/unresolvable)
	envCleared      bool // env -i or -u AGENTDECK_PROFILE cleared inherited unit env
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
					// The listing still proves which units are absent. A
					// skipped timer/path also invalidates its service.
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

func (s *sourceScan) readCapped(path string) (body string, ok bool) {
	defer func() {
		if !ok {
			s.complete = false
		}
	}()
	// Stat before opening: opening a FIFO named like a unit would block.
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > MaxScriptSize {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxScriptSize+1))
	if err != nil || len(b) > MaxScriptSize {
		return "", false
	}
	return string(b), true
}

// --- what the command does ---

var (
	// agent-deck as a command word (bare or at the end of a path), not as
	// part of a path (~/.agent-deck/...) or a name (agent-deck-autoupdate).
	agentDeckCall = regexp.MustCompile(`(?m)(?:^|[\s;&|("'/=])agent-deck(?:$|[\s"';|&)])`)
	// agent-deck [-p P] session send|start|restart <target> / launch
	verbPattern   = regexp.MustCompile(`agent-deck(?:"|')?((?:\s+(?:-p|--profile)(?:\s+|=)(?:"[^"]*"|'[^']*'|\S+))*)\s+(?:session\s+(send|start|restart)|(launch))\b((?:\s+-{1,2}[A-Za-z-]+(?:=\S+)?)*)\s+("[^"]*"|'[^']*'|\S+)`)
	profileArg    = regexp.MustCompile(`(?:-p|--profile)(?:\s+|=)("[^"]*"|'[^']*'|\S+)`)
	inlineEnvProf = regexp.MustCompile(`(?:^|[\s;&|(])AGENTDECK_PROFILE=("[^"\n]*"|'[^'\n]*'|[^\s;&|()]*)`)
	unsetEnvProf  = regexp.MustCompile(`(?m)(?:^|[;&|]\s*)unset\s+(?:-[a-zA-Z]+\s+)*AGENTDECK_PROFILE(?:$|[\s;&|])`)
	sourceArg     = regexp.MustCompile(`--source(?:\s+|=)("[^"]*"|'[^']*'|\S+)`)
	assignment    = regexp.MustCompile(`(?m)^\s*(?:export\s+|readonly\s+|local\s+)?([A-Za-z_][A-Za-z0-9_]*)=("[^"\n]*"|'[^'\n]*'|[^\s;#]+)`)
	varRef        = regexp.MustCompile(`^\$\{?([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}?$`)
	sessionIDRe   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9]{6,}$|^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// describeShell fills verb, target and profile from a shell -c snippet plus
// any script it invokes. A target held in a shell variable is resolved from a
// plain assignment in the same script (VAR=x, VAR=${VAR:-x}); otherwise it
// stays unknown rather than guessed.
func (s *sourceScan) describeShell(f *Found, command string) bool {
	s.explicitProfile = false
	args := splitCommandTokens(command)
	for i := range args {
		args[i] = unquote(args[i])
	}
	text := command
	if script := s.scriptPathFromArgs(args); script != "" && !agentDeckCall.MatchString(command) {
		if body, ok := s.readScript(script); ok {
			text = command + "\n" + body
		}
	}
	matched, explicit := describeText(f, text)
	s.explicitProfile = explicit
	return matched
}

func describeText(f *Found, text string) (bool, bool) {
	if strings.IndexByte(text, 0) >= 0 {
		return false, false // compiled binary, never a shell script
	}
	text = stripComments(text)
	if !agentDeckCall.MatchString(text) {
		return false, false
	}
	m := verbPattern.FindStringSubmatch(text)
	if m == nil {
		// agent-deck runs, but not a send/start/restart/launch: a trigger only
		// when it names itself with --source (update or notes jobs never wake
		// a session).
		if s := sourceArg.FindStringSubmatch(text); s != nil {
			f.Source = resolveWord(text, s[1])
			return f.Source != "", false
		}
		return false, false
	}
	f.Verb = m[2]
	if f.Verb == "" {
		f.Verb = m[3]
	}
	explicitProfile := false
	if p := profileArg.FindStringSubmatch(m[1]); p != nil {
		explicitProfile = true
		f.TargetProfile = resolveWord(text, p[1])
	} else if idx := strings.Index(text, m[0]); idx >= 0 {
		prefix := text[:idx]
		lineStart := strings.LastIndexByte(prefix, '\n') + 1
		if em := inlineEnvProf.FindAllStringSubmatch(prefix[lineStart:], -1); len(em) > 0 {
			explicitProfile = true
			f.TargetProfile = resolveWord(text, em[len(em)-1][1])
		} else if ev, assigned := lookupVarAssigned(text, "AGENTDECK_PROFILE"); assigned {
			explicitProfile = true
			f.TargetProfile = resolveWord(text, ev)
		} else if unsetEnvProf.MatchString(prefix) {
			explicitProfile = true
		}
	}
	if s := sourceArg.FindStringSubmatch(text[strings.Index(text, m[0]):]); s != nil {
		f.Source = resolveWord(text, s[1])
	}
	if f.Verb == "launch" {
		return true, explicitProfile // launch creates a session; its argument is a path, not a target
	}
	target := resolveWord(text, m[5])
	f.Target = target
	if target != "" {
		f.TargetBy = "title"
		if sessionIDRe.MatchString(target) {
			f.TargetBy = "id"
		}
	}
	return true, explicitProfile
}

// describeArgs inspects structured execve arguments (launchd ProgramArguments
// or quote-split systemd ExecStart) directly without shell re-tokenizing.
func (s *sourceScan) describeArgs(f *Found, args []string) bool {
	s.explicitProfile = false
	s.envCleared = false
	var env envCommand
	cmdArgs := env.unwrap(args)
	s.envCleared = env.cleared
	if len(cmdArgs) == 0 || strings.HasPrefix(cmdArgs[0], "-") {
		return false
	}
	base := filepath.Base(cmdArgs[0])
	if base == "agent-deck" {
		matched, explicit := describeAgentDeckArgs(f, cmdArgs[1:])
		s.explicitProfile = explicit
		return env.applyProfile(f, matched, s.explicitProfile)
	}
	if isShellBinary(base) {
		for i := 1; i < len(cmdArgs); i++ {
			a := cmdArgs[i]
			if a == "--" || !strings.HasPrefix(a, "-") {
				break
			}
			if a == "-o" {
				i++
				continue
			}
			if isShellCommandFlag(a) {
				if i+1 < len(cmdArgs) {
					matched := s.describeShell(f, cmdArgs[i+1])
					s.envCleared = env.cleared
					return env.applyProfile(f, matched, s.explicitProfile)
				}
				return false
			}
		}
	}
	scriptArgs := cmdArgs[:1]
	if isScriptInterpreter(base) {
		scriptArgs = cmdArgs[1:]
	}
	if script := s.scriptPathFromArgs(scriptArgs); script != "" {
		if body, ok := s.readScript(script); ok {
			matched, explicit := describeText(f, body)
			s.explicitProfile = explicit
			return env.applyProfile(f, matched, s.explicitProfile)
		}
	}
	return false
}

// envCommand is what a leading env runs, and what it does to AGENTDECK_PROFILE.
type envCommand struct {
	args    []string // nil when the command cannot be known
	profile string
	cleared bool // the inherited profile does not reach the command
}

// unwrap strips leading env and process wrappers (nice, nohup, ionice,
// timeout), accumulating AGENTDECK_PROFILE state across chained env calls.
func (e *envCommand) unwrap(args []string) []string {
	for range 8 {
		if len(args) == 0 {
			return nil
		}
		if filepath.Base(args[0]) == "env" {
			next := unwrapEnvArgs(args)
			if next.profile != "" {
				e.profile, e.cleared = next.profile, false
			} else if next.cleared {
				e.profile, e.cleared = "", true
			}
			args = next.args
			continue
		}
		if next, ok := unwrapCommandWrapper(args); ok {
			args = next
			continue
		}
		return args
	}
	return nil
}

func unwrapCommandWrapper(args []string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	base := filepath.Base(args[0])
	var noVal, takeVal string
	var longNoVal, longVal []string
	extraArg := false
	switch base {
	case "nohup":
	case "nice":
		takeVal, longVal = "n", []string{"--adjustment"}
	case "ionice":
		noVal, takeVal = "t", "cn"
		longNoVal, longVal = []string{"--ignore"}, []string{"--class", "--classdata"}
	case "timeout":
		noVal, takeVal = "v", "ks"
		longNoVal = []string{"--preserve-status", "--foreground", "--verbose"}
		longVal = []string{"--kill-after", "--signal"}
		extraArg = true
	default:
		return nil, false
	}
	args = args[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if base == "nice" && isNiceNumericFlag(a) {
			args = args[1:]
			continue
		}
		if strings.HasPrefix(a, "--") {
			name, _, inline := strings.Cut(a, "=")
			if slices.Contains(longNoVal, a) {
				args = args[1:]
				continue
			}
			if slices.Contains(longVal, name) {
				step := 2
				if inline {
					step = 1
				}
				if len(args) < step {
					return nil, true
				}
				args = args[step:]
				continue
			}
			return nil, true
		}
		if len(a) == 2 && strings.ContainsRune(noVal, rune(a[1])) {
			args = args[1:]
			continue
		}
		if len(a) >= 2 && strings.ContainsRune(takeVal, rune(a[1])) {
			step := 1
			if len(a) == 2 {
				step = 2
			}
			if len(args) < step {
				return nil, true
			}
			args = args[step:]
			continue
		}
		return nil, true
	}
	if extraArg {
		if len(args) < 2 {
			return nil, true
		}
		return args[1:], true
	}
	return args, true
}

func isNiceNumericFlag(a string) bool {
	if len(a) < 2 || a[0] != '-' {
		return false
	}
	for i := 1; i < len(a); i++ {
		if a[i] < '0' || a[i] > '9' {
			return false
		}
	}
	return true
}

func isScriptInterpreter(base string) bool {
	if isShellBinary(base) {
		return true
	}
	switch base {
	case "python", "python3", "perl", "ruby", "node", "bun", "deno", "fish", "ksh":
		return true
	}
	return false
}

func (e envCommand) applyProfile(f *Found, matched, explicit bool) bool {
	if matched && !explicit && f.TargetProfile == "" && e.profile != "" {
		f.TargetProfile = e.profile
	}
	return matched
}

func (e *envCommand) unset(name string) {
	if name == "AGENTDECK_PROFILE" {
		e.profile, e.cleared = "", true
	}
}

func (e *envCommand) assign(word string) {
	name, value, _ := strings.Cut(word, "=")
	if name != "AGENTDECK_PROFILE" {
		return
	}
	e.profile = strings.TrimSpace(value)
	if strings.ContainsAny(e.profile, "$`") {
		e.profile = "" // not known, never guessed
	}
	e.cleared = e.profile == ""
}

// unwrapEnvArgs unwraps a leading env. env reads options, then assignments,
// then the command.
func unwrapEnvArgs(args []string) envCommand {
	if len(args) == 0 || filepath.Base(args[0]) != "env" {
		return envCommand{args: args}
	}
	var env envCommand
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
			if a == "--unset" && len(args) > 1 {
				env.unset(args[1])
			}
			args = args[min(2, len(args)):]
		case a == "--split-string" || strings.HasPrefix(a, "--split-string="):
			_, text, inline := strings.Cut(a, "=")
			args = args[1:]
			if !inline {
				if len(args) == 0 {
					return env
				}
				text, args = args[0], args[1:]
			}
			if args = splitEnvString(text, args, &splits); args == nil {
				return env
			}
		case strings.HasPrefix(a, "--") || a == "-":
			if name, ok := strings.CutPrefix(a, "--unset="); ok {
				env.unset(name)
			} else if a == "-" || a == "--ignore-environment" {
				env.unset("AGENTDECK_PROFILE")
			}
			args = args[1:]
		case strings.HasPrefix(a, "-"):
			args = args[1:]
			// Short options may be joined; u, C, a, P and S take the rest
			// of the word or the next word.
			at := strings.IndexAny(a, "uCaPS")
			if i := strings.IndexByte(a, 'i'); i > 0 && (at < 0 || i < at) {
				env.unset("AGENTDECK_PROFILE")
			}
			if at > 0 {
				value := a[at+1:]
				if value == "" {
					if len(args) == 0 {
						return env
					}
					value, args = args[0], args[1:]
				}
				if a[at] == 'u' {
					env.unset(value)
				}
				if a[at] == 'S' {
					if args = splitEnvString(value, args, &splits); args == nil {
						return env
					}
				}
			}
		default:
			break options
		}
	}
	for len(args) > 0 && strings.Contains(args[0], "=") {
		env.assign(args[0])
		args = args[1:]
	}
	if len(args) > 0 {
		env.args = args
	}
	return env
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
	var out []string
	var word strings.Builder
	var quote byte
	inWord := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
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
	return out
}

func describeAgentDeckArgs(f *Found, rest []string) (bool, bool) {
	var verb, profile, source, target string
	haveProfile := false
	haveTarget := false
	seenSubcmd := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		name, value, inline := strings.Cut(a, "=")
		switch {
		case !seenSubcmd && (name == "-p" || name == "--profile"):
			// Global flags stop at dispatch. For launch, -p names the parent.
			haveProfile = true
			if inline {
				profile = value
			} else if i+1 < len(rest) {
				profile = rest[i+1]
				i++
			}
		case a == "--source":
			if i+1 < len(rest) {
				source = rest[i+1]
				i++
			}
		case strings.HasPrefix(a, "--source="):
			source = a[len("--source="):]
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
						case tok == "--source":
							if j+1 < len(rest) {
								source = rest[j+1]
								j++
							}
							continue
						case strings.HasPrefix(tok, "--source="):
							source = tok[len("--source="):]
							continue
						case f.Kind == KindSystemd && strings.HasPrefix(tok, "-") && strings.Contains(tok, "$") && !strings.Contains(tok, "="):
							// An option that is not known yet may take the next word.
							haveTarget = true
							continue
						case strings.HasPrefix(tok, "-") && tok != "-":
							name, _, inline := strings.Cut(tok, "=")
							if name == "-p" || name == "--profile" {
								return false, haveProfile // These session verbs reject profile flags even after the target.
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
			}
		case !seenSubcmd && a == "launch":
			seenSubcmd = true
			verb = "launch"
		case !seenSubcmd && (a == "--" || !strings.HasPrefix(a, "-")):
			seenSubcmd = true
		}
	}
	if f.Kind == KindSystemd {
		// splitQuotedWords already removed the quotes. Dynamic references
		// stay unknown: there are no script assignments to resolve.
		for _, v := range []*string{&profile, &source, &target} {
			if strings.ContainsAny(*v, "$`") {
				*v = ""
			}
		}
	}
	if verb == "" || (verb != "launch" && !haveTarget) {
		if source != "" {
			f.Source = source
			return true, haveProfile
		}
		return false, haveProfile
	}
	f.Verb = verb
	f.TargetProfile = profile
	f.Source = source
	if verb == "launch" {
		return true, haveProfile
	}
	f.Target = target
	if target != "" {
		f.TargetBy = "title"
		if sessionIDRe.MatchString(target) {
			f.TargetBy = "id"
		}
	}
	return true, haveProfile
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

func lookupVarAssigned(text, name string) (string, bool) {
	val := ""
	assigned := false
	for _, m := range assignment.FindAllStringSubmatch(text, -1) {
		if m[1] == name {
			val = unquote(m[2])
			assigned = true
		}
	}
	if v := varRef.FindStringSubmatch(val); v != nil && v[1] == name {
		val = v[2] // VAR=${VAR:-default}
	}
	return val, assigned
}

func lookupVar(text, name, fallback string) string {
	val, _ := lookupVarAssigned(text, name)
	if val == "" {
		val = fallback
	}
	return val
}

// A command can contain absolute paths to ordinary programs and data.
func (s *sourceScan) readScript(path string) (string, bool) {
	complete := s.complete
	body, ok := s.readCapped(path)
	if !ok {
		s.complete = complete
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
		if st, err := os.Stat(tok); err == nil && st.Mode().IsRegular() {
			return tok
		}
		s.probeFailed = true
	}
	return ""
}

type tokenSpan struct {
	start int
	end   int
}

// splitCommandTokenSpans splits command on whitespace while keeping single- or
// double-quoted tokens intact. Quotes only open at the start of a token or
// immediately after '=' so literal apostrophes inside paths stay intact.
func splitCommandTokenSpans(command string) []tokenSpan {
	var out []tokenSpan
	var quote byte
	inTok := false
	start := 0
	for i := 0; i < len(command); i++ {
		c := command[i]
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
			} else if command[i-1] == '=' {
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
	spans := splitCommandTokenSpans(command)
	out := make([]string, len(spans))
	for i, sp := range spans {
		out[i] = command[sp.start:sp.end]
	}
	return out
}

func isShellBinary(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash":
		return true
	}
	return false
}

func isShellCommandFlag(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	return strings.ContainsRune(arg[1:], 'c')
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
	body, ok := s.readCapped(path)
	if !ok {
		return Found{}, false
	}
	keys := unitKeys(body)
	unit := strings.TrimSuffix(filepath.Base(path), ".service")
	f := Found{Kind: KindSystemd, Unit: unit, ConfigPath: path}
	var execLines [][]string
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
		if homeErr == nil {
			cmd = strings.ReplaceAll(cmd, "%h", home)
		}
		args := splitQuotedWords(cmd)
		if strings.ContainsRune(prefix, '@') && len(args) >= 2 {
			args = append(args[:1:1], args[2:]...)
		}
		if len(args) > 0 {
			execLines = append(execLines, args)
		}
	}
	var matched Found
	haveMatch := false
	matchedExplicitProfile := false
	matchedEnvCleared := false
	for _, args := range execLines {
		cand := f
		if s.describeArgs(&cand, args) {
			if cand.Verb != "" {
				matched = cand
				matchedExplicitProfile = s.explicitProfile
				matchedEnvCleared = s.envCleared
				haveMatch = true
				break
			}
			if !haveMatch {
				matched = cand
				matchedExplicitProfile = s.explicitProfile
				matchedEnvCleared = s.envCleared
				haveMatch = true
			}
		}
	}
	if !haveMatch {
		return Found{}, false
	}
	f = matched
	if !matchedExplicitProfile && !matchedEnvCleared && f.TargetProfile == "" {
		f.TargetProfile = systemdEnvValue(keys["Environment"], "AGENTDECK_PROFILE")
	}
	f.Schedule = s.systemdSchedule(dir, unit, present)
	return f, true
}

func systemdEnvValue(lines []string, name string) string {
	val := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			val = ""
			continue
		}
		for _, tok := range splitCommandTokens(trimmed) {
			k, v, ok := strings.Cut(unquote(tok), "=")
			if ok && k == name {
				val = resolveWord("", v)
			}
		}
	}
	return val
}

func (s *sourceScan) systemdSchedule(dir, unit string, present map[string]bool) string {
	var parts []string
	if present[unit+".timer"] {
		if body, ok := s.readCapped(filepath.Join(dir, unit+".timer")); ok {
			k := unitKeys(body)
			for _, key := range []string{"OnCalendar", "OnUnitActiveSec", "OnUnitInactiveSec", "OnBootSec", "OnStartupSec", "OnActiveSec"} {
				for _, v := range k[key] {
					parts = append(parts, timerPhrase(key, v))
				}
			}
		}
	}
	if present[unit+".path"] {
		if body, ok := s.readCapped(filepath.Join(dir, unit+".path")); ok {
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
	body, ok := s.readCapped(path)
	if !ok {
		return Found{}, false
	}
	pl, err := parsePlist([]byte(body))
	if err != nil {
		s.complete = false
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
	if !s.explicitProfile && !s.envCleared && f.TargetProfile == "" {
		if v := strings.TrimSpace(pl["EnvironmentVariables"].dict["AGENTDECK_PROFILE"].str); v != "" {
			f.TargetProfile = v
		}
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
