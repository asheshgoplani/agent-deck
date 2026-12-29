//go:build !linux && !windows

package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func psField(pid int, field string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-ww", "-o", field+"=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ps %s of %d: %w", field, pid, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// terminalForegroundGroup is the foreground process group of pid's
// controlling terminal.
func terminalForegroundGroup(pid int) (int, error) {
	raw, err := psField(pid, "tpgid")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(raw)
}

// processArgv reads the command line from ps, which joins it with spaces: an
// argument that contains spaces comes back as several.
func processArgv(pid int) ([]string, error) {
	raw, err := psField(pid, "command")
	if err != nil {
		return nil, err
	}
	args := strings.Fields(raw)
	if len(args) == 0 {
		return nil, fmt.Errorf("process %d has no command line", pid)
	}
	return args, nil
}

// openFiles maps pid's open descriptors to what they are open on. lsof
// -Ffn prints each as two lines, f<descriptor> and n<name>.
func openFiles(pid int) (map[int]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		lsof = "/usr/sbin/lsof" // not on every PATH
	}
	out, err := exec.CommandContext(ctx, lsof, "-n", "-P", "-w", "-a", "-p", strconv.Itoa(pid), "-Ffn").Output()
	if err != nil {
		return nil, fmt.Errorf("lsof of %d: %w", pid, err)
	}
	files := map[int]string{}
	fd := -1
	for _, line := range strings.Split(string(out), "\n") {
		if num, ok := strings.CutPrefix(line, "f"); ok {
			if fd, err = strconv.Atoi(num); err != nil {
				fd = -1 // cwd, txt
			}
		} else if name, ok := strings.CutPrefix(line, "n"); ok && fd >= 0 {
			files[fd] = name
		}
	}
	return files, nil
}

// shellAtPrompt: this system does not tell.
func shellAtPrompt(int) (atPrompt, known bool) { return false, false }
