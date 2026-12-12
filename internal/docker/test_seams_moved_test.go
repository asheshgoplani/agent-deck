package docker

import (
	"path/filepath"
	"slices"
)

// Moved from internal/docker/config.go.
//
// AgentConfigMounts returns a shallow clone of all tool config mount definitions.
// Callers receive their own slice and cannot mutate the package-level configuration.
func AgentConfigMounts() []AgentConfigMount {
	return slices.Clone(agentConfigMounts)
}

// Moved from internal/docker/config.go.
//
// WithContainerHome overrides the default container home directory (/root).
// Use this for non-root images where the home directory differs.
func WithContainerHome(home string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if home != "" {
			cfg.containerHome = home
		}
	}
}

// Moved from internal/docker/config.go.
//
// WithWorktree mounts the full repository root and adjusts workingDir to the worktree subdirectory.
// repoRoot is the absolute host path to the git repository root.
// relativePath is the worktree path relative to repoRoot.
func WithWorktree(repoRoot string, relativePath string) ContainerConfigOption {
	return func(cfg *ContainerConfig) {
		if repoRoot == "" {
			return
		}
		// Rebuild volumes slice, replacing the project mount with the repo root.
		newVols := make([]VolumeMount, 0, len(cfg.volumes))
		for _, v := range cfg.volumes {
			if v.containerPath == containerWorkDir {
				newVols = append(newVols, VolumeMount{
					hostPath:      repoRoot,
					containerPath: containerWorkDir,
				})
			} else {
				newVols = append(newVols, v)
			}
		}
		cfg.volumes = newVols
		// Adjust working directory to the worktree subdirectory.
		if relativePath != "" {
			cfg.workingDir = filepath.Join(containerWorkDir, relativePath)
		}
	}
}

// Moved from internal/docker/docker.go.
//
// Name returns the container name.
func (c *Container) Name() string {
	return c.name
}
