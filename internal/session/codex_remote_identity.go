package session

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/asheshgoplani/agent-deck/internal/docker"
)

// Transfer only to a managed sandbox name, never an option or a container ID.
var codexSandboxName = regexp.MustCompile(`^agent-deck-[A-Za-z0-9_.-]+$`)

func (i *Instance) inlineSSHIdentity() bool {
	return i.IsSSH() && !i.IsSandboxed() && codexIdentityAppendMode() == CodexIdentityAppendInline
}

// RemoteCodexIdentityFile reports whether this launch needs an owner-only
// transfer. The inline compatibility setting also permits interactive SSH.
func (i *Instance) RemoteCodexIdentityFile() bool {
	return i.identityRunsElsewhere() && IsCodexCompatible(i.Tool) && i.identityInjectionEnabled() &&
		!i.inlineSSHIdentity() &&
		(len(i.InstructionsFiles) > 0 || identityAppendText() != "")
}

// Use the same user-owned path on both invocations. XDG_RUNTIME_DIR need
// not be the same on an interactive and a non-interactive SSH connection.
func (i *Instance) remoteCodexDir() string {
	if i.IsSandboxed() {
		// The root filesystem is read-only. Keep the private directory
		// directly on the container's writable /tmp tmpfs.
		return "/tmp/agent-deck-identity-" + shellescape.Quote(sanitizeInboxName(i.ID))
	}
	return `"${HOME:?}/.local/share/agent-deck/identity/"` + shellescape.Quote(sanitizeInboxName(i.ID))
}

func (i *Instance) remoteCodexExport() string {
	return "export " + IdentityFileEnv + "=" + i.remoteCodexDir() + "/" + identityFileName
}

// stageRemoteCodexIdentity runs after host validation and container setup.
// Use a separate, non-PTY stream so terminal processing cannot interpret or
// echo file contents. Never attach stderr or stdout to a diagnostic.
func (i *Instance) stageRemoteCodexIdentity(container, mode string) error {
	if !i.RemoteCodexIdentityFile() {
		// If the append file disappeared since command construction, the
		// prepared export would otherwise point to the last launch's file.
		if mode == "private" {
			return fmt.Errorf("Codex operator files changed during launch; retry")
		}
		return nil
	}
	if mode != "private" {
		return fmt.Errorf("Codex operator files changed during launch; retry")
	}
	if i.IsSSH() && i.IsSandboxed() {
		return fmt.Errorf("cannot safely stage Codex instructions across two transports")
	}
	level, _ := i.EffectiveContextLevel()
	text, _ := i.contextBlock(level, budgetFile, "")
	// Never redirect into an existing file. Check for short transfers before
	// the atomic rename, and clean up an incomplete temporary file on exit.
	const script = `set -eu; umask 077; ` +
		`IFS= read -r -d "" d; IFS= read -r -d "" size; ` +
		`case "$d" in ` +
		`.local/share/agent-deck/identity/*) id=${d#.local/share/agent-deck/identity/}; d="${HOME:?}/$d" ;; ` +
		`/tmp/agent-deck-identity-*) id=${d#/tmp/agent-deck-identity-} ;; ` +
		`*) exit 1 ;; esac; ` +
		`case "$id" in ""|.|..|*/*) exit 1 ;; esac; ` +
		`[[ $d = /* && $size =~ ^[0-9]+$ ]]; ` +
		`mkdir -p "$d"; test ! -L "$d"; test -O "$d"; chmod 700 "$d"; ` +
		`cd -P "$d"; test ! -d identity.md; tmp=$(mktemp .identity.XXXXXXXX); ` +
		`cleanup() { unlink "$tmp"; }; trap cleanup EXIT; trap "exit 1" HUP INT TERM; ` +
		`cat > "$tmp"; test "$(wc -c < "$tmp")" -eq "$size"; ` +
		`mv -f "$tmp" identity.md; trap - EXIT`
	id := sanitizeInboxName(i.ID)
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\x00") {
		return fmt.Errorf("invalid Codex identity directory")
	}
	dir := ".local/share/agent-deck/identity/" + id
	if i.IsSandboxed() {
		dir = "/tmp/agent-deck-identity-" + id
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if i.IsSSH() {
		if err := ValidateSSHHost(i.SSHHost); err != nil {
			return err
		}
		// Reuse the session connection policy, including its noninteractive
		// login and connection timeout. The remote shell sees only fixed code.
		const receiver = "bash -c '" + script + "'"
		args := append(sessionSSHConnOpts(), "-T", "--", i.SSHHost, receiver)
		cmd = exec.CommandContext(ctx, "ssh", args...)
	} else {
		// Bind the transfer to this session even if another managed name was supplied.
		name := docker.GenerateName(i.ID, i.Title)
		if name != container || !codexSandboxName.MatchString(name) {
			return fmt.Errorf("invalid container for Codex identity")
		}
		cmd = exec.CommandContext(ctx, "docker", "exec", "-i", name, "bash", "-c", script)
	}
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s\x00%d\x00", dir, len(text)) + text)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if i.IsSSH() && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 255 {
			return fmt.Errorf(`private Codex instruction transfer failed (SSH exit 255): host unreachable or login failed. Check connectivity first. For a reachable host, verify the host key and use a key or agent to connect without a prompt. Only if interactive login is required, set launch.codex_identity_append = "inline" to allow prompts and expose instructions in the remote process list`)
		}
		return fmt.Errorf("transfer private Codex identity: %w", err)
	}
	return nil
}
