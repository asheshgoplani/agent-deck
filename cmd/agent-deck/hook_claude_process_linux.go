//go:build linux

package main

import (
	"fmt"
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
