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
}

func (e envExports) empty() bool { return e.all == "" && len(e.warnings) == 0 }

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
				continue
			}
			all = append(all, exportStatement(k, string(value)))
			plain = append(plain, unset)
			out.secrets = append(out.secrets, k+" ("+SecretRefPrefix+name+")")
			continue
		}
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
func (i *Instance) offloadEnvExports(kind string, e envExports) string {
	var parts []string
	for _, w := range e.warnings {
		parts = append(parts, paneWarning(w))
	}
	if len(e.secrets) == 0 {
		if e.all != "" {
			parts = append(parts, i.offloadInlineEnv(kind, e.all))
		}
		return strings.Join(parts, " && ")
	}
	refuse := func(reason string) string {
		sessionLog.Warn("secret_env_not_applied",
			slog.String("instance_id", i.ID),
			slog.String("kind", kind),
			slog.String("reason", reason),
			slog.String("vars", strings.Join(e.secrets, ", ")))
		if e.plain != "" {
			parts = append(parts, i.offloadInlineEnv(kind, e.plain))
		}
		parts = append(parts, paneWarning("secrets not applied ("+reason+"): "+strings.Join(e.secrets, ", ")))
		return strings.Join(parts, " && ")
	}
	switch {
	case i.IsSSH():
		return refuse("ssh session: the command runs on the remote host, store the secret there and start the session from that host's agent-deck")
	case i.IsSandboxed():
		return refuse("sandboxed session: values would have to be passed on the docker command line")
	}
	fn := secretEnvFuncName(i.ID, kind)
	path, err := writeLaunchEnvFile(i.ID, kind, fn+"() { "+e.all+"; }; "+fn)
	if err != nil {
		return refuse("could not write the private launch env file: " + err.Error())
	}
	parts = append(parts, launchEnvSourceOnceCommand(path, fn))
	return strings.Join(parts, " && ")
}

// secretEnvFuncName is the shell function a secret launch env file defines
// for one instance and env layer kind.
func secretEnvFuncName(instanceID, kind string) string {
	return "__agentdeck_secret_env_" + shellIdent(instanceID) + "_" + shellIdent(kind)
}

// launchEnvSourceOnceCommand sources a launch env file that holds secret
// values and deletes it right after, so no copy of a secret stays on disk
// outside the store once the pane has read it. The file defines fn (the
// layer's exports) and calls it. Some builders put the env prelude into one
// command twice: a later copy in the same shell finds the file gone and calls
// fn again, so the secret is applied after the lower layers that copy re-ran
// and keeps its precedence. fn lives only in that shell's memory (functions
// are not exported to children). A re-run of the whole command (a tmux
// respawn, a systemd Restart=) finds neither and says so in the pane; an
// agent-deck start or restart writes a fresh file from the store. `command
// -p` finds rm on the default PATH even when the sourced env changed PATH.
// Always succeeds, so the && chain of the launch command continues.
func launchEnvSourceOnceCommand(path, fn string) string {
	q := shellescape.Quote(path)
	return "{ if [ -f " + q + " ]; then source " + q + "; command -p rm -f -- " + q + "; " +
		"elif command -v " + fn + " >/dev/null 2>&1; then " + fn + "; " +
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
