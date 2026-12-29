package session

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/asheshgoplani/agent-deck/internal/sshcontrol"
)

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
func (i *Instance) stageRemoteCodexIdentity(container, launch string) error {
	if !i.RemoteCodexIdentityFile() {
		// If the append file disappeared since command construction, the
		// prepared export would otherwise point to the last launch's file.
		if i.identityRunsElsewhere() && IsCodexCompatible(i.Tool) && strings.Contains(launch, i.remoteCodexExport()) {
			return fmt.Errorf("Codex operator files changed during launch; retry")
		}
		return nil
	}
	if strings.Contains(launch, identityShellVar+"=$(printf ") {
		return fmt.Errorf("Codex operator files changed during launch; retry")
	}
	if i.IsSSH() && i.IsSandboxed() {
		return fmt.Errorf("cannot safely stage Codex instructions across two transports")
	}
	level, _ := i.EffectiveContextLevel()
	text, _ := i.contextBlock(level, budgetFile, "")
	// Never redirect into an existing file. Check for short transfers before
	// the atomic rename, and clean up an incomplete temporary file on exit.
	script := fmt.Sprintf(`set -eu; umask 077; d=%s; [[ $d = /* ]]; `+
		`mkdir -p "$d"; test ! -L "$d"; test -O "$d"; chmod 700 "$d"; `+
		`cd -P "$d"; test ! -d identity.md; tmp=$(mktemp .identity.XXXXXXXX); `+
		`trap 'unlink "$tmp"' EXIT; cat > "$tmp"; test "$(wc -c < "$tmp")" -eq %d; `+
		`mv -f "$tmp" identity.md; trap - EXIT`, i.remoteCodexDir(), len(text))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if i.IsSSH() {
		if err := ValidateSSHHost(i.SSHHost); err != nil {
			return err
		}
		cmd = exec.CommandContext(ctx, "ssh", "-T", "-o", "BatchMode=yes", "-o", "ControlMaster=auto", "-o", "ControlPath="+sshcontrol.ControlPath(), "-o", "ControlPersist=600", "--", i.SSHHost, "bash -c "+shellescape.Quote(script)) //nolint:gosec // G204: ValidateSSHHost and -- protect the host argument, the script is quoted and text travels on stdin.
	} else {
		if container == "" {
			return fmt.Errorf("no container for Codex identity")
		}
		cmd = exec.CommandContext(ctx, "docker", "exec", "-i", container, "bash", "-c", script) //nolint:gosec // G702: docker.GenerateName supplies one prefixed argument, the script quotes the session path and receives text on stdin.
	}
	cmd.Stdin = strings.NewReader(text)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if i.IsSSH() && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 255 {
			return fmt.Errorf(`private Codex instruction transfer failed (SSH exit 255): SSH must connect without a prompt. Verify the host key and use a key or agent, or set launch.codex_identity_append = "inline" to allow prompts and expose instructions in the remote process list`)
		}
		return fmt.Errorf("transfer private Codex identity: %w", err)
	}
	return nil
}
