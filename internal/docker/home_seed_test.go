package docker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The check runs as the container's user. A start goes through unchecked only when
// that user cannot enter the home folder, or can neither read, write nor own the file.
func TestVerifyHomeSeeds_ClosedHomeFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can enter every folder")
	}
	// docker exec NAME sh -c SCRIPT... runs SCRIPT here, as the user that owns the
	// seed. With NO_OWNER_TEST the shell gets an operator it does not know for -O.
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
shift 4
s=$1; shift
[ -z "$NO_OWNER_TEST" ] || s=$(printf %s "$s" | sed 's/ -O / -Q /g')
exec sh -c "$s" "$@"
`), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	const seed = `{"seed":true}`
	write := func(content string) func(*testing.T, string) {
		return func(t *testing.T, p string) { require.NoError(t, os.WriteFile(p, []byte(content), 0o600)) }
	}
	withMode := func(mode os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, p string) {
			write("something else")(t, p)
			require.NoError(t, os.Chmod(p, mode))
		}
	}
	for _, tc := range []struct {
		name    string
		plant   func(t *testing.T, path string)
		mode    os.FileMode
		wantErr string
		warns   string
	}{
		{name: "right file", plant: write(seed), mode: 0o755},
		{name: "wrong file", plant: write("something else"), mode: 0o755, wantErr: "unexpected file"},
		{name: "missing file", plant: func(*testing.T, string) {}, mode: 0o755, wantErr: "cannot see the host folder /data/seeds. With colima or Docker Desktop, share"},
		{name: "folder", plant: func(t *testing.T, p string) { require.NoError(t, os.Mkdir(p, 0o700)) }, mode: 0o755, wantErr: "cannot see the host folder /data/seeds. With colima or Docker Desktop, share"},
		{name: "link to another file", plant: func(t *testing.T, p string) {
			other := filepath.Join(t.TempDir(), "other")
			write("something else")(t, other)
			require.NoError(t, os.Symlink(other, p))
		}, mode: 0o755, wantErr: "unexpected file"},
		{name: "own file without any mode", plant: withMode(0o000), mode: 0o755, wantErr: "reading"},
		{name: "own file that can only be run", plant: withMode(0o100), mode: 0o755, wantErr: "reading"},
		{name: "file that can be written but not read", plant: withMode(0o222), mode: 0o755, wantErr: "reading"},
		{name: "closed folder", plant: write(seed), mode: 0o000, warns: "chmod 755 /"},
		{name: "folder that can be listed but not entered", plant: write(seed), mode: 0o600, warns: "chmod 755 /"},
		{name: "folder that can be entered but not listed", plant: write("something else"), mode: 0o100, wantErr: "unexpected file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log strings.Builder
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			defer slog.SetDefault(old)

			home := filepath.Join(t.TempDir(), "home")
			require.NoError(t, os.Mkdir(home, 0o700))
			path := filepath.Join(home, ".claude.json")
			tc.plant(t, path)
			require.NoError(t, os.Chmod(home, tc.mode))
			defer func() { _ = os.Chmod(home, 0o700) }()

			err := NewContainer("c", "img").VerifyHomeSeeds(context.Background(),
				[]VolumeMount{{hostPath: "/data/seeds/.claude.json", containerPath: path, content: seed}})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				// Starting again only helps when something took the file's place.
				require.Equal(t, !strings.HasPrefix(tc.wantErr, "cannot see"), strings.Contains(err.Error(), "start the session again"))
			} else {
				require.NoError(t, err)
			}
			if tc.warns != "" {
				require.Contains(t, log.String(), tc.warns)
			} else {
				require.Empty(t, log.String())
			}
		})
	}

	t.Run("unreadable file of another user", func(t *testing.T) {
		const other = "/etc/shadow"
		if _, err := os.Stat(other); err != nil {
			t.Skip("no " + other)
		}
		mounts := []VolumeMount{{containerPath: other, content: seed}}
		require.NoError(t, NewContainer("c", "img").VerifyHomeSeeds(context.Background(), mounts))

		// A shell that cannot test for the owner must not let the start through.
		t.Setenv("NO_OWNER_TEST", "1")
		err := NewContainer("c", "img").VerifyHomeSeeds(context.Background(), mounts)
		require.ErrorContains(t, err, "the shell in image img cannot check who owns")
		require.NotContains(t, err.Error(), "start the session again")
	})

	t.Run("no home folder", func(t *testing.T) {
		err := NewContainer("c", "img").VerifyHomeSeeds(context.Background(),
			[]VolumeMount{{containerPath: filepath.Join(t.TempDir(), "gone", ".claude.json"), content: seed}})
		require.ErrorContains(t, err, "no file at")
	})
}
