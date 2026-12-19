package docker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithMultiRepoPaths(t *testing.T) {
	t.Parallel()

	paths := []string{"/host/frontend", "/host/backend", "/host/shared-lib"}
	cfg := NewContainerConfig("/host/frontend", WithMultiRepoPaths(paths))

	// Default project mount should be replaced
	var containerPaths []string
	for _, v := range cfg.volumes {
		containerPaths = append(containerPaths, v.containerPath)
	}

	assert.Contains(t, containerPaths, "/workspace/frontend")
	assert.Contains(t, containerPaths, "/workspace/backend")
	assert.Contains(t, containerPaths, "/workspace/shared-lib")
	assert.NotContains(t, containerPaths, "/workspace") // default removed

	// Working dir should be /workspace
	assert.Equal(t, "/workspace", cfg.workingDir)
}

func TestWithMultiRepoPaths_DuplicateNames(t *testing.T) {
	t.Parallel()

	paths := []string{"/a/src", "/b/src", "/c/src"}
	cfg := NewContainerConfig("/a/src", WithMultiRepoPaths(paths))

	var containerPaths []string
	for _, v := range cfg.volumes {
		containerPaths = append(containerPaths, v.containerPath)
	}

	require.Len(t, containerPaths, 3)
	assert.Contains(t, containerPaths, "/workspace/src")
	assert.Contains(t, containerPaths, "/workspace/src-1")
	assert.Contains(t, containerPaths, "/workspace/src-2")
}

func TestWithMultiRepoPaths_SuffixedNameCollision(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		paths []string
		want  []string
	}{
		{
			name:  "generated suffix collides with later basename",
			paths: []string{"/a/src", "/b/src", "/c/src-1"},
			want:  []string{"/workspace/src", "/workspace/src-1", "/workspace/src-1-1"},
		},
		{
			name:  "earlier basename collides with generated suffix",
			paths: []string{"/a/src-1", "/b/src", "/c/src"},
			want:  []string{"/workspace/src-1", "/workspace/src", "/workspace/src-2"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewContainerConfig(tc.paths[0], WithMultiRepoPaths(tc.paths))
			var containerPaths []string
			for _, v := range cfg.volumes {
				containerPaths = append(containerPaths, v.containerPath)
			}
			assert.Equal(t, tc.want, containerPaths)
		})
	}
}

func TestIssue3696MountDestinations(t *testing.T) {
	bin := t.TempDir()
	called := filepath.Join(bin, "called")
	t.Setenv("PATH", bin)
	t.Setenv("DOCKER_CALLED", called)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho \"$@\" >> \"$DOCKER_CALLED\"\n"), 0o755))
	repos := WithMultiRepoPaths([]string{"/a/src", "/b/src"})
	extra := func(dest string) ContainerConfigOption { return WithExtraVolumes(map[string]string{t.TempDir(): dest}) }
	ignore := func(names ...string) ContainerConfigOption { return WithVolumeIgnores(names) }
	for _, tc := range []struct {
		name string
		opts []ContainerConfigOption
	}{
		{"normalized extra then repos", []ContainerConfigOption{extra("/workspace/lib/../src/"), repos}},
		{"repos then extra", []ContainerConfigOption{repos, extra("/workspace/src-1")}},
		{"ignored alias", []ContainerConfigOption{ignore("src-1"), repos}},
		{"extra and ignored", []ContainerConfigOption{repos, extra("/workspace//cache"), ignore("cache")}},
		{"duplicate ignores", []ContainerConfigOption{ignore("cache", "cache")}},
		{"duplicate extras", []ContainerConfigOption{extra("/data"), extra("/data/.")}},
		{"workspace extra", []ContainerConfigOption{extra("/workspace"), repos}},
		{"reserved tmpfs", []ContainerConfigOption{extra("/tmp")}},
		{"ambiguous extra", []ContainerConfigOption{extra("/data:rw")}},
		{"ambiguous ignore", []ContainerConfigOption{repos, ignore("src:ro")}},
		{"dot ignore", []ContainerConfigOption{repos, ignore(".")}},
		{"root repo", []ContainerConfigOption{WithMultiRepoPaths([]string{"/", "/a/src"})}},
		{"dot repo", []ContainerConfigOption{WithMultiRepoPaths([]string{"/a/.", "/b/src"})}},
		{"parent repo", []ContainerConfigOption{WithMultiRepoPaths([]string{"/a/..", "/b/src"})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "called")
			t.Setenv("DOCKER_CALLED", marker)
			_, err := NewContainer("test", "image").Create(t.Context(), NewContainerConfig("/a/src", tc.opts...))
			assert.Error(t, err)
			assert.NoFileExists(t, marker, "must reject before invoking Docker")
		})
	}
	cfg := NewContainerConfig("/a/src", extra("/workspace/assets"), ignore("cache"), repos)
	_, err := NewContainer("test", "image").Create(t.Context(), cfg)
	require.NoError(t, err)
	args, err := os.ReadFile(called)
	require.NoError(t, err)
	for _, dest := range []string{"/workspace/src ", "/workspace/src-1 ", "/workspace/assets ", "/workspace/cache "} {
		assert.Contains(t, string(args), dest)
	}
}

func TestIssue3696BindSources(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho \"$@\" > \"$DOCKER_CALLED\"\n"), 0o755))

	parent := filepath.Join(t.TempDir(), "team:blue")
	repo := filepath.Join(parent, "demo")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(parent, alias))
	const src = "/a/src"
	repos := WithMultiRepoPaths([]string{src, "/b/src"})
	for _, tc := range []struct {
		name string
		cfg  *ContainerConfig
	}{
		{"project", NewContainerConfig(repo)},
		{"repo leaf", NewContainerConfig(src, WithMultiRepoPaths([]string{parent, src}))},
		{"repo parent", NewContainerConfig(src, WithMultiRepoPaths([]string{repo, src}))},
		{"extra source", NewContainerConfig(src, repos, WithExtraVolumes(map[string]string{parent: "/data"}))},
		{"resolved extra source", NewContainerConfig(src, repos, WithExtraVolumes(map[string]string{alias: "/data"}))},
		{"read-only git config", NewContainerConfig(src, WithGitConfig(filepath.Join(parent, ".gitconfig")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "called")
			t.Setenv("DOCKER_CALLED", marker)
			_, err := NewContainer("test", "image").Create(t.Context(), tc.cfg)
			assert.Error(t, err)
			assert.NoFileExists(t, marker, "must reject before invoking Docker")
		})
	}
}
