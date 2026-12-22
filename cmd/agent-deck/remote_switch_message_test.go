package main

import (
	"strings"
	"testing"
)

func TestValidateRemoteSwitchArgs_RejectsHostLocalHandoffOptions(t *testing.T) {
	for _, verb := range []string{"switch", "switch-preview"} {
		for _, args := range [][]string{
			{"task", "--message", "continue"},
			{"task", "--include-tool-output"},
		} {
			err := validateRemoteSwitchArgs(verb, args)
			if err == nil || !strings.Contains(err.Error(), "host-local") {
				t.Fatalf("%s %v error = %v, want host-local refusal", verb, args, err)
			}
		}
	}
}
