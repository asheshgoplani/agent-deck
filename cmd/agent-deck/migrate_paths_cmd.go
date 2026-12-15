package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func handleMigratePaths(args []string) {
	if code := runMigratePaths(args, os.Stdout, os.Stderr); code != 0 {
		exitCLI(code)
	}
}

func runMigratePaths(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate-paths", flag.ContinueOnError)
	fs.SetOutput(helpOutput(args, stdout, stderr))
	dryRun := fs.Bool("dry-run", false, "Show what would be copied without writing files")
	force := fs.Bool("force", false, "Merge legacy into existing XDG locations (per-file conflicts preserve the existing XDG file and are reported)")
	fs.Usage = func() {
		w := fs.Output()
		fmt.Fprintln(w, "Usage: agent-deck migrate-paths [--dry-run] [--force]")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Copy legacy ~/.agent-deck files into the XDG config/data/cache layout")
		fmt.Fprintln(w, "and pin the XDG data dir as the active profile store root")
		fmt.Fprintln(w, "(profiles/.active-root). An empty stray XDG profiles/ directory is")
		fmt.Fprintln(w, "set aside as profiles.stray-<timestamp> first. The legacy directory")
		fmt.Fprintln(w, "is left untouched.")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Options:")
		fmt.Fprintln(w, "  --dry-run  Show what would be copied without writing files")
		fmt.Fprintln(w, "  --force    Merge legacy into existing XDG locations. Per-file")
		fmt.Fprintln(w, "             conflicts PRESERVE the existing (newer) XDG file and")
		fmt.Fprintln(w, "             are reported; XDG-only data is never deleted.")
	}
	if err := fs.Parse(normalizeArgs(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "unexpected argument: %s\n", fs.Arg(0))
		fs.Usage()
		return 2
	}

	if home, ok := agentpaths.HomeOverride(); ok {
		// Validate before reporting success: an unsafe home is an error.
		if err := agentpaths.ValidateHome(); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s is set: config, data and cache all live in %s; nothing to migrate\n", agentpaths.HomeEnv, agentpaths.DisplayPath(home))
		return 0
	}

	legacyDir, err := agentpaths.LegacyDir()
	if err != nil {
		fmt.Fprintf(stderr, "failed to resolve legacy directory: %v\n", err)
		return 1
	}

	fmt.Fprintln(stdout, "Migrating legacy ~/.agent-deck paths to XDG layout")
	if !*dryRun {
		// An empty XDG profiles/ beside the populated legacy store (the stray
		// of the 2026-09-19/20 incidents) would otherwise be reported as a
		// conflict and, under --force, preserved file by file.
		aside, err := session.SetAsideStrayXDGStore()
		if err != nil {
			fmt.Fprintf(stderr, "failed to set aside the stray XDG profile store: %v\n", err)
			return 1
		}
		if aside != "" {
			fmt.Fprintf(stdout, "set aside empty stray data profiles -> %s\n", aside)
		}
	}
	result, err := agentpaths.MigrateLegacyLayout(agentpaths.MigrationOptions{
		DryRun: *dryRun,
		Force:  *force,
	})
	if result != nil {
		printMigrationResult(stdout, result)
	}
	if err != nil {
		if errors.Is(err, agentpaths.ErrMigrationConflict) {
			fmt.Fprintln(stderr, "rerun with --force to merge into existing XDG locations (existing files are preserved on conflict)")
		} else {
			fmt.Fprintf(stderr, "migration failed: %v\n", err)
		}
		return 1
	}
	if result == nil || (len(result.Copied) == 0 && len(result.Skipped) == 0) {
		fmt.Fprintln(stdout, "nothing to migrate")
	}
	if !*dryRun {
		marker, err := session.MarkXDGStoreActive()
		if err != nil {
			fmt.Fprintf(stderr, "failed to pin the XDG profile store root: %v\n", err)
			return 1
		}
		if marker != "" {
			fmt.Fprintf(stdout, "active profile store root pinned to XDG: %s\n", marker)
		}
	}
	fmt.Fprintf(stdout, "legacy directory left untouched: %s\n", legacyDir)
	return 0
}

func printMigrationResult(stdout io.Writer, result *agentpaths.MigrationResult) {
	action := "copied"
	if result.DryRun {
		action = "would copy"
	}
	for _, item := range result.Copied {
		fmt.Fprintf(stdout, "%s %s %s -> %s\n", action, item.Category, item.Name, item.Destination)
	}
	for _, item := range result.Skipped {
		fmt.Fprintf(stdout, "skipped %s %s\n", item.Category, item.Name)
	}
	for _, item := range result.Conflicts {
		fmt.Fprintf(stdout, "conflict %s %s already exists at %s\n", item.Category, item.Name, item.Destination)
	}
}
