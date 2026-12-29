package docker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// seedReadScript prints the start of a mounted seed file. It exits with seedNotFile
// when no regular file is there, for example because Docker cannot share the host
// folder. It exits with seedUnreadable when the container's user can neither read
// nor write the file and does not own it (an owner can change the mode), as on a
// rootless Docker, where a seed file belongs to the container's root. Any other
// unreadable file is no seed file, so that fails. A shell that does not know its
// own process to be its own cannot test that: it exits with seedNoOwnerTest.
// It exits with seedFolderClosed only when the folder is there and that user, not
// being root, cannot enter it: a custom image can have a /root with mode 0700.
// Containers run without capabilities, with no-new-privileges and a read-only root
// file system, so no tool can get to the file there either.
const (
	seedReadScript = `d="${1%/*}"
if [ -d "$d" ] && ! (cd "$d") 2>/dev/null; then u=$(id -u) && [ "$u" != 0 ] && exit 43; exit 1; fi
[ -f "$1" ] || exit 44
if [ ! -r "$1" ]; then
	[ -O /proc/self ] || exit 45
	if [ -w "$1" ] || [ -O "$1" ]; then exit 1; fi
	exit 42
fi
head -c "$2" "$1"`
	seedUnreadable   = 42
	seedFolderClosed = 43
	seedNotFile      = 44
	seedNoOwnerTest  = 45
)

// VerifyHomeSeeds checks that a container that was just started, and has not run
// a tool yet, has the seed files agent-deck wrote mounted, and not a file that
// something put in their place before Docker looked them up.
func (c *Container) VerifyHomeSeeds(ctx context.Context, homeMounts []VolumeMount) error {
	for _, m := range homeMounts {
		if m.content == "" {
			continue
		}
		args := append(c.ExecPrefixNonInteractive()[1:],
			"sh", "-c", seedReadScript, "sh", m.containerPath, fmt.Sprint(len(m.content)+1))
		// #nosec G204 -- fixed script, internally generated name and paths.
		out, err := exec.CommandContext(ctx, "docker", args...).Output()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitCode() {
			case seedUnreadable:
				slog.Warn("Home seed file is not readable in the container", "container", c.name, "path", m.containerPath)
				continue
			case seedFolderClosed:
				folder := path.Dir(m.containerPath)
				slog.Warn("The container's user cannot enter its home folder, so tools cannot use their settings there. "+
					"Run chmod 755 "+folder+" in the image, as the default image does",
					"container", c.name, "image", c.image)
				continue
			case seedNoOwnerTest:
				return fmt.Errorf("the shell in image %s cannot check who owns %s: "+
					"use an image whose sh supports test -O, or the default image", c.image, m.containerPath)
			case seedNotFile:
				return fmt.Errorf("container %s has no file at %s: Docker cannot see the host folder %s. "+
					"With colima or Docker Desktop, share that folder with the VM", c.name, m.containerPath, filepath.Dir(m.hostPath))
			}
		}
		if err != nil {
			return fmt.Errorf("start the session again: reading %s in container %s: %w", m.containerPath, c.name, err)
		}
		if string(out) != m.content {
			return fmt.Errorf("start the session again: container %s has an unexpected file mounted at %s", c.name, m.containerPath)
		}
	}
	return nil
}

// HasSharedHomeSeed reports whether the container still has a home seed file from
// the shared sandbox folder mounted, as older versions set it up. Docker looks that
// path up again each time such a container starts.
func (c *Container) HasSharedHomeSeed(ctx context.Context) (bool, error) {
	names, err := sharedHomeSeedContainers(ctx, []string{c.name})
	return len(names) > 0, err
}

// ListSharedHomeSeedContainers names the managed containers HasSharedHomeSeed is
// true for.
func ListSharedHomeSeedContainers(ctx context.Context) ([]string, error) {
	names, err := ListManagedContainers(ctx)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	return sharedHomeSeedContainers(ctx, names)
}

func sharedHomeSeedContainers(ctx context.Context, names []string) ([]string, error) {
	args := append([]string{"inspect", "--type", "container", "--format",
		`{{.Name}}{{range .Mounts}}{{"\t"}}{{.Source}}{{end}}`}, names...)
	// #nosec G204 -- container names come from docker or are generated here.
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	// A container that vanished since it was listed fails the call, but the
	// others are still printed.
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("inspecting container mounts: %w", err)
	}
	var shared []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "\t")
		for _, source := range fields[1:] {
			if filepath.Base(filepath.Dir(source)) == homeSeedDir {
				shared = append(shared, strings.TrimPrefix(fields[0], "/"))
				break
			}
		}
	}
	return shared, nil
}
