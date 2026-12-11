package main

import (
	"flag"
	"io"
	"reflect"
	"testing"
)

// TestCLI_VerbAliases_Accepted_RegressionFor974 covers the three CLI ergonomic
// rejections reported in issue #974:
//
//  1. `agent-deck session update <id> --no-parent`  — verb `update` rejected
//  2. `agent-deck group remove <name>`              — verb `remove` rejected
//  3. `agent-deck launch <path> ... -parent <pid>`  — value swallowed by path
//
// Each row asserts the user-facing parsing of the rejected form now succeeds
// and routes to the correct canonical operation.
func TestCLI_VerbAliases_Accepted_RegressionFor974(t *testing.T) {
	t.Run("session_update_with_no_parent_routes_to_unset_parent", func(t *testing.T) {
		canonical, newArgs := resolveSessionUpdateAlias([]string{"sess-abc", "--no-parent"})
		if canonical != "unset-parent" {
			t.Errorf("session update --no-parent: expected canonical=unset-parent, got %q", canonical)
		}
		if !reflect.DeepEqual(newArgs, []string{"sess-abc"}) {
			t.Errorf("session update --no-parent: expected args=[sess-abc], got %v", newArgs)
		}
	})

	t.Run("session_update_with_parent_value_routes_to_set_parent", func(t *testing.T) {
		canonical, newArgs := resolveSessionUpdateAlias([]string{"child", "--parent", "papa"})
		if canonical != "set-parent" {
			t.Errorf("session update --parent: expected canonical=set-parent, got %q", canonical)
		}
		if !reflect.DeepEqual(newArgs, []string{"child", "papa"}) {
			t.Errorf("session update --parent: expected [child papa], got %v", newArgs)
		}
	})

	t.Run("session_update_with_parent_equals_value_routes_to_set_parent", func(t *testing.T) {
		canonical, newArgs := resolveSessionUpdateAlias([]string{"child", "--parent=papa"})
		if canonical != "set-parent" {
			t.Errorf("session update --parent=papa: expected canonical=set-parent, got %q", canonical)
		}
		if !reflect.DeepEqual(newArgs, []string{"child", "papa"}) {
			t.Errorf("session update --parent=papa: expected [child papa], got %v", newArgs)
		}
	})

	t.Run("group_remove_aliases_to_delete", func(t *testing.T) {
		canonical, ok := groupVerbCanonical("remove")
		if !ok {
			t.Fatalf("group remove: expected verb to be recognized")
		}
		if canonical != "delete" {
			t.Errorf("group remove: expected canonical=delete, got %q", canonical)
		}
	})

	// Sanity: ensure the existing aliases still resolve through the same helper,
	// so the new `remove` row does not regress them.
	t.Run("group_rm_still_aliases_to_delete", func(t *testing.T) {
		canonical, ok := groupVerbCanonical("rm")
		if !ok || canonical != "delete" {
			t.Errorf("group rm: expected (delete, true), got (%q, %v)", canonical, ok)
		}
	})
	// #974 row 3: single-dash -parent must stay paired with its value when the
	// path comes first. Checked against the production creation flag set and
	// normalizeCreationArgs (the pass launch and add use before parsing).
	t.Run("launch_single_dash_parent_keeps_value_paired", func(t *testing.T) {
		fs := parseCreationArgsForTest(t, "launch", []string{"/some/path", "-t", "X", "-c", "claude", "-parent", "parent-id"})
		if got := fs.Lookup("parent").Value.String(); got != "parent-id" {
			t.Errorf("launch -parent: parent=%q, want parent-id (args=%v)", got, fs.Args())
		}
		if fs.NArg() != 1 || fs.Arg(0) != "/some/path" {
			t.Errorf("launch -parent: positional args=%v, want [/some/path]", fs.Args())
		}
	})

	// Sanity: the canonical double-dash form must still pair correctly.
	t.Run("launch_double_dash_parent_keeps_value_paired", func(t *testing.T) {
		fs := parseCreationArgsForTest(t, "launch", []string{"/some/path", "-t", "X", "-c", "claude", "--parent", "parent-id"})
		if got := fs.Lookup("parent").Value.String(); got != "parent-id" {
			t.Errorf("launch --parent: parent=%q, want parent-id (args=%v)", got, fs.Args())
		}
		if fs.NArg() != 1 || fs.Arg(0) != "/some/path" {
			t.Errorf("launch --parent: positional args=%v, want [/some/path]", fs.Args())
		}
	})
}

// parseCreationArgsForTest captures the real flag set of `add` or `launch`
// (through the same inspect hook the creation catalog uses), runs args
// through normalizeCreationArgs and parses them, as the command does.
func parseCreationArgsForTest(t *testing.T, command string, args []string) *flag.FlagSet {
	t.Helper()
	var fs *flag.FlagSet
	inspect := func(f *flag.FlagSet) { fs = f }
	switch command {
	case "add":
		handleAddCommand("", nil, inspect)
	case "launch":
		handleLaunchCommand("", nil, inspect)
	default:
		t.Fatalf("unknown creation command %q", command)
	}
	if fs == nil {
		t.Fatalf("%s: inspect hook did not run", command)
	}
	fs.SetOutput(io.Discard)
	if err := fs.Parse(normalizeCreationArgs(fs, args)); err != nil {
		t.Fatalf("%s %v: parse: %v", command, args, err)
	}
	return fs
}
