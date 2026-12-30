//go:build linux

package tmux

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// terminalForegroundGroup is the foreground process group of pid's
// controlling terminal: field 8 (tpgid) of /proc/<pid>/stat.
func terminalForegroundGroup(pid int) (int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	line := string(data)
	// The command name, field 2, is in parentheses and may hold spaces.
	fields := strings.Fields(line[strings.LastIndexByte(line, ')')+1:])
	if len(fields) < 6 {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	return strconv.Atoi(fields[5])
}

func processArgv(pid int) ([]string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	raw := strings.TrimRight(string(data), "\x00")
	if raw == "" {
		return nil, fmt.Errorf("process %d has no command line", pid)
	}
	return strings.Split(raw, "\x00"), nil
}

// openFiles maps pid's open descriptors to what they are open on.
func openFiles(pid int) (map[int]string, error) {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := make(map[int]string, len(entries))
	for _, e := range entries {
		fd, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if file, err := os.Readlink(dir + "/" + e.Name()); err == nil {
			files[fd] = file
		}
	}
	return files, nil
}

// processIgnores is the mask of signals pid ignores, signal n at bit n-1.
func processIgnores(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if mask, ok := strings.CutPrefix(line, "SigIgn:"); ok {
			return strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
		}
	}
	return 0, fmt.Errorf("process %d has no signal mask", pid)
}

// shellAtPrompt reads what the kernel has shell pid waiting in: a child, or
// its input. known is false when that is not readable or says neither.
func shellAtPrompt(pid int) (atPrompt, known bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", pid))
	if err != nil {
		return false, false
	}
	switch strings.TrimSpace(string(data)) {
	case "do_wait", "sigsuspend":
		return false, true
	case "do_select", "do_poll.constprop.0", "do_sys_poll", "poll_schedule_timeout.constprop.0", "wait_woken", "n_tty_read", "ep_poll":
		return true, true
	}
	return false, false
}
