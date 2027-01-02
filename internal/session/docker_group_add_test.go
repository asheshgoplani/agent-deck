package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/asheshgoplani/agent-deck/internal/docker"
	"github.com/stretchr/testify/require"
)

func TestSandboxGroupAdd(t *testing.T) {
	bin := t.TempDir()
	capture := filepath.Join(bin, "args")
	t.Setenv("PATH", bin)
	t.Setenv("CAPTURE", capture)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\n"), 0o755))
	for _, tc := range []struct {
		name, config string
		groups       []string
	}{
		{"default", "", nil},
		{"empty", "group_add = []", nil},
		{"multiple", `group_add = ["2000", "builders"]`, []string{"2000", "builders"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var user UserConfig
			_, err := toml.Decode("[docker]\n"+tc.config, &user)
			require.NoError(t, err)
			inst := &Instance{ID: "group-add", ProjectPath: t.TempDir(), Sandbox: NewSandboxConfig("image")}
			cfg := buildSandboxConfig(inst, &user, "", nil, nil)
			_, err = docker.NewContainer("test", "image").Create(t.Context(), cfg)
			require.NoError(t, err)
			data, err := os.ReadFile(capture)
			require.NoError(t, err)
			args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			require.Contains(t, string(data), fmt.Sprintf("--user\n%d:%d\n", os.Getuid(), os.Getgid()))
			var got []string
			for i, arg := range args {
				if arg == "--group-add" {
					require.Less(t, i+1, len(args))
					got = append(got, args[i+1])
				}
			}
			require.Equal(t, tc.groups, got)
		})
	}
}
