package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/docker"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

type configWarning struct {
	State   string `json:"state"`
	Message string `json:"message"`
}

var bareConfigKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Keep quoted keys (including terminal controls) on a single diagnostic line.
func displayConfigKey(name string) string {
	if bareConfigKey.MatchString(name) {
		return name
	}
	return strconv.Quote(name)
}

// doctorSandboxWarnings names sandbox containers of older versions, whose Claude
// start file still comes from the folder all sandboxes share. Silent without Docker.
func doctorSandboxWarnings() []configWarning {
	if !docker.IsDockerAvailable() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	names, err := docker.ListSharedHomeSeedContainers(ctx)
	if err != nil {
		return nil
	}
	var warnings []configWarning
	for _, name := range names {
		warnings = append(warnings, configWarning{State: "warning", Message: "sandbox: container " + displayConfigKey(name) +
			" was made by an older version and still uses a start file from the shared folder; stop its session and start it again"})
	}
	return warnings
}

// Overrides use the metadata name, never the session title.
func doctorConductorWarnings(cfg *session.UserConfig) []configWarning {
	if len(cfg.Conductors) == 0 {
		return nil
	}
	conductors, err := session.ConductorNamesForDoctor()
	if err != nil {
		return nil
	}
	known := make(map[string]bool)
	for _, name := range conductors {
		known[name] = true
	}
	names := slices.Sorted(maps.Keys(known))
	var warnings []configWarning
	for _, name := range slices.Sorted(maps.Keys(cfg.Conductors)) {
		if known[name] {
			continue
		}
		msg := "config: [conductors." + displayConfigKey(name) + "] names no conductor"
		if len(names) > 0 {
			// Start at the sorted insertion point to favor prefix matches.
			// Only format the displayed names, even for large inventories.
			const limit = 5
			at, _ := slices.BinarySearch(names, name)
			start := min(at, max(0, len(names)-limit))
			shown := names[start:min(start+limit, len(names))]
			var suggestions []string
			for _, candidate := range shown {
				suggestions = append(suggestions, displayConfigKey(candidate))
			}
			if more := len(names) - len(shown); more > 0 {
				suggestions = append(suggestions, strconv.Itoa(more)+" more")
			}
			msg += " (have: " + strings.Join(suggestions, ", ") + ")"
		}
		warnings = append(warnings, configWarning{State: "warning", Message: msg})
	}
	return warnings
}

func doctorGroupWarnings(cfg *session.UserConfig, roots session.StoreRootSelection, rootsErr error) []configWarning {
	if len(cfg.Groups) == 0 {
		return nil
	}

	known := make(map[string]bool)
	add := func(path string) {
		// A parent's overrides also apply to every descendant.
		for ; path != ""; path = getParentGroupPath(path) {
			known[path] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if rootsErr != nil || doctorStoredGroups(ctx, roots, add) != nil {
		return []configWarning{{State: "warning", Message: "config: group check incomplete (could not read all profile stores)"}}
	}
	for name, settings := range cfg.Groups {
		if settings.Create {
			// Like reconciliation, an empty canonical declaration adds nothing.
			add(session.CanonicalGroupPath(name))
		}
	}
	var warnings []configWarning
	for _, name := range slices.Sorted(maps.Keys(cfg.Groups)) {
		if known[name] {
			continue
		}
		// Only the two declarative fields use canonical paths. Any other
		// settings in the same section require an exact stored path.
		settings := cfg.Groups[name]
		if (settings.Create || settings.DefaultPath != "") && known[session.CanonicalGroupPath(name)] {
			settings.Create, settings.DefaultPath = false, ""
			if reflect.ValueOf(settings).IsZero() {
				continue
			}
		}
		msg := "config: [groups." + displayConfigKey(name) + "] names no group"
		warnings = append(warnings, configWarning{State: "warning", Message: msg})
	}
	return warnings
}

func doctorStoredGroups(ctx context.Context, roots session.StoreRootSelection, add func(string)) error {
	stored := func(path string) {
		if path == session.DefaultGroupName {
			path = session.DefaultGroupPath
		}
		add(path)
	}
	seen := make(map[string]bool)
	for _, root := range []session.StoreRootInfo{roots.Legacy, roots.XDG} {
		if !root.HasProfiles {
			continue
		}
		// Before profiles existed, sessions.json lived directly under the root.
		profiles := filepath.Join(root.Path, session.ProfilesDirName)
		entries, err := os.ReadDir(profiles)
		if os.IsNotExist(err) {
			if err := doctorLegacyGroups(root.Path, stored); err != nil {
				return err
			}
			add(session.DefaultGroupPath)
			continue
		} else if err != nil {
			return err
		}
		// The store-root count omits links. Include linked profile directories
		// in the group inventory without changing the root selection rule.
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
				continue
			}
			dir, err := filepath.EvalSymlinks(filepath.Join(profiles, entry.Name()))
			if err != nil {
				return err
			}
			if seen[dir] {
				continue
			}
			seen[dir] = true
			info, err := os.Stat(dir)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				continue
			}
			if err := doctorGroupPaths(ctx, dir, stored); err != nil {
				if os.IsNotExist(err) {
					continue
				} // directory without a store
				return err
			}
			add(session.DefaultGroupPath)
		}
	}
	return ctx.Err()
}

// Match NewStorageWithProfile's choice of migration source without migrating.
// A database with group rows but zero instances still accepts legacy JSON.
func doctorGroupPaths(ctx context.Context, dir string, add func(string)) error {
	path := filepath.Join(dir, "state.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return doctorLegacyGroups(dir, add)
	} else if err != nil {
		return err
	}
	db, err := statedb.OpenReadOnlyNoCreate(path)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.DB().QueryContext(ctx, "SELECT path, 0 FROM groups UNION ALL SELECT group_path, 1 FROM instances")
	if err != nil {
		return err
	}
	defer rows.Close()
	var hasInstances bool
	for rows.Next() {
		var path string
		var instance bool
		if err := rows.Scan(&path, &instance); err != nil {
			return err
		}
		hasInstances = hasInstances || instance
		add(path)
	}
	if err := rows.Err(); err != nil || hasInstances {
		return err
	}
	if err := doctorLegacyGroups(dir, add); !os.IsNotExist(err) {
		return err
	}
	return nil
}

func doctorLegacyGroups(dir string, add func(string)) error {
	path := filepath.Join(dir, "sessions.json")
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrInvalid
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var legacy struct {
		Groups    []struct{ Path string }
		Instances []struct {
			GroupPath string `json:"group_path"`
		}
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	for _, g := range legacy.Groups {
		add(g.Path)
	}
	for _, i := range legacy.Instances {
		add(i.GroupPath)
	}
	return nil
}
