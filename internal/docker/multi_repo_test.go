package docker

import (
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
