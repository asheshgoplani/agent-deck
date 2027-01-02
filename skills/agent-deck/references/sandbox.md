# Docker Sandbox: Quick Reference

## Overview

Docker sandboxing runs your AI coding agents (Claude Code, OpenCode, Codex CLI, Gemini CLI) inside isolated Docker containers while maintaining access to your project files and credentials.

**Key Features:**
- One container per session
- Shared authentication across containers (no re-auth needed)
- Automatic container lifecycle management
- Full project access via volume mounts

## CLI vs TUI Behavior

| Feature | CLI | TUI |
|---------|-----|-----|
| Enable sandbox | `--sandbox` flag | Checkbox toggle |
| Custom image | `--sandbox-image <image>` | Not supported |
| Container cleanup | Automatic on remove | Automatic on remove |
| Settings | `$XDG_CONFIG_HOME/agent-deck/config.toml` | `S` (Settings panel) |

## One-Liner Commands

```bash
# Create sandboxed session
agent-deck add --sandbox .

# Create sandboxed session with custom image
agent-deck add --sandbox-image myregistry/custom:v1 .

# Sandboxed scratch session in a dated experiment folder
# (argument is an experiment NAME, not a prompt — see Scratch Sessions in session-workflows.md)
agent-deck try auth-refactor --sandbox

# Remove session (auto-cleans container)
agent-deck remove <session>   # add --force while it is still running
```

**Note:** The TUI sandbox checkbox is always visible. Docker availability is checked at session start time — if Docker is not installed or the daemon is not running, the session will report an error.

## Precedence

CLI flags take priority over config file defaults:

| Setting | CLI Flag | Config Key | Default |
|---------|----------|------------|---------|
| Enable sandbox | `--sandbox` | `docker.default_enabled` | `false` |
| Sandbox image | `--sandbox-image` | `docker.default_image` | `""` (built-in) |

## Default Configuration

```toml
[docker]
default_enabled = false
default_image = ""
auto_cleanup = true
seed_credentials_from_keychain = false
cpu_limit = ""
memory_limit = ""
mount_ssh = false
environment = []
group_add = []
volume_ignores = []
```

## Configuration Options

| Option | Default | Description |
|--------|---------|-------------|
| `default_enabled` | `false` | Pre-check sandbox for new sessions |
| `default_image` | `""` | Docker image (empty uses built-in `agent-deck-sandbox:latest`) |
| `auto_cleanup` | `true` | Remove containers when sessions are killed |
| `seed_credentials_from_keychain` | `false` | macOS: copy the Keychain Claude token into a new sandbox once (forks the host login) |
| `cpu_limit` | `""` | CPU limit (e.g. `"2.0"`) |
| `memory_limit` | `""` | Memory limit (e.g. `"4g"`) |
| `mount_ssh` | `false` | Mount `~/.ssh/` read-only into containers |
| `environment` | `[]` | Host env var names to pass into containers |
| `group_add` | `[]` | Supplementary groups for new sandboxes, one Docker `--group-add` per entry. Use numeric GID strings such as `["2000"]` for host shares. Docker resolves names inside the image. |
| `volume_ignores` | `[]` | Directories to exclude from project mount |

See the full [Configuration Reference](config-reference.md) for details.

## Shared group permissions

Agent Deck passes your host UID and primary GID to Docker. It does not
automatically forward supplementary groups. For a shared cache that grants
write access to group `shared`, run `getent group shared` on the Linux host.
If the third field is `2000`, add this setting to your existing Docker section.

```toml
[docker]
group_add = ["2000"]
```

Quote numeric IDs. A group name can map to a different GID in the image,
and a missing name can prevent the sandbox from starting. With rootless
Docker or user namespace remapping, container GIDs may map to different
host GIDs.

Recreate the container after adding or removing groups. Restarting the
same container keeps its original groups. Run `docker exec <container> id -G`
to verify the result.

Docker does not check your host group membership. Each listed group applies
to every new sandbox using this configuration and can grant access across
all its mounts. List only the groups needed. Read-only mounts stay read-only.
Group membership alone does not ensure that new files are group-writable.
For a shared cache, check the directory's group inheritance and file creation
permissions as well.

## Volume Mounts

Multi-repository sandboxes mount each repository under `/workspace/<name>`. Repeated repository names receive suffixes such as `-1`. Each repository, extra volume and ignored directory needs a distinct destination after path normalization. If two mounts resolve to the same destination, sandbox creation stops before `docker create`. Choose a different destination or remove the conflicting entry.

Docker uses colons to separate the fields of a volume argument. Avoid colons anywhere in a bind mount's source or destination, including parent directories and the resolved paths of extra volumes.

### Automatic Mounts

| Host Path | Container Path | Mode | Purpose |
|-----------|----------------|------|---------|
| Project directory | `/workspace` | RW | Your code |

## Shared Sandbox Directories

Agent Deck automatically shares your host tool credentials with sandboxed containers so agents can authenticate without re-login. This works for all supported tools: Claude Code, Codex, Gemini, and OpenCode.

For each tool whose host config directory exists (e.g. `~/.claude/`, `~/.codex/`, `~/.gemini/`, `~/.local/share/opencode/`, `~/.local/state/opencode/`, `~/.config/opencode/`), Agent Deck syncs credential files into a **shared sandbox directory** and bind-mounts it into containers:

1. On every session start, host config files are synced into `~/<tool>/sandbox/`.
2. **Seed files** (e.g. onboarding flags) use write-once semantics — they are only written if absent, preserving any state accumulated by the container.
3. The sandbox directory is mounted read-write into the container at the expected path.
4. The container can read credentials and write runtime state freely without affecting your host config.
5. Tools whose config directory doesn't exist on the host are simply skipped.

### What gets synced

- **Top-level files** from each tool's config directory (auth tokens, credentials, config files). Subdirectories are skipped by default to keep the sandbox small.
- **Specific subdirectories** listed per tool (e.g. Claude Code's `plugins/` and `skills/` are copied recursively so extensions work inside the container).
- **Seed files** where needed (e.g. Claude Code gets a minimal `hasCompletedOnboarding` flag to skip the first-run wizard). These are only written once — container modifications are preserved across restarts.

### Platform-specific authentication

- **Linux:** Credential files (e.g. `.credentials.json`) live directly in the tool's config directory and are synced automatically.
- **macOS:** Claude Code stores its OAuth login in the macOS Keychain, and a Keychain entry cannot be shared into a Linux container. Agent Deck does **not** copy it (see the single-owner rule below). Instead the sandbox keeps a login of its own: on the first sandbox session Claude prompts for `/login` inside the container, and the resulting `~/.claude/sandbox/.credentials.json` is reused by every later sandbox session. For unattended hosts, pass a non-rotating `claude setup-token` credential as `CLAUDE_CODE_OAUTH_TOKEN` via the `environment` config, or an `ANTHROPIC_API_KEY`. Other Keychain-backed tools are not extracted either; pass their API keys via `environment`.

#### Single-owner rule for OAuth tokens (macOS)

Claude's OAuth refresh token is single-use and rotates on every refresh. Every copy of it starts a competing refresh chain, and whichever copy refreshes first invalidates the other, which is how a sandbox used to log the host out (the recurring `/login` prompt, #2153). Agent Deck therefore treats each token as having exactly one owner:

- The Keychain entry belongs to the host's Claude Code and is never copied by default.
- `~/.claude/sandbox/.credentials.json` belongs to the containers. It is created by `/login` inside the sandbox, is never overwritten by a session start, and is kept across session teardown.
- `seed_credentials_from_keychain = true` is the opt-in exception: a sandbox with no `.credentials.json` is seeded **once** from the Keychain, which forks the host chain exactly once (the host may need to log in again afterwards; the log says so). The seed never overwrites an existing sandbox credential, two racing session starts cannot replace each other's copy, and the file is never re-seeded while it exists.

Consequences: containers share one refresh chain among themselves, separate from the host's, so re-authenticating on the host does not reach running or future sandboxes. If the sandbox login stops working (revoked, or expired unused), delete `~/.claude/sandbox/.credentials.json` and run `/login` in the next sandbox session. Several containers refreshing the shared sandbox chain at the same time are not serialised by Agent Deck; a `setup-token` credential via `environment` is the race-free option.

### Sandbox refresh

Sandbox directories are refreshed every time a session starts (not just on first creation). If you update config files on the host, the next session start picks up the changes. Container-written files (including modified seed files) are preserved across refreshes, and so is the sandbox's own `.credentials.json` (see the single-owner rule above): host re-authentication does not replace it.

### Sandbox directory location

Each tool's sandbox directory lives inside that tool's own config directory:

```
~/.claude/sandbox/                 # Claude Code sandbox
~/.codex/sandbox/                  # Codex sandbox
~/.gemini/sandbox/                 # Gemini sandbox
~/.local/share/opencode/sandbox/   # OpenCode sandbox
~/.local/state/opencode/sandbox/   # OpenCode state sandbox
~/.config/opencode/sandbox/        # OpenCode config sandbox
```

These directories persist on the host and are shared across all containers. Deleting a tool's config directory (e.g. `rm -rf ~/.codex/`) removes everything related to that tool, including its sandbox directory. The `sandbox/` subdirectories are safe to delete manually if you want to reset state.

## Container Naming

Containers are named: `agent-deck-{session_title}-{session_id_first_8_chars}`

The session title is sanitized for Docker (special characters stripped, spaces become hyphens, truncated to 30 chars). If the title is empty, only the ID prefix is used.

Example: `agent-deck-my-refactor-a1b2c3d4`

## How It Works

1. **Session Creation:** When you create a sandboxed session, Agent Deck records the sandbox configuration.
2. **Container Start:** When the session starts, Agent Deck syncs host tool configs into shared sandbox directories and creates/starts the Docker container with bind mounts.
3. **tmux + docker exec:** The host tmux session runs `docker exec -it <container> <tool>` (claude, opencode, codex, or gemini).
4. **Container Shell:** Press `E` on a sandboxed session to exec a shell inside the container.
5. **Cleanup:** When you remove the session, the container is automatically deleted. Sandbox directories persist for reuse.

## Environment Variables

These terminal-related variables are always passed through for proper UI/theming:
- `TERM`, `COLORTERM`, `FORCE_COLOR`, `NO_COLOR`, `COLORFGBG`

Pass additional variables (like API keys) through to containers by adding them to config:

```toml
[docker]
environment = ["ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY"]
```

These variables are read from your host environment and passed to containers (in addition to the terminal defaults above).

## Custom Docker Images

The default sandbox image (`agent-deck-sandbox:latest`) includes the supported AI tools and basic development utilities. For projects requiring additional dependencies, extend the base image.

### Create a Dockerfile

```dockerfile
FROM agent-deck-sandbox:latest

# Example: Add Python for a data science project
RUN apt-get update && apt-get install -y \
    python3 \
    python3-pip \
    python3-venv \
    && rm -rf /var/lib/apt/lists/*
```

An image with a different base than the default one needs a `/root` that a non-root user can enter: add `RUN chmod 755 /root`. Many base images ship it with mode `0700`. The session then starts, but the tool cannot use its settings.

### Build and configure

```bash
# Build locally
docker build -t my-sandbox:latest .
```

```toml
# Set as default in $XDG_CONFIG_HOME/agent-deck/config.toml (default ~/.config/agent-deck/config.toml)
[docker]
default_image = "my-sandbox:latest"
```

Or use per-session via CLI:

```bash
agent-deck add --sandbox-image my-sandbox:latest .
```

## Security Model

Sandboxed containers are hardened to limit the blast radius of agent actions:

- **No capabilities:** Containers start with `--cap-drop=ALL`, removing all Linux capabilities (no `chown`, `net_raw`, `sys_admin`, etc.).
- **No privilege escalation:** `--security-opt=no-new-privileges` prevents processes from gaining additional privileges via setuid binaries or similar mechanisms.
- **Read-only filesystem:** The root filesystem is mounted read-only (`--read-only`). Only `/tmp`, `/var/tmp`, and tool cache directories are writable via tmpfs mounts.
- **Process limit:** `--pids-limit=4096` prevents fork bombs from consuming host resources.
- **No Docker socket:** The Docker socket is never mounted, so agents cannot control the host Docker daemon.
- **Docker access on the host:** These limits apply to the tools in the container. Anyone who can run Docker commands on the host can open a root shell in a container (`docker exec --user 0`) and reach the files mounted there.
- **Volume restrictions:** User-configured extra volumes are validated against blocked lists. Host paths are resolved through symlinks before checking, preventing symlink-based bypass. Paths like `/etc`, `/proc`, `/sys`, the Docker socket, and home-relative secret directories (`.gnupg`, `.aws`, `.azure`, `.config`) are rejected.
- **Symlink boundary enforcement:** When syncing host config files into the sandbox, symlinks that resolve outside the source directory are rejected to prevent credential exfiltration.
- **Credential storage:** On macOS the sandbox's own `.credentials.json` (from `/login` inside the sandbox, or the opt-in Keychain seed) is kept in `~/.claude/sandbox/` with mode `0600` inside a `0700` directory, the same on-disk layout Claude Code uses on Linux. It is not deleted on session end; the sandbox is its only owner (#2153).

## Troubleshooting

### Container killed due to memory (OOM)

**Symptoms:** Your sandboxed session exits unexpectedly, the container disappears, or you see "Killed" in the output.

**Cause:** On macOS, Docker runs inside a Linux VM with a fixed memory ceiling. Docker Desktop defaults to 2 GB for the entire VM.

**Fix:**

1. Increase Docker Desktop VM memory: **Settings > Resources > Advanced**, increase the **Memory** slider (8 GB+ recommended).

2. Set a per-container memory limit in config:

   ```toml
   [docker]
   memory_limit = "8g"
   ```

3. Verify: `docker stats --no-stream` — check the `MEM LIMIT` column.

### Resetting sandbox state

If you need to reset the shared sandbox directories (e.g. to clear stale credentials), delete them manually:

```bash
rm -rf ~/.claude/sandbox/
rm -rf ~/.codex/sandbox/
rm -rf ~/.gemini/sandbox/
rm -rf ~/.local/share/opencode/sandbox/
rm -rf ~/.local/state/opencode/sandbox/
rm -rf ~/.config/opencode/sandbox/
```

They will be re-created automatically on the next session start.
