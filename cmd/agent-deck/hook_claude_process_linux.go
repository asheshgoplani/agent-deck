//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// procParent returns pid's parent and pid's own process name from
// /proc/<pid>/stat. ok is false when the process cannot be read.
func procParent(pid int) (ppid int, comm string, ok bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, "", false
	}
	// Format: pid (comm) state ppid ...; comm may contain spaces/parens.
	s := string(data)
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return 0, "", false
	}
	fields := strings.Fields(s[end+1:])
	if len(fields) < 2 {
		return 0, "", false
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, "", false
	}
	return ppid, s[open+1 : end], true
}

// procEnviron returns the environment pid was started with
// (/proc/<pid>/environ), bounded. ok is false when it cannot be read (another
// user's process, hidepid, a process that exited).
func procEnviron(pid int) (env []byte, ok bool) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxProcEnvironBytes))
	if err != nil {
		return nil, false
	}
	return data, true
}
