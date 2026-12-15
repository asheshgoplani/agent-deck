package update

import (
	"bytes"
	"encoding/xml"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/unitenv"
)

// The off-mode heal of agent-deck's other background services.
//
// A notify daemon, conductor heartbeat or standing-orders unit (or plist)
// written by an older version passes no XDG_CONFIG_HOME. Under a custom
// XDG_CONFIG_HOME whose config.toml turns updates off, such a service
// reads the default config.toml instead, and the notify daemon keeps
// checking and installing. The off-mode heal that points the update timer
// at this run's config.toml (PlanRepointWhenOff) points these at it too,
// by the same rule: only a service that reads another config.toml that
// does not turn updates off (or cannot be told), only a file that exists,
// with a backup, never an install.

// ServiceFile is an installed background service (other than the update
// timer) the off-mode heal may point at this run's config.toml.
type ServiceFile struct {
	// What names it in the note ("notify daemon").
	What string
	// Path is its systemd user unit (Linux) or launchd plist (macOS).
	Path string
	// Unit is the systemd unit name (default: the file's name).
	Unit string
	// Label is the launchd label (default: the file's name without
	// .plist).
	Label string
}

func (s ServiceFile) unit() string {
	if s.Unit != "" {
		return s.Unit
	}
	return filepath.Base(s.Path)
}

func (s ServiceFile) label() string {
	if s.Label != "" {
		return s.Label
	}
	return strings.TrimSuffix(filepath.Base(s.Path), ".plist")
}

// serviceHeal is one service the heal rewrites.
type serviceHeal struct {
	s       ServiceFile
	content []byte
	dropIns []string
}

// WithServiceHealWhenOff adds to an off-mode plan (PlanRepointWhenOff)
// the steps that point each installed service at this run's config.toml.
//
// The edit is minimal, so the owner's binary path, schedule and other
// settings stay: a systemd unit gets one Environment="XDG_CONFIG_HOME=..."
// line at the end of its [Service] section (the last assignment wins) and
// every drop-in in its <unit>.d that sets the variable, resets the
// environment or cannot be read is moved to a backup; a plist gets its
// EnvironmentVariables XDG_CONFIG_HOME entry set. Each old file is moved to
// a timestamped backup beside it first. A file the edit cannot point here
// is left as found and named in the note.
//
// Linux: one `systemctl --user daemon-reload`, then `systemctl --user
// try-restart --no-block <unit>` for each rewritten unit `is-active` calls
// active (restart only while it still runs; --no-block, so the notify
// daemon can heal its own unit without waiting on itself). Timers are not
// touched and nothing is enabled or started. Without a user manager the
// files are rewritten and nothing is run.
//
// macOS: a rewritten plist that `launchctl print` finds loaded is
// reloaded (bootout, then bootstrap into gui/<uid>). The plist of this
// process's own launchd job is not touched (the next run outside it heals
// it), and from the launchd Background domain no plist is touched (a
// reload there evicts the job cross-domain).
//
// Read-only, like PlanRepointWhenOff: it asks the init system only when a
// file needs the rewrite.
func WithServiceHealWhenOff(c TimerConfig, r Runner, p TimerEnsurePlan, services []ServiceFile) TimerEnsurePlan {
	// The services are the default deck's: a deck run with AGENT_DECK_HOME
	// never repoints or restarts them.
	if err := agentpaths.DefaultDeckOnly("the background service heal"); err != nil {
		updateLog.Debug("service_heal_skipped_custom_home", slog.String("reason", err.Error()))
		return p
	}
	if r == nil || c.configHomeErr() != nil || (c.GOOS != "linux" && c.GOOS != "darwin") {
		return p
	}
	ours := timerConfigHome(c.ConfigHome)
	var heals []serviceHeal
	var notes []string
	for _, s := range services {
		data, err := os.ReadFile(s.Path)
		if err != nil {
			continue // only a file that exists is healed
		}
		var carried string
		var known bool
		if c.GOOS == "linux" {
			carried, known = systemdUnitConfigHome(filepath.Dir(s.Path), filepath.Base(s.Path), string(data))
		} else {
			carried, known = plistConfigHome(data)
		}
		carried = timerConfigHome(carried)
		if known && (sameConfigHome(carried, ours) || (c.ConfigOff != nil && c.ConfigOff(carried))) {
			continue
		}
		h, ok := planServiceEdit(c.GOOS, s, data, ours)
		if !ok {
			notes = append(notes, "left "+s.Path+" as found: cannot point it at this run's config.toml")
			continue
		}
		if c.GOOS == "darwin" && c.LaunchdJob != "" && s.label() == c.LaunchdJob {
			notes = append(notes, "left "+s.Path+": running inside its own job; the next run outside it rewrites it")
			continue
		}
		heals = append(heals, h)
	}
	if len(heals) > 0 && c.GOOS == "darwin" {
		if out, _ := r.Run("launchctl", "managername"); strings.TrimSpace(out) == "Background" {
			notes = append(notes, "left the background services' plists as found: a reload from the launchd Background domain would evict them")
			heals = nil
		}
	}
	if len(heals) > 0 {
		stamp := c.now().UTC().Format("20060102-150405")
		var steps []Step
		var paths []string
		for _, h := range heals {
			for _, d := range h.dropIns {
				to := uniqueBackupPath(d + legacyBackupSuffix + stamp)
				steps = append(steps, Step{Desc: "back up drop-in of " + h.s.What, MovePath: d, MoveTo: to})
				p.Result.Backups = append(p.Result.Backups, to)
			}
			to := uniqueBackupPath(h.s.Path + legacyBackupSuffix + stamp)
			steps = append(steps,
				Step{Desc: "back up " + h.s.What, MovePath: h.s.Path, MoveTo: to},
				Step{Desc: "write " + h.s.What, WritePath: h.s.Path, Content: h.content, Mode: 0o644})
			p.Result.Backups = append(p.Result.Backups, to)
			paths = append(paths, h.s.Path)
		}
		if c.GOOS == "linux" {
			if reason := systemdUserBusUnavailable(r); reason != "" {
				notes = append(notes, reason+"; the rewritten units load when it starts")
			} else {
				steps = append(steps, Step{Desc: "reload systemd", Argv: []string{"systemctl", "--user", "daemon-reload"}})
				for _, h := range heals {
					if active, _ := systemdUnitActive(r, h.s.unit()); active {
						steps = append(steps, Step{Desc: "restart " + h.s.What, Argv: []string{"systemctl", "--user", "try-restart", "--no-block", h.s.unit()}})
					}
				}
			}
		} else {
			for _, h := range heals {
				target := launchctlTarget(c.UID, h.s.label())
				if _, err := r.Run("launchctl", "print", target); err != nil {
					continue // not loaded: the file is read when it is
				}
				steps = append(steps,
					Step{Desc: "unload " + h.s.What, Argv: []string{"launchctl", "bootout", target}, Tolerate: launchctlNotLoaded},
					Step{Desc: "load " + h.s.What, Argv: []string{"launchctl", "bootstrap", launchctlDomain(c.UID), h.s.Path}})
			}
		}
		p.Steps = append(p.Steps, steps...)
		p.Result.Services = append(p.Result.Services, paths...)
		notes = append([]string{"background services now read this run's config.toml: " + strings.Join(paths, ", ")}, notes...)
	}
	if len(notes) > 0 {
		if p.Result.Note != "" {
			notes = append([]string{p.Result.Note}, notes...)
		}
		p.Result.Note = strings.Join(notes, "; ")
	}
	return p
}

// planServiceEdit renders s pointed at configHome and checks the result
// reads it back; ok is false when it cannot.
func planServiceEdit(goos string, s ServiceFile, data []byte, configHome string) (serviceHeal, bool) {
	h := serviceHeal{s: s}
	if goos == "linux" {
		unit, ok := setSystemdConfigHome(string(data), configHome)
		if !ok {
			return h, false
		}
		if v, known := systemdApplyConfigHome(unit, ""); !known || !sameConfigHome(timerConfigHome(v), configHome) {
			return h, false
		}
		h.content = []byte(unit)
		h.dropIns = systemdConfigHomeDropIns(filepath.Dir(s.Path), filepath.Base(s.Path))
		return h, true
	}
	plist, ok := setPlistConfigHome(data, configHome)
	if !ok {
		return h, false
	}
	if v, known := plistConfigHome(plist); !known || !sameConfigHome(timerConfigHome(v), configHome) {
		return h, false
	}
	h.content = plist
	return h, true
}

// setSystemdConfigHome adds an Environment= line passing configHome at the
// end of the unit's (last) [Service] section; ok is false when it has none.
func setSystemdConfigHome(unit, configHome string) (string, bool) {
	lines := strings.SplitAfter(unit, "\n")
	section, insertAt := "", -1
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "["):
			section = line
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case section == "[Service]":
			insertAt = i + 1
		}
		if line == "[Service]" {
			insertAt = i + 1
		}
	}
	if insertAt < 0 {
		return "", false
	}
	if insertAt > 0 && !strings.HasSuffix(lines[insertAt-1], "\n") {
		lines[insertAt-1] += "\n"
	}
	entry := unitenv.SystemdLine(unitenv.ConfigHomeEnv, configHome)
	out := strings.Join(lines[:insertAt], "") + entry + strings.Join(lines[insertAt:], "")
	return out, true
}

// plistConfigHome reads the XDG_CONFIG_HOME a plist's
// EnvironmentVariables pass ("" for none); known is false for a plist
// that does not parse.
func plistConfigHome(data []byte) (string, bool) {
	root, err := plistRootDict(xml.NewDecoder(bytes.NewReader(data)))
	if err != nil {
		return "", false
	}
	env, _ := root["EnvironmentVariables"].(map[string]any)
	v, _ := env[ConfigHomeEnv].(string)
	return v, true
}

// setPlistConfigHome sets the XDG_CONFIG_HOME entry of a plist's top-level
// EnvironmentVariables dict to configHome: the value of an existing
// <string> entry is replaced, else an entry is added before the dict's
// end. Everything else stays byte for byte. ok is false when the plist
// has no such dict (or one written as <dict/>), the entry is not a
// <string>, or it does not parse.
func setPlistConfigHome(data []byte, configHome string) ([]byte, bool) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var (
		stack                       []string
		text                        strings.Builder
		rootKey, envKey             string
		inEnv, envDone, valIsTarget bool
		valStart, valEnd, dictEnd   int64 = -1, -1, -1
		curValStart                 int64
	)
	for {
		before := dec.InputOffset()
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			depth := len(stack)
			text.Reset()
			switch {
			case depth == 3 && !envDone && t.Name.Local == "dict" && rootKey == plistEnvKey && stack[1] == "dict":
				inEnv = true
			case inEnv && depth == 4 && t.Name.Local != "key" && envKey == ConfigHomeEnv:
				if t.Name.Local != "string" {
					return nil, false
				}
				valIsTarget, curValStart = true, dec.InputOffset()
				if bytes.HasSuffix(data[:curValStart], []byte("/>")) {
					return nil, false // <string/>
				}
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			depth := len(stack)
			switch {
			case depth == 3 && t.Name.Local == "key" && stack[1] == "dict":
				rootKey = text.String()
			case depth == 3 && inEnv && t.Name.Local == "dict":
				if bytes.HasSuffix(data[:before], []byte("/>")) {
					return nil, false // <dict/>
				}
				inEnv, envDone, dictEnd = false, true, before
			case depth == 3:
				rootKey = ""
			case inEnv && depth == 4 && t.Name.Local == "key":
				envKey = text.String()
			case inEnv && depth == 4:
				if valIsTarget {
					valStart, valEnd, valIsTarget = curValStart, before, false
				}
				envKey = ""
			}
			stack = stack[:len(stack)-1]
		}
	}
	value := []byte(unitenv.XMLText(configHome))
	switch {
	case valStart >= 0:
		return concatBytes(data[:valStart], value, data[valEnd:]), true
	case dictEnd >= 0:
		at := int(dictEnd)
		for at > 0 && (data[at-1] == ' ' || data[at-1] == '\t' || data[at-1] == '\n' || data[at-1] == '\r') {
			at--
		}
		return concatBytes(data[:at], []byte(unitenv.LaunchdEntry(ConfigHomeEnv, configHome)), data[at:]), true
	}
	return nil, false
}

// plistEnvKey is the plist key of a job's environment.
const plistEnvKey = "EnvironmentVariables"

func concatBytes(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
