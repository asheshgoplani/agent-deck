package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Registry-backed adapters for `list` and `group list`. Output is
// byte-identical to handleList, handleListAllProfiles and handleGroupList
// (asserted by TestCoreRegistryMatchesLegacyHandlers).

func cliList(profile string, args []string) {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	var jsonOutput jsonModeFlag
	fs.Var(&jsonOutput, "json", "Output as JSON")
	allProfiles := fs.Bool("all", false, "List sessions from all profiles")
	includeSuperseded := fs.Bool("include-superseded", false, "Include archived source rows retained for cross-harness recovery")
	noArchived := fs.Bool("no-archived", false, noArchivedFlagUsage)
	// Undocumented: SSHRunner passes this on its own remote invocation
	// (#2331) so a slow `list --json` names its own status-pass duration.
	statsFlag := fs.Bool(strings.TrimLeft(session.ListStatsFlag, "-"), false, "")
	// `list --json --sync` (remote pollers): see list_sync_cmd.go.
	syncFlags := registerListSyncFlags(fs)
	// `list --cached --json` (#3220): versioned status feed, no tmux.
	cachedFlag := fs.Bool("cached", false, listCachedFlagUsage)

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck list [options]")
		fmt.Println()
		fmt.Println("List all sessions.")
		fmt.Println("JSON includes transcript_path and native IDs when known; paths belong to the session host.")
		fmt.Println("ACCOUNT shows the quoted stored account slot, not a resolved account or login identity.")
		fmt.Println(`JSON always includes the raw "account" string, including "" when no slot is stored.`)
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  agent-deck list                    # List from default profile")
		fmt.Println("  agent-deck -p work list            # List from 'work' profile")
		fmt.Println("  agent-deck list --all              # List from all profiles")
		fmt.Println("  agent-deck list --json --no-archived  # Live listing without archived sessions")
		fmt.Println("  agent-deck list --cached --json    # Stored status + last substate, no tmux (status feed v1)")
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}
	if ok, err := listCachedOptions(fs, *cachedFlag, jsonOutput.enabled(), *allProfiles, *syncFlags.sync, *statsFlag); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	} else if ok {
		handleListCached(profile, *includeSuperseded, *noArchived)
		return
	}
	if opts, ok, err := syncFlags.options(fs, jsonOutput.enabled(), *allProfiles, *noArchived, *statsFlag); err != nil {
		fmt.Printf("Error: %v\n", err)
		exitCLI(1)
	} else if ok {
		release, _ := beginStatusPoll(profile, false, true)
		defer release()
		handleListSync(profile, *includeSuperseded, opts)
		return
	}
	if !*allProfiles || jsonOutput.enabled() {
		release, live := beginStatusPoll(profile, *allProfiles, false)
		defer release()
		if !live {
			printStoredList(profile, *allProfiles, *includeSuperseded, *noArchived, jsonOutput.enabled(), jsonOutput.envelope())
			return
		}
	}

	if !*allProfiles {
		ensureTmuxInPathOrExit()
	}

	res := runCore(profile, &jsonOutput, core.IDSessionList, core.SessionListIn{
		Profile:           profile,
		AllProfiles:       *allProfiles,
		IncludeSuperseded: *includeSuperseded,
		ExcludeArchived:   *noArchived,
		// The single-profile table's STATUS column is the live status too;
		// `list --all --json` rows carry it like `-p <profile> list --json`
		// rows. The all-profiles table stays storage-only (no tmux needed).
		LiveStatus: !*allProfiles || jsonOutput.enabled(),
	}, nil)
	if jsonOutput.envelope() {
		printEnvelope(res)
		if res.Err != nil {
			exitCLI(1)
		}
		return
	}
	if res.Err != nil {
		fmt.Printf("Error: %s\n", core.AsError(res.Err).Message)
		exitCLI(1)
	}
	listed := res.Out.(core.SessionListOut)

	if *allProfiles {
		renderListAllProfiles(listed, jsonOutput.enabled())
		return
	}

	if len(listed.Sessions) == 0 {
		if jsonOutput.enabled() {
			// Still a list: --json consumers decode stdout as an array.
			fmt.Println("[]")
			return
		}
		fmt.Printf("No sessions found in profile '%s'.\n", listed.Profile)
		return
	}

	if jsonOutput.enabled() {
		if *statsFlag && listed.Stats != nil {
			emitListStats(*listed.Stats)
		}
		rows := make([]core.SessionRow, len(listed.Sessions))
		for i, row := range listed.Sessions {
			row.Status = StatusString(session.Status(row.Status))
			rows[i] = row
		}
		output, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			fmt.Printf("Error: failed to format JSON output: %v\n", err)
			exitCLI(1)
		}
		fmt.Print(string(append(output, '\n')))
		return
	}

	fmt.Printf("Profile: %s\n\n", listed.Profile)
	printSessionTable(listed.Sessions, true)
	fmt.Printf("\nTotal: %d sessions\n", len(listed.Sessions))

	printUpdateNotice()
}

// printSessionTable prints the TITLE/GROUP/PATH/ID/ACCOUNT table header and
// rows shared by the single- and all-profile listings. withStatus adds the
// STATUS column (single profile, whose rows carry the live status). An
// AUTOSTART column is appended whenever at least one listed row is opted in.
func printSessionTable(rows []core.SessionRow, withStatus bool) {
	showAutostart := false
	for _, row := range rows {
		if row.Autostart {
			showAutostart = true
			break
		}
	}
	switch {
	case withStatus && showAutostart:
		fmt.Printf("%-*s %-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColStatus, "STATUS", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", tableColAccount, "ACCOUNT", "AUTOSTART")
		fmt.Println(strings.Repeat("-", tableColTitle+tableColStatus+tableColGroup+tableColPath+tableColIDDisplay+tableColAccount+16))
	case withStatus:
		fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColStatus, "STATUS", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", "ACCOUNT")
		fmt.Println(strings.Repeat("-", tableColTitle+tableColStatus+tableColGroup+tableColPath+tableColIDDisplay+6))
	case showAutostart:
		fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", tableColAccount, "ACCOUNT", "AUTOSTART")
		fmt.Println(strings.Repeat("-", tableColTitle+tableColGroup+tableColPath+tableColIDDisplay+tableColAccount+15))
	default:
		fmt.Printf("%-*s %-*s %-*s %-*s %s\n", tableColTitle, "TITLE", tableColGroup, "GROUP", tableColPath, "PATH", tableColIDDisplay, "ID", "ACCOUNT")
		fmt.Println(strings.Repeat("-", tableColTitle+tableColGroup+tableColPath+tableColIDDisplay+5))
	}
	for _, row := range rows {
		idDisplay := row.ID
		if len(idDisplay) > tableColIDDisplay {
			idDisplay = idDisplay[:tableColIDDisplay]
		}
		autoCol := "off"
		if row.Autostart {
			autoCol = "on"
		}
		switch {
		case withStatus && showAutostart:
			fmt.Printf("%-*s %-*s %-*s %-*s %-*s %-*s %s\n",
				tableColTitle, truncate(row.Title, tableColTitle),
				tableColStatus, listTableStatus(session.Status(row.Status), row.Archived),
				tableColGroup, truncate(row.Group, tableColGroup),
				tableColPath, truncate(row.Path, tableColPath),
				tableColIDDisplay, idDisplay,
				tableColAccount, strconv.Quote(row.Account), autoCol)
		case withStatus:
			fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n",
				tableColTitle, truncate(row.Title, tableColTitle),
				tableColStatus, listTableStatus(session.Status(row.Status), row.Archived),
				tableColGroup, truncate(row.Group, tableColGroup),
				tableColPath, truncate(row.Path, tableColPath),
				tableColIDDisplay, idDisplay, strconv.Quote(row.Account))
		case showAutostart:
			fmt.Printf("%-*s %-*s %-*s %-*s %-*s %s\n",
				tableColTitle, truncate(row.Title, tableColTitle),
				tableColGroup, truncate(row.Group, tableColGroup),
				tableColPath, truncate(row.Path, tableColPath),
				tableColIDDisplay, idDisplay,
				tableColAccount, strconv.Quote(row.Account), autoCol)
		default:
			fmt.Printf("%-*s %-*s %-*s %-*s %s\n",
				tableColTitle, truncate(row.Title, tableColTitle),
				tableColGroup, truncate(row.Group, tableColGroup),
				tableColPath, truncate(row.Path, tableColPath),
				tableColIDDisplay, idDisplay, strconv.Quote(row.Account))
		}
	}
}

// listTableStatus is the STATUS cell of the `list` table: the live status
// `list --json` reports, or "archived" for an archived session (the TUI's
// label for it), so an archived row no longer reads like a live one.
func listTableStatus(status session.Status, archived bool) string {
	if archived {
		return "archived"
	}
	return StatusString(status)
}

func renderListAllProfiles(listed core.SessionListOut, jsonOutput bool) {
	if listed.ProfileCount == 0 {
		fmt.Println("No profiles found.")
		return
	}

	if jsonOutput {
		// The rows of every profile, exactly as `-p <profile> list --json`
		// prints them. Non-nil so an empty result marshals as [] rather than
		// null.
		all := []core.SessionRow{}
		for _, p := range listed.Profiles {
			for _, row := range p.Sessions {
				row.Status = StatusString(session.Status(row.Status))
				all = append(all, row)
			}
		}
		output, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			fmt.Printf("Error: failed to format JSON output: %v\n", err)
			exitCLI(1)
		}
		fmt.Println(string(output))
		return
	}

	total := 0
	for _, p := range listed.Profiles {
		if len(p.Sessions) == 0 {
			continue
		}
		fmt.Printf("\n═══ Profile: %s ═══\n\n", p.Profile)
		printSessionTable(p.Sessions, false)
		fmt.Printf("(%d sessions)\n", len(p.Sessions))
		total += len(p.Sessions)
	}

	fmt.Printf("\n═══════════════════════════════════════\n")
	fmt.Printf("Total: %d sessions across %d profiles\n", total, listed.ProfileCount)
}

func cliGroupList(profile string, args []string) {
	fs := flag.NewFlagSet("group list", flag.ContinueOnError)
	var jsonOutput jsonModeFlag
	fs.Var(&jsonOutput, "json", "Output as JSON")
	quiet := fs.Bool("quiet", false, "Minimal output")
	quietShort := fs.Bool("q", false, "Minimal output (short)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck group list [options]")
		fmt.Println()
		fmt.Println("List all groups with session counts.")
		fmt.Println()
		fmt.Println("Options:")
		fs.PrintDefaults()
	}

	if err := parseCLIFlags(fs, normalizeArgs(fs, args)); err != nil {
		exitCLI(1)
	}

	quietMode := *quiet || *quietShort
	out := NewCLIOutput(jsonOutput.enabled(), quietMode)

	res := runCore(profile, &jsonOutput, core.IDGroupList, core.GroupListIn{Profile: profile}, nil)
	if res.Err != nil {
		exitCoreError(out, &jsonOutput, res, nil)
	}
	listed := res.Out.(core.GroupListOut)

	if jsonOutput.envelope() {
		printEnvelope(res)
		return
	}
	if jsonOutput.enabled() {
		output, err := json.MarshalIndent(listed, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to format JSON: %v\n", err)
			exitCLI(1)
		}
		if !quietMode {
			fmt.Print(string(append(output, '\n')))
		}
		return
	}

	if listed.TotalGroups == 0 {
		out.Print("No groups found.\n", nil)
		return
	}
	out.Print(renderGroupTable(listed), nil)
}

// renderGroupTable draws the human group tree: indented names with
// ├──/└── connectors, recursive session counts and running/waiting/idle.
func renderGroupTable(listed core.GroupListOut) string {
	var sb strings.Builder
	sb.WriteString("Groups:\n\n")
	sb.WriteString(fmt.Sprintf("%-20s %-10s %s\n", "NAME", "SESSIONS", "STATUS"))
	sb.WriteString(strings.Repeat("-", 50) + "\n")

	printed := make(map[string]bool)
	for _, g := range listed.Flat {
		if printed[g.Path] {
			continue
		}
		indent := strings.Repeat("  ", g.Level)
		prefix := ""
		if g.Level > 0 {
			// Last sibling at its level draws └──, others ├──.
			parent := getParentGroupPath(g.Path)
			isLast := true
			foundCurrent := false
			for _, other := range listed.Flat {
				if getParentGroupPath(other.Path) == parent && other.Level == g.Level {
					if foundCurrent && other.Path != g.Path {
						isLast = false
						break
					}
					if other.Path == g.Path {
						foundCurrent = true
					}
				}
			}
			if isLast {
				prefix = "└── "
			} else {
				prefix = "├── "
			}
		}

		statusStr := ""
		if g.SessionCount > 0 {
			var parts []string
			if g.Status.Running > 0 {
				parts = append(parts, fmt.Sprintf("● %d", g.Status.Running))
			}
			if g.Status.Waiting > 0 {
				parts = append(parts, fmt.Sprintf("◐ %d", g.Status.Waiting))
			}
			if g.Status.Idle > 0 {
				parts = append(parts, fmt.Sprintf("○ %d", g.Status.Idle))
			}
			if g.Status.Stopped > 0 {
				parts = append(parts, fmt.Sprintf("■ %d", g.Status.Stopped))
			}
			if g.Status.Error > 0 {
				parts = append(parts, fmt.Sprintf("✕ %d", g.Status.Error))
			}
			statusStr = strings.Join(parts, " ")
		}

		name := indent + prefix + g.Name
		sb.WriteString(fmt.Sprintf("%-20s %-10d %s\n", truncateGroupName(name, 20), g.SessionCount, statusStr))
		printed[g.Path] = true
	}

	sb.WriteString(fmt.Sprintf("\nTotal: %d groups, %d sessions\n", listed.TotalGroups, listed.TotalSessions))
	return sb.String()
}
