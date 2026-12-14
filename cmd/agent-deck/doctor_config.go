package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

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

// ListConductors spans profiles. Overrides use the name, never the session title.
func doctorConductorWarnings(cfg *session.UserConfig) []configWarning {
	if len(cfg.Conductors) == 0 {
		return nil
	}
	conductors, err := session.ListConductors()
	if err != nil {
		return nil
	}
	known := make(map[string]bool)
	for _, c := range conductors {
		known[c.Name] = true
	}
	names := slices.Sorted(maps.Keys(known))
	for i, name := range names {
		names[i] = displayConfigKey(name)
	}
	var warnings []configWarning
	for _, name := range slices.Sorted(maps.Keys(cfg.Conductors)) {
		if known[name] {
			continue
		}
		msg := "config: [conductors." + displayConfigKey(name) + "] names no conductor"
		if len(names) > 0 {
			msg += " (have: " + strings.Join(names, ", ") + ")"
		}
		warnings = append(warnings, configWarning{State: "warning", Message: msg})
	}
	return warnings
}

func doctorGroupWarnings(cfg *session.UserConfig) []configWarning {
	var warnings []configWarning
	if len(cfg.Groups) == 0 {
		return warnings
	}

	// An unreadable profile cannot establish that a group is absent everywhere.
	profiles, err := session.ListProfiles()
	if err != nil {
		return warnings
	}
	known := make(map[string]bool)
	add := func(path string) {
		if path == "" || path == session.DefaultGroupName {
			path = session.DefaultGroupPath
		}
		// A parent's overrides also apply to every descendant.
		for ; path != ""; path = getParentGroupPath(path) {
			known[path] = true
		}
	}
	for _, profile := range profiles {
		if err := doctorGroupPaths(profile, add); err != nil {
			return warnings
		}
	}
	for name, settings := range cfg.Groups {
		if settings.Create {
			add(session.CanonicalGroupPath(name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Groups)) {
		// Ordinary overrides use exact paths. Declarative groups also
		// resolve default_path and create against the canonical path.
		settings := cfg.Groups[name]
		if known[name] || (settings.Create || settings.DefaultPath != "") && known[session.CanonicalGroupPath(name)] {
			continue
		}
		msg := "config: [groups." + displayConfigKey(name) + "] names no group"
		warnings = append(warnings, configWarning{State: "warning", Message: msg})
	}
	return warnings
}

// Read only paths, including empty groups and groups implied by sessions.
// Opening normal storage would migrate legacy profiles and run startup cleanup.
func doctorGroupPaths(profile string, add func(string)) error {
	path, err := session.GetDBPathForProfile(profile)
	if err != nil {
		return err
	}
	db, err := statedb.OpenReadOnlyNoCreate(path)
	if os.IsNotExist(err) {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "sessions.json"))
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
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.DB().Query("SELECT path FROM groups UNION SELECT group_path FROM instances")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return err
		}
		add(path)
	}
	return rows.Err()
}
