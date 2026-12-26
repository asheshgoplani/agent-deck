package session

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"al.essio.dev/pkg/shellescape"
)

// envExports is one env layer as shell export statements. all holds every
// key with "secret:NAME" refs resolved to their values; plain holds the same
// statements with `unset KEY` in place of each secret, so a layer applied
// without its secrets still overrides a lower layer's value for that key. secrets names each resolved
// variable ("KEY (secret:NAME)") for messages. warnings are pane messages
// for refs that could not be resolved; they name the ref, never a value.
type envExports struct {
	all      string
	plain    string
	secrets  []string
	warnings []string
	// vars is what all and plain are built from.
	vars []envVar
	// file is the shell text that sources a layer's env file (a conductor's
	// meta.json env_file) before its variables; render puts it in front.
	file string
}

// envVar is one variable of an env layer. set is false for a reference that
// did not resolve: the variable is removed.
type envVar struct {
	name, value string
	set, secret bool
}

func (e envExports) empty() bool {
	return e.all == "" && e.file == "" && len(e.warnings) == 0
}

// buildEnvMapExports turns env into sorted, single-quoted export statements.
// source names the layer for logs. A value "secret:NAME" is looked up in the
// profile's secret store with res; an unknown or unreadable secret leaves the
// variable unset and adds a pane warning.
func buildEnvMapExports(source string, env map[string]string, res *secretResolver) envExports {
	var out envExports
	if len(env) == 0 {
		return out
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var all, plain []string
	for _, k := range keys {
		if !IsValidEnvKey(k) {
			// LOC-4: the key is spliced into `export <key>=…` unquoted.
			warnInvalidEnvKey(source, k)
			continue
		}
		v := env[k]
		if name, isRef := ParseSecretRef(v); isRef {
			// A ref that is not applied must also clear any value an
			// earlier (lower-priority) layer set for the same key:
			// otherwise that value would silently stand in for the secret.
			unset := "unset " + k
			value, err := resolveSecretForEnv(res, name)
			if err != nil {
				out.warnings = append(out.warnings, secretWarning(k, name, err, res))
				all = append(all, unset)
				plain = append(plain, unset)
				out.vars = append(out.vars, envVar{name: k})
				continue
			}
			out.vars = append(out.vars, envVar{name: k, value: string(value), set: true, secret: true})
			all = append(all, exportStatement(k, string(value)))
			plain = append(plain, unset)
			out.secrets = append(out.secrets, k+" ("+SecretRefPrefix+name+")")
			continue
		}
		out.vars = append(out.vars, envVar{name: k, value: v, set: true})
		stmt := exportStatement(k, v)
		all = append(all, stmt)
		plain = append(plain, stmt)
	}
	out.all = strings.Join(all, " && ")
	out.plain = strings.Join(plain, " && ")
	return out
}

func exportStatement(key, value string) string {
	return fmt.Sprintf("export %s='%s'", key, strings.ReplaceAll(value, "'", "'\\''"))
}

func resolveSecretForEnv(res *secretResolver, name string) ([]byte, error) {
	if err := ValidateSecretName(name); err != nil {
		return nil, err
	}
	if res == nil {
		res = &secretResolver{}
	}
	return res.get(name)
}

// secretWarning is the pane message for a ref that did not resolve. name has
// passed ValidateSecretName only when the error is about the store, so an
// invalid name is never echoed.
func secretWarning(key, name string, err error, res *secretResolver) string {
	if ValidateSecretName(name) != nil {
		sessionLog.Warn("secret_ref_invalid_name", slog.String("env_key", key))
		return fmt.Sprintf("%s: invalid secret name in its secret: reference; not set", key)
	}
	profile := resolvedProcessProfile()
	if res != nil {
		profile = res.profile()
	}
	sessionLog.Warn("secret_ref_unresolved",
		slog.String("env_key", key),
		slog.String("secret", name),
		slog.String("profile", profile),
		slog.Bool("not_found", errors.Is(err, ErrSecretNotFound)))
	if errors.Is(err, ErrSecretNotFound) {
		return fmt.Sprintf("%s: secret %q not found in profile %q; not set (add it: agent-deck -p %s secret set %s)", key, name, profile, profile, name)
	}
	return fmt.Sprintf("%s: secret %q could not be read: %s; not set", key, name, err.Error())
}

// offloadEnvExports applies one env layer to the launch command. Without
// secrets it is offloadInlineEnv. With secrets the values only ever go into
// the private launch env file: a session whose command runs elsewhere (ssh,
// docker) or a file that cannot be written gets the non-secret statements
// and a pane warning instead. Secret values are never put in the command.
//
// It returns the loader (empty without secrets) and the apply step joined,
// for a command that is only this layer (buildRestartEnvPrefix).
// buildEnvSourceCommand uses offloadEnvExportsSplit instead and puts every
// loader in front of the whole prelude.
func (i *Instance) offloadEnvExports(kind string, e envExports, sh preludeShell) string {
	load, apply := i.offloadEnvExportsSplit(kind, e, sh)
	return joinShell(load, apply)
}

// offloadEnvExportsSplit is offloadEnvExports in two parts. load reads the
// layer's secret launch env file into the shell and deletes it; it is
// non-empty only when the layer has secrets that go through a file. apply
// sets the layer's variables and goes where the layer belongs in the
// prelude order.
//
// The two are split so the file is read and deleted before anything else in
// the prelude runs: a lower layer that is missing or fails (an env file that
// is not there, a sourced file that returns an error or exits the shell)
// stops or ends the && chain, and a delete placed at the layer's own
// position would then never run, leaving the secret on disk.
func (i *Instance) offloadEnvExportsSplit(kind string, e envExports, sh preludeShell) (load, apply string) {
	var parts []string
	for _, w := range e.warnings {
		parts = append(parts, paneWarning(w))
	}
	if len(e.secrets) == 0 {
		if e.all != "" {
			parts = append(parts, i.offloadInlineEnv(kind, e.all, sh))
		}
		return "", sh.chain(parts)
	}
	refuse := func(reason string) (string, string) {
		sessionLog.Warn("secret_env_not_applied",
			slog.String("instance_id", i.ID),
			slog.String("kind", kind),
			slog.String("reason", reason),
			slog.String("vars", strings.Join(e.secrets, ", ")))
		if e.plain != "" {
			parts = append(parts, i.offloadInlineEnv(kind, e.plain, sh))
		}
		parts = append(parts, paneWarning("secrets not applied ("+reason+"): "+strings.Join(e.secrets, ", ")))
		return "", sh.chain(parts)
	}
	switch {
	case i.IsSSH():
		return refuse("ssh session: the command runs on the remote host, store the secret there and start the session from that host's agent-deck")
	case i.IsSandboxed():
		return refuse("sandboxed session: values would have to be passed on the docker command line")
	}
	fn := secretEnvFuncName(i.ID, kind)
	path, err := writeLaunchEnvFile(i.ID, kind, sh.secretFileBody(fn, e.all))
	if err != nil {
		return refuse("could not write the private launch env file: " + err.Error())
	}
	parts = append(parts, sh.secretApply(fn))
	return sh.secretLoad(path), sh.chain(parts)
}

// secretEnvFilePrefix starts the body of every launch env file that holds
// secret values; sweepSecretLaunchEnvFiles finds them by it.
const secretEnvFilePrefix = "__agentdeck_secret_env_" //nolint:gosec // G101: file marker name, not a credential

// secretEnvFileBody is the content of a secret launch env file: it only
// defines fn, the layer's exports. Sourcing it changes no variable, so the
// loader can run first and the layer still applies at its own position.
func secretEnvFileBody(fn, exports string) string {
	return fn + "() { " + exports + "; }"
}

// secretEnvFuncName is the shell function a secret launch env file defines
// for one instance and env layer kind.
func secretEnvFuncName(instanceID, kind string) string {
	return secretEnvFilePrefix + shellIdent(instanceID) + "_" + shellIdent(kind)
}

// secretEnvLoadCommand reads a launch env file that holds secret values and
// deletes it right after, so no copy of a secret stays on disk outside the
// store once the pane has read it. The delete does not depend on the read:
// it runs when the file is missing or sourcing it fails. It is the first
// thing in the prelude (see offloadEnvExportsSplit). `command -p` finds rm
// on the default PATH. Always succeeds, so the && chain of the launch
// command continues. When the delete fails (a directory that is not
// writable) the file is emptied instead and the pane says so.
func secretEnvLoadCommand(word, path string) string {
	q := shellescape.Quote(path)
	return "{ if [ -f " + q + " ]; then " + word + " " + q + " || :; fi; " +
		"command -p rm -f -- " + q + " || { : > " + q + "; echo 'agent-deck: warning: could not delete the launch env file with secrets, emptied it instead' >&2; }; }"
}

// secretEnvApplyCommand applies a secret env layer that its loader read into
// fn. fn lives only in that shell's memory (functions are not exported to
// children). Some builders put the env prelude into one command twice: the
// later copy finds the file gone and calls fn again, so the secret is
// applied after the lower layers that copy re-ran and keeps its precedence.
// A re-run of the whole command (a tmux respawn, a systemd Restart=) finds
// neither and says so in the pane; an agent-deck start or restart writes a
// fresh file from the store. Always succeeds.
func secretEnvApplyCommand(fn string) string {
	return "{ if command -v " + fn + " >/dev/null 2>&1; then " + fn + " || :; " +
		"else echo 'agent-deck: launch env file with secrets already used (it is deleted once read), secrets not applied; restart the session from agent-deck' >&2; fi; }"
}

// shellIdent maps s to [A-Za-z0-9_] for use in a shell variable name.
func shellIdent(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			b[i] = '_'
		}
	}
	return string(b)
}
