package session

import (
	"path/filepath"
	"strings"
)

// preludeShell says how to write the env prelude for the shell that will run
// it. The zero value is bash or zsh, where every step is joined with "&&".
type preludeShell struct {
	// dot: a plain POSIX sh (dash), which has "." but no "source".
	dot bool
	// fish: written in fish syntax. fish has no unset, no `if ...; then` and
	// no `name() { ...; }`, so POSIX text stops the && chain at that step.
	fish bool
	// ungated: the agent starts even when the prelude stopped early
	// (buildUngatedEnvSourceCommand).
	ungated bool
}

// preludeShell returns how to write this session's env prelude: for the
// launch shell when there is one, else for bash (tmux's pane shell, a user
// wrapper's and an SSH payload's `bash -c`).
//
// Only Claude, Antigravity and crush start under fish: every other tool's launch
// line has text fish cannot run in front of the tool, so it does not start
// there and its prelude stays as it is.
func (i *Instance) preludeShell(ungated bool) preludeShell {
	sh := preludeShell{ungated: ungated}
	switch filepath.Base(i.launchShellPath()) {
	case "sh", "dash":
		sh.dot = true
	case "fish":
		sh.fish = ungated && (IsClaudeCompatible(i.Tool) || i.Tool == "antigravity" || i.Tool == "crush")
	}
	return sh
}

// join assembles the prelude: the loaders of one-shot secret files, the steps
// up to the user's own, then agent-deck's own steps.
func (sh preludeShell) join(loads, sources, own []string, userSteps bool) string {
	switch {
	case sh.fish:
		steps := append([]string(nil), loads...)
		if len(sources) > 0 {
			steps = append(steps, strings.Join(sources, " && "))
		}
		steps = append(steps, own...)
		if len(steps) == 0 {
			return ""
		}
		return strings.Join(steps, "; ") + "; "
	case sh.ungated && userSteps:
		// "|| :" and not just ";": an init_script may have run `set -e`.
		out := ""
		if head := append(append([]string(nil), loads...), sources...); len(head) > 0 {
			out = strings.Join(head, " && ") + " || :; "
		}
		for _, step := range own {
			out += step + " || :; "
		}
		return out
	}
	steps := append(append(append([]string(nil), loads...), sources...), own...)
	if len(steps) == 0 {
		return ""
	}
	return strings.Join(steps, " && ") + " && "
}

// chain joins the statements of one step.
func (sh preludeShell) chain(parts []string) string {
	if sh.fish {
		return strings.Join(parts, "; ")
	}
	return strings.Join(parts, " && ")
}

// render returns e with its statements written for sh and its env file step
// in front of them.
func (e envExports) render(sh preludeShell) envExports {
	if sh.fish {
		var all, plain []string
		for _, v := range e.vars {
			unset := sh.unset("unset " + v.name)
			stmt := unset
			if v.set {
				stmt = "set -gx " + v.name + " " + fishQuote(v.value)
			}
			all = append(all, stmt)
			if v.secret {
				stmt = unset
			}
			plain = append(plain, stmt)
		}
		e.all, e.plain = strings.Join(all, "; "), strings.Join(plain, "; ")
	}
	if e.file != "" {
		with := func(stmts string, loose bool) string {
			switch {
			case stmts == "":
				return e.file
			case sh.fish:
				return e.file + "; " + stmts
			case loose:
				return e.file + " || :; " + stmts
			}
			return e.file + " && " + stmts
		}
		// A layer with secrets is a function whose status never stops the
		// prelude (secretEnvApplyCommand), so its variables must not depend on
		// the file either.
		e.all = with(e.all, sh.ungated || len(e.secrets) > 0)
		e.plain = with(e.plain, sh.ungated)
	}
	return e
}

// unset rewrites an `unset A B` step for sh; any other step is returned as is.
// fish erases the global (inherited) variable only: a plain `set -e` could
// delete a universal variable of the user's for good.
func (sh preludeShell) unset(step string) string {
	if names, ok := strings.CutPrefix(step, "unset "); ok && sh.fish {
		return "set -ge " + names
	}
	return step
}

func (sh preludeShell) sourceWord() string {
	if sh.dot {
		return "."
	}
	return "source"
}

// sourceFile is sourceEnvFileCmd for sh.
func (sh preludeShell) sourceFile(path string, ignoreMissing, warnMissing bool) string {
	if !sh.fish {
		return posixSourceFile(sh.sourceWord(), path, ignoreMissing, warnMissing)
	}
	q := fishQuote(path)
	if !ignoreMissing {
		return "source " + q
	}
	missing := ""
	if warnMissing {
		missing = `else; printf 'agent-deck: warning: env file not found, skipped: %s\n' ` + q + ` >&2; `
	}
	return "if test -f " + q + "; source " + q + "; " + missing + "end"
}

// launchFile is launchEnvSourceCommand for sh.
func (sh preludeShell) launchFile(path string) string {
	if !sh.fish {
		return launchEnvSourceCommand(sh.sourceWord(), path)
	}
	q := fishQuote(path)
	return "if test -f " + q + "; source " + q + "; else; echo 'agent-deck: launch env file missing, env from config not applied; restart the session' >&2; end"
}

// fishSecretEnvFilePrefix is secretEnvFilePrefix for a launch env file in fish
// syntax.
const fishSecretEnvFilePrefix = "function " + secretEnvFilePrefix

func (sh preludeShell) secretFileBody(fn, exports string) string {
	if sh.fish {
		return "function " + fn + "; " + exports + "; end"
	}
	return secretEnvFileBody(fn, exports)
}

// secretLoad is secretEnvLoadCommand for sh.
func (sh preludeShell) secretLoad(path string) string {
	if !sh.fish {
		return secretEnvLoadCommand(sh.sourceWord(), path)
	}
	q := fishQuote(path)
	return "if test -f " + q + "; source " + q + "; end; " +
		"if not command rm -f -- " + q + "; echo -n > " + q + "; echo 'agent-deck: warning: could not delete the launch env file with secrets, emptied it instead' >&2; end"
}

// secretApply is secretEnvApplyCommand for sh.
func (sh preludeShell) secretApply(fn string) string {
	if !sh.fish {
		return secretEnvApplyCommand(fn)
	}
	return "if functions -q " + fn + "; " + fn + "; " +
		"else; echo 'agent-deck: launch env file with secrets already used (it is deleted once read), secrets not applied; restart the session from agent-deck' >&2; end"
}

// fishQuote quotes s for fish, where a backslash is special inside single
// quotes too.
func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}
