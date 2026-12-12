package sysinfo

import (
	"fmt"
	"strconv"
	"strings"
)

// Moved from internal/sysinfo/cpu.go.
//
// ParseProcStat parses a /proc/stat content string for testing.
// Returns (total, idle, error).
func ParseProcStat(content string) (uint64, uint64, error) {
	line := strings.SplitN(content, "\n", 2)[0]
	if !strings.HasPrefix(line, "cpu ") {
		return 0, 0, fmt.Errorf("not a cpu line")
	}
	fields := strings.Fields(line)
	if len(fields) < 5 {
		return 0, 0, fmt.Errorf("too few fields")
	}

	var total, idle uint64
	for i := 1; i < len(fields); i++ {
		val, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			return 0, 0, err
		}
		total += val
		if i == 4 {
			idle = val
		}
	}
	return total, idle, nil
}
