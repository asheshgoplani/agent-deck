package docker

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// containerHome is the home directory inside the container.
	// Tools are installed here at build time (e.g. /root/.local/bin/claude).
	// The container runs as the host user (--user uid:gid), not root —
	// /root is chmod 755 in the Dockerfile to allow traversal.
	containerHome = "/root"

	// containerNamePrefix is the expected prefix for managed containers.
	containerNamePrefix = "agent-deck-"

	// containerWorkDir is the workspace inside the container.
	containerWorkDir = "/workspace"

	// defaultImage is the sandbox image when none is specified.
	// Uses :latest because this is a locally-built image (docker build -t agent-deck-sandbox sandbox/).
	// Users who want reproducibility can pin a custom image via config (sandbox_image = "myimage:v1.2").
	defaultImage = "agent-deck-sandbox:latest"
)

// ContainerWorkDir returns the workspace path inside sandbox containers.
func ContainerWorkDir() string {
	return containerWorkDir
}

// claudeHomeSeed is the ~/.claude.json seeded into sandbox containers.
// Beyond global onboarding, it pre-trusts /workspace (the sandbox project
// mount): Claude Code discovers project-scope plugins (.claude/skills
// entries with .claude-plugin/plugin.json) only when the project dir is
// trusted at session startup — trust accepted interactively mid-session
// does not retroactively load plugins or register their hooks, and this
// seed is rewritten on every session start, wiping any in-container
// acceptance. Pre-trusting also lets sandbox sessions start unattended
// (no trust prompt). hasTrustDialogAccepted is the load-bearing key — it
// gates project-scope plugin discovery and the trust prompt, mirroring
// PreAcceptClaudeTrust; the two onboarding flags additionally suppress the
// first-run project-onboarding prompt for a fully unattended start.
// Worktree sessions running in a /workspace subdirectory still key trust by
// their own cwd and are not covered.
const claudeHomeSeed = `{"hasCompletedOnboarding":true,"projects":{"/workspace":{"hasTrustDialogAccepted":true,"hasCompletedProjectOnboarding":true,"projectOnboardingSeenCount":1}}}`

// agentConfigMounts defines all tool config directories and how they are handled.
// Adding a new tool requires only a new entry here — no code changes needed.
var agentConfigMounts = []AgentConfigMount{
	{
		hostRel:         ".claude",
		containerSuffix: ".claude",
		skipEntries:     []string{"sandbox", "projects", ".home-seeds"},
		copyDirs:        []string{"plugins", "skills"},
		homeSeedFiles:   map[string]string{".claude.json": claudeHomeSeed},
		preserveFiles:   []string{".credentials.json", "statsig_user_id"},
		keychainCredential: &keychainEntry{
			service:  "Claude Code-credentials",
			filename: ".credentials.json",
		},
	},
	{
		hostRel:         ".local/share/opencode",
		containerSuffix: ".local/share/opencode",
		skipEntries:     []string{"sandbox"},
	},
	{
		hostRel:         ".local/state/opencode",
		containerSuffix: ".local/state/opencode",
		skipEntries:     []string{"sandbox"},
	},
	{
		hostRel:         ".config/opencode",
		containerSuffix: ".config/opencode",
		skipEntries:     []string{"sandbox"},
	},
	{
		hostRel:         ".codex",
		containerSuffix: ".codex",
		skipEntries:     []string{"sandbox"},
	},
	{
		hostRel:         ".gemini",
		containerSuffix: ".gemini",
		skipEntries:     []string{"sandbox"},
	},
}

// Mount path blocklists — prevent accidental exposure of sensitive host and container paths.
// The agent inside the container has full shell access by design; these blocklists protect
// against misconfiguration (e.g. mounting /etc or the Docker socket), not against the agent itself.

// blockedContainerPaths are exact container paths that must not be overwritten by user mounts.
var blockedContainerPaths = []string{
	"/",
	"/root",
	"/root/.ssh",
}

// blockedContainerPrefixes are container path prefixes that must not be overwritten.
// Covers system, binary, and library directories to prevent subverting tool execution.
var blockedContainerPrefixes = []string{
	"/bin",
	"/etc",
	"/lib",
	"/lib64",
	"/proc",
	"/sbin",
	"/sys",
	"/usr",
}

// blockedHostPaths are host paths that must never be mounted into sandbox containers.
var blockedHostPaths = []string{
	"/var/run/docker.sock",
	"/run/docker.sock",
}

// blockedHostPrefixes are host path prefixes that must never be mounted.
// Blocking these prevents accidental exposure of system config and kernel interfaces.
// Includes /private/etc because macOS resolves /etc → /private/etc via symlinks.
// /var is intentionally excluded — the Docker socket (/var/run/docker.sock) is blocked
// by exact match in blockedHostPaths, and /var/folders is the macOS temp directory.
var blockedHostPrefixes = []string{
	"/etc",
	"/private/etc",
	"/proc",
	"/sys",
}

// blockedHomeDirs lists secret directory names relative to the user's home.
var blockedHomeDirs = []string{
	".gnupg",
	".aws",
	".azure",
	".config",
}

// keychainEntry describes a macOS Keychain credential to extract.
type keychainEntry struct {
	// service is the Keychain service name (e.g. "Claude Code-credentials").
	service string
	// filename is the target filename inside the sandbox (e.g. ".credentials.json").
	filename string
}

// VolumeMount represents a single bind mount.
type VolumeMount struct {
	hostPath      string
	containerPath string
	readOnly      bool
	// content is what agent-deck wrote to a home seed file (see VerifyHomeSeeds).
	content string
}

// ContainerConfig holds settings for container creation.
// All fields are unexported to enforce construction via NewContainerConfig and the
// options pattern (WithGitConfig, WithSSH, etc.), preventing partially initialized configs.
type ContainerConfig struct {
	// workingDir inside the container.
	workingDir string

	// containerHome is the home directory inside the container (default: /root).
	// Set it for non-root images.
	containerHome string

	// Multi-repo sessions reserve /workspace for the collection of repos.
	multiRepo bool
	// Options cannot return errors. Preserve invalid names until Create.
	mountErr error

	// volumes are bind mounts (host path → container path).
	volumes []VolumeMount

	// anonymousVolumes are container-only paths (e.g. /workspace/node_modules).
	anonymousVolumes []string

	// environment variables to set in the container.
	environment map[string]string

	// cpuLimit is the CPU quota (e.g. "2.0").
	cpuLimit string

	// memoryLimit is the memory cap (e.g. "4g").
	memoryLimit string
}

// ContainerConfigOption customizes a ContainerConfig during NewContainerConfig.
type ContainerConfigOption func(*ContainerConfig)

// AgentConfigMount declares how a tool's config directory is synced into sandbox containers.
type AgentConfigMount struct {
	// hostRel is the path relative to home (e.g. ".claude").
	hostRel string
	// containerSuffix is the path relative to container home (e.g. ".claude").
	containerSuffix string
	// skipEntries are top-level entry names to skip when copying (not recursive).
	// Only exact matches on direct children of the host dir are excluded.
	skipEntries []string
	// copyDirs are directories to recursively copy into the sandbox.
	copyDirs []string
	// seedFiles are files written only if absent (write-once) to preserve container state (name → content).
	seedFiles map[string]string
	// homeSeedFiles are files to seed at the container home level, outside the config dir (name → content).
	homeSeedFiles map[string]string
	// preserveFiles are filenames that should not be overwritten if they already exist in the sandbox.
	// Unlike seedFiles (which write initial content), preserveFiles protect container-generated state
	// from being overwritten by host-to-sandbox copies (e.g. credentials, history).
	preserveFiles []string
	// keychainCredential is a macOS Keychain credential to extract (nil on Linux).
	keychainCredential *keychainEntry
}

// WithAgentConfigs adds bind mounts from sandbox sync results.
func WithAgentConfigs(bindMounts []VolumeMount, homeMounts []VolumeMount) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		cfg.volumes = append(cfg.volumes, bindMounts...)
		cfg.volumes = append(cfg.volumes, homeMounts...)
	}
}

// DefaultImage returns the default sandbox image name.
func DefaultImage() string {
	return defaultImage
}

// IsManagedContainer returns true if the name matches the agent-deck naming convention.
func IsManagedContainer(name string) bool {
	return len(name) > len(containerNamePrefix) && strings.HasPrefix(name, containerNamePrefix)
}

// WithGitConfig mounts the host gitconfig file read-only inside the container.
func WithGitConfig(path string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if path == "" {
			return
		}
		cfg.volumes = append(cfg.volumes, VolumeMount{
			hostPath:      path,
			containerPath: cfg.containerHome + "/.gitconfig",
			readOnly:      true,
		})
	}
}

// WithHooksDir mounts a PER-INSTANCE host hooks directory at the container's
// default agent-deck hooks path (read-write). hostDir must be the scoped
// per-instance subdir (…/hooks/sandbox/<instanceID>), NOT the global fleet-wide
// hooks dir.
//
// The in-container `agent-deck hook-handler` resolves its hooks dir under $HOME,
// which sits on the read-only sandbox rootfs — without this bridge its status
// writes fail silently and the host watcher/notifier stays blind to sandboxed
// sessions.
//
// Security rests on THREE independent properties, not just the mount scope:
//   - Scope-bound WRITE (here): only this instance's own subdir is mounted, so a
//     compromised container can read/write files ONLY inside …/hooks/sandbox/
//     <instanceID>/. The global fleet-wide hooks dir — holding every sibling
//     session's and the conductor's <id>.json — is NEVER mounted, so siblings'
//     status, IDs, summaries and transcript paths are unreadable.
//   - Scope-bound ATTRIBUTION (host StatusFileWatcher): a container can still
//     NAME a file inside its own subdir after a victim (…/sandbox/<self>/
//     <victim>.json). The host watcher therefore keys a scoped file by its
//     OWNING SUBDIR and ingests only <subdir>.json, ignoring any foreign-named
//     file — so a container cannot forge a sibling's terminal transition or
//     inject a done_summary into the conductor by mis-naming a file it writes.
//   - No-follow + size-bounded READ (host StatusFileWatcher / transition daemon):
//     because the subdir is container-writable, a container could make its own
//     <id>.json a SYMLINK (its legit name, so attribution passes) pointing at a
//     sibling/host file or /dev/zero, or write a huge real <id>.json. All host
//     reads use O_NOFOLLOW + a size cap (and Lstat the scoped path), so a
//     symlinked status file is neither followed (no host-file disclosure) nor a
//     DoS vector, and a giant file cannot OOM the shared notify-daemon.
//
// Read-write is safe under this scoping: the only status file the container can
// both write AND have attributed back to it is its own <instanceID>.json, and
// even that is read no-follow and size-bounded.
func WithHooksDir(hostDir string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if hostDir == "" {
			return
		}
		cfg.volumes = append(cfg.volumes, VolumeMount{
			hostPath:      hostDir,
			containerPath: cfg.containerHome + "/.local/share/agent-deck/hooks",
		})
	}
}

// WithSSH mounts the host ~/.ssh directory read-only inside the container.
func WithSSH(path string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if path == "" {
			return
		}
		cfg.volumes = append(cfg.volumes, VolumeMount{
			hostPath:      path,
			containerPath: cfg.containerHome + "/.ssh",
			readOnly:      true,
		})
	}
}

// WithVolumeIgnores converts directory names into anonymous volumes at /workspace/<dir>.
// This prevents large host directories (e.g. node_modules) from syncing into the container.
// Entries containing path separators or ".." are rejected to prevent path traversal.
func WithVolumeIgnores(dirs []string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		for _, dir := range dirs {
			if !validMountDir(dir) || strings.Contains(dir, "..") {
				cfg.mountErr = errors.Join(cfg.mountErr, fmt.Errorf("invalid volume ignore directory %q", dir))
				continue
			}
			cfg.anonymousVolumes = append(cfg.anonymousVolumes, filepath.Join(containerWorkDir, dir))
		}
	}
}

// WithExtraVolumes adds user-configured read-write bind mounts (host → container path).
// Both paths must be absolute. Host paths are resolved through EvalSymlinks to
// prevent symlink-based blocklist bypass (e.g. /home/user/link → /var/run/docker.sock).
// Host paths in blockedHostPaths and blockedHostPrefixes are rejected.
// A resolved host path whose basename matches an entry in blockedHomeDirs
// is rejected anywhere. Each listed directory under the user's home and its
// descendants are blocked at both the original path and the resolved target.
// Container paths in blockedContainerPaths and blockedContainerPrefixes
// are rejected to prevent overwriting critical paths.
// WithExtraVolumes logs a warning and skips mappings rejected by validateExtraVolume.
// Duplicate destinations and colons in the final mount paths prevent container creation.
func WithExtraVolumes(volumes map[string]string) ContainerConfigOption {
	return extraVolumesOption(volumes, false)
}

// WithExtraROVolumes adds user-configured read-only bind mounts (host → container
// path). It uses the same validation as WithExtraVolumes. The :ro flag prevents
// writes through this mount but still allows the agent to read its contents.
//
// Read-only protects the mount at the target path, not the files behind it: if
// the same files are also reachable through another writable mount (the /workspace
// project mount, or an extra_volumes entry covering the same path, a parent, or a
// child), they remain writable through that other mount.
//
// WithExtraROVolumes records each rejection on the ContainerConfig so Create
// refuses to start the container. Skipping a read-only mount could leave the
// target writable through the underlying project mount.
func WithExtraROVolumes(volumes map[string]string) ContainerConfigOption {
	return extraVolumesOption(volumes, true)
}

func extraVolumesOption(volumes map[string]string, readOnly bool) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		var rejections []string
		for host, container := range volumes {
			resolvedHost, containerClean, reason := validateExtraVolume(host, container)
			if reason != "" {
				if readOnly {
					rejections = append(rejections, fmt.Sprintf("%s -> %s: %s", host, container, reason))
				} else {
					slog.Warn("Skipping extra volume", "host", host, "container", container, "reason", reason)
				}
				continue
			}
			cfg.volumes = append(cfg.volumes, VolumeMount{
				hostPath:      resolvedHost,
				containerPath: containerClean,
				readOnly:      readOnly,
			})
		}
		if len(rejections) > 0 {
			cfg.mountErr = errors.Join(cfg.mountErr, fmt.Errorf(
				"read-only extra volume mount rejected, fix the path: %s",
				strings.Join(rejections, "; ")))
		}
	}
}

func isBlockedHomePath(cleanHost, resolved string) bool {
	// Block these basenames anywhere, and descendants of the home roots and their targets.
	if slices.Contains(blockedHomeDirs, filepath.Base(resolved)) {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	for _, dir := range blockedHomeDirs {
		root := filepath.Join(home, dir)
		if isBlockedPrefix(cleanHost, []string{root}) {
			return true
		}
		// The secret directory itself may link outside the home directory.
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err == nil && isBlockedPrefix(resolved, []string{resolvedRoot}) {
			return true
		}
	}
	return false
}

// validateExtraVolume validates one user-configured bind mount (host → container).
// It returns the EvalSymlinks-resolved host path and the cleaned container path to
// mount, or a non-empty rejectReason explaining why the mount was refused: an empty
// host or container path, a relative path, an unresolvable symlink, or a host or
// container blocklist hit. It is pure: it does not touch the ContainerConfig or log.
//
// Both the original cleaned path and the symlink-resolved path are checked against
// the host blocklists. On macOS, EvalSymlinks resolves /etc → /private/etc and
// /var → /private/var, so checking only the resolved path would miss the blocklist;
// checking both catches a bypass in either direction.
func validateExtraVolume(host, container string) (resolvedHost, containerClean, rejectReason string) {
	if host == "" || container == "" {
		return "", "", "empty host or container path"
	}
	cleanHost := filepath.Clean(host)
	if !filepath.IsAbs(cleanHost) {
		return "", "", "host path is not absolute"
	}
	resolved, err := filepath.EvalSymlinks(cleanHost)
	if err != nil {
		return "", "", fmt.Sprintf("cannot resolve symlink: %v", err)
	}
	cleanContainer := filepath.Clean(container)
	if !filepath.IsAbs(cleanContainer) {
		return "", "", "container path is not absolute"
	}
	if slices.Contains(blockedHostPaths, cleanHost) || slices.Contains(blockedHostPaths, resolved) {
		return "", "", "host path is blocklisted"
	}
	if isBlockedPrefix(cleanHost, blockedHostPrefixes) || isBlockedPrefix(resolved, blockedHostPrefixes) {
		return "", "", "host path is under a blocklisted prefix"
	}
	if isBlockedHomePath(cleanHost, resolved) {
		return "", "", "host path is a home-relative secret directory"
	}
	if slices.Contains(blockedContainerPaths, cleanContainer) {
		return "", "", "container path is blocklisted"
	}
	if isBlockedPrefix(cleanContainer, blockedContainerPrefixes) {
		return "", "", "container path is under a blocklisted prefix"
	}
	return resolved, cleanContainer, ""
}

// MultiRepoMount maps a host repo path to its unique directory name and mount
// point under /workspace.
type MultiRepoMount struct {
	HostPath      string
	DirName       string
	ContainerPath string
}

// MultiRepoMounts assigns each host repo path a unique directory name under
// /workspace, appending -1, -2, ... as needed so generated names never collide
// with another repo's basename or an already-assigned suffix.
func MultiRepoMounts(paths []string) []MultiRepoMount {
	mounts := make([]MultiRepoMount, 0, len(paths))
	used := make(map[string]bool, len(paths))
	for _, p := range paths {
		base := filepath.Base(p)
		dirname := base
		for n := 1; used[dirname]; n++ {
			dirname = fmt.Sprintf("%s-%d", base, n)
		}
		used[dirname] = true
		mounts = append(mounts, MultiRepoMount{
			HostPath:      p,
			DirName:       dirname,
			ContainerPath: filepath.Join(containerWorkDir, dirname),
		})
	}
	return mounts
}

// WithMultiRepoPaths replaces the default single-project mount with one mount per
// project path, each under /workspace/<dirname>. The container working directory
// is set to /workspace so the agent can navigate between repos.
func WithMultiRepoPaths(paths []string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		cfg.multiRepo = true
		for _, m := range MultiRepoMounts(paths) {
			if !validMountDir(filepath.Base(m.HostPath)) {
				cfg.mountErr = errors.Join(
					cfg.mountErr,
					fmt.Errorf(
						"invalid repository mount directory %q",
						filepath.Base(m.HostPath),
					),
				)
				return
			}
			cfg.volumes = append(cfg.volumes, VolumeMount{
				hostPath:      m.HostPath,
				containerPath: m.ContainerPath,
			})
		}
		cfg.workingDir = containerWorkDir
	}
}

// A name must represent one child of /workspace in Docker's -v syntax.
func validMountDir(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:")
}

// Check the final set, independent of option order. Nested mounts are valid
// (for example an ignored directory under the project), equal targets are not.
func (cfg *ContainerConfig) validateMounts() error {
	if cfg.mountErr != nil {
		return cfg.mountErr
	}
	// Create also mounts these four tmpfs destinations.
	used := map[string]bool{"/tmp": true, "/var/tmp": true, "/root/.npm": true, "/root/.cache": true, containerWorkDir: cfg.multiRepo}
	add := func(dest string) error {
		dest = filepath.Clean(dest)
		if strings.Contains(dest, ":") {
			return fmt.Errorf("invalid mount destination %q", dest)
		}
		if used[dest] {
			return fmt.Errorf("duplicate mount destination %q", dest)
		}
		used[dest] = true
		return nil
	}
	for _, v := range cfg.volumes {
		// Docker splits -v on colons. Check the entire source as emitted,
		// including parent directories and any resolved symlink target.
		if strings.Contains(v.hostPath, ":") {
			return fmt.Errorf("invalid mount source %q: path contains a colon", v.hostPath)
		}
		if err := add(v.containerPath); err != nil {
			return err
		}
	}
	for _, dest := range cfg.anonymousVolumes {
		if err := add(dest); err != nil {
			return err
		}
	}
	return nil
}

// isBlockedPrefix returns true if path equals or is a child of any blocked prefix.
func isBlockedPrefix(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// WithCPULimit sets the CPU quota for the container (e.g. "2.0").
func WithCPULimit(limit string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if limit != "" {
			cfg.cpuLimit = limit
		}
	}
}

// WithMemoryLimit sets the memory cap for the container (e.g. "4g").
func WithMemoryLimit(limit string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if limit != "" {
			cfg.memoryLimit = limit
		}
	}
}

// WithEnvironment merges key=value environment variables into the container config.
// Used for both host-resolved variables (via collectDockerEnvVars) and static values.
func WithEnvironment(env map[string]string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if len(env) == 0 {
			return
		}
		if cfg.environment == nil {
			cfg.environment = make(map[string]string, len(env))
		}
		maps.Copy(cfg.environment, env)
	}
}

// ContainerPath returns the full container path for this mount.
// The home parameter is the container's home directory (e.g. containerHome).
func (m AgentConfigMount) ContainerPath(home string) string {
	return home + "/" + m.containerSuffix
}
