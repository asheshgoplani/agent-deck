package session

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// DiscoverExistingTmuxSessions finds all tmux sessions and converts them to instances
func DiscoverExistingTmuxSessions(existingInstances []*Instance) ([]*Instance, error) {
	// Get all tmux sessions
	tmuxSessions, err := tmux.DiscoverAllTmuxSessions()
	if err != nil {
		return nil, err
	}

	// Build a map of existing sessions by tmux name
	existingMap := make(map[string]bool)
	for _, inst := range existingInstances {
		if inst.GetTmuxSession() != nil {
			existingMap[inst.GetTmuxSession().Name] = true
		}
		// Also track by title
		existingMap[inst.Title] = true
	}

	profile := sessionProfileEnvValue()
	var discovered []*Instance
	for _, sess := range tmuxSessions {
		// Skip if already tracked
		if existingMap[sess.Name] || existingMap[sess.DisplayName] {
			continue
		}
		foreign, err := tmuxOwnedByOtherProfile(sess, profile)
		if err != nil || foreign {
			continue
		}

		// For orphaned agent-deck sessions, extract the original title from the tmux name
		// Format: agentdeck_<title>_<hash> -> extract <title>
		title := sess.DisplayName
		groupPath := ""
		isOrphaned := false
		if strings.HasPrefix(sess.Name, tmux.SessionPrefix) {
			isOrphaned = true
			// Extract title from session name: agentdeck_<title>_<8-char-hash>
			namePart := strings.TrimPrefix(sess.Name, tmux.SessionPrefix)
			if lastUnderscore := strings.LastIndex(namePart, "_"); lastUnderscore > 0 {
				title = namePart[:lastUnderscore]
			} else {
				title = namePart
			}
			// Put orphaned sessions in a "Recovered" group so user knows they were recovered
			groupPath = "recovered"
		}

		// Create instance for discovered session
		projectPath := sess.WorkDir
		if projectPath == "" {
			projectPath = "~"
		}

		// Enable mouse mode for proper scrolling in imported sessions
		// Ignore errors - non-fatal, older tmux versions may not support all options
		_ = sess.EnableMouseMode()

		// Determine tool type - for orphaned agent-deck sessions, assume claude (most common)
		tool := detectToolFromName(title)
		if isOrphaned && tool == "shell" {
			tool = "claude" // Most agent-deck sessions are Claude sessions
		}

		inst := &Instance{
			ID:             GenerateID(),
			Title:          title,
			ProjectPath:    projectPath,
			GroupPath:      groupPath,
			Status:         StatusIdle,
			Tool:           tool,
			TmuxSocketName: sess.SocketName, // Inherit from the tmux session we discovered (#687)
			tmuxSession:    sess,
		}
		_ = inst.UpdateStatus()
		discovered = append(discovered, inst)
	}

	return discovered, nil
}

// UntrackedTmuxSession describes a live tmux session carrying the
// agentdeck_ prefix that is not referenced by any tracked (non-archived)
// instance — a leftover from a crash, or the old side of a "Restart with
// new session ID" whose tmux process was never torn down.
type UntrackedTmuxSession struct {
	Name        string
	Age         time.Duration
	PaneCommand string
}

// UntrackedTmuxSessions reports live agentdeck_-prefixed tmux sessions that
// are not part of the tracked set (the same set VisibleInstances/list --json
// enumerates). It never tears anything down — the caller (doctor/health)
// only surfaces the list so the operator can decide.
func UntrackedTmuxSessions(instances []*Instance) ([]UntrackedTmuxSession, error) {
	tmuxSessions, err := tmux.DiscoverAllTmuxSessions()
	if err != nil {
		return nil, err
	}

	tracked := make(map[string]bool)
	for _, inst := range VisibleInstances(instances) {
		if ts := inst.GetTmuxSession(); ts != nil && ts.TmuxName() != "" {
			tracked[ts.TmuxName()] = true
		}
	}

	var untracked []UntrackedTmuxSession
	for _, sess := range tmuxSessions {
		if !strings.HasPrefix(sess.Name, tmux.SessionPrefix) {
			continue
		}
		if tracked[sess.Name] {
			continue
		}
		age := time.Duration(0)
		if !sess.Created.IsZero() {
			age = time.Since(sess.Created)
		}
		untracked = append(untracked, UntrackedTmuxSession{
			Name:        sess.Name,
			Age:         age,
			PaneCommand: sess.Command,
		})
	}
	return untracked, nil
}

// GroupByProject groups sessions by their parent project directory
func GroupByProject(instances []*Instance) map[string][]*Instance {
	groups := make(map[string][]*Instance)

	for _, inst := range instances {
		// Extract parent directory name
		projectName := extractProjectName(inst.ProjectPath)
		groups[projectName] = append(groups[projectName], inst)
	}

	return groups
}

// FilterByQuery filters sessions by title, project path, tool, or status.
// Text matches substrings with a query-length-dependent Levenshtein tolerance:
// zero edits for 1–3 characters, one for 4–5, and two for longer queries.
// Supports status filters: "waiting", "running", "idle", "error"
func FilterByQuery(instances []*Instance, query string) []*Instance {
	if query == "" {
		return instances
	}

	query = strings.ToLower(strings.TrimSpace(query))

	// Check for status filters
	statusFilters := map[string]Status{
		"waiting": StatusWaiting,
		"running": StatusRunning,
		"idle":    StatusIdle,
		"error":   StatusError,
		"stopped": StatusStopped,
	}

	// If query matches a status filter exactly, filter by status. The help
	// overlay and tui-reference.md write the words as "/waiting": the search
	// box is opened with "/", so a second, typed slash is accepted too.
	if status, ok := statusFilters[strings.TrimPrefix(query, "/")]; ok {
		return filterByStatus(instances, status)
	}

	// Local fuzzy search on title, path, tool. Results are ranked by edit
	// distance (stable, so ties keep instance order): exact substring matches
	// come first, so Enter on a fully typed name selects that session rather
	// than an earlier fuzzy neighbour.
	type scored struct {
		inst *Instance
		dist int
	}
	matches := make([]scored, 0)

	for _, inst := range instances {
		best := -1
		for _, field := range []string{inst.Title, inst.ProjectPath, inst.Tool} {
			if d, ok := localQueryDistance(field, query); ok && (best < 0 || d < best) {
				best = d
			}
		}
		if best >= 0 {
			matches = append(matches, scored{inst: inst, dist: best})
		}
	}

	sort.SliceStable(matches, func(i, j int) bool { return matches[i].dist < matches[j].dist })

	filtered := make([]*Instance, len(matches))
	for i, m := range matches {
		filtered[i] = m.inst
	}
	return filtered
}

// matchesLocalQuery compares a normalized query with any substring of text.
// A zero-cost start at each text position preserves substring search while
// allowing up to two insertions, deletions, or substitutions for longer queries.
// Short queries use a smaller tolerance to avoid matching nearly every session.
// Work on runes so non-ASCII characters count as single edits, not multiple
// UTF-8 bytes.
func matchesLocalQuery(text, query string) bool {
	_, ok := localQueryDistance(text, query)
	return ok
}

// localQueryDistance returns the smallest edit distance between query and any
// substring of text, and whether it is within the query's tolerance. An exact
// substring match has distance 0.
func localQueryDistance(text, query string) (int, bool) {
	text = strings.ToLower(text)
	if strings.Contains(text, query) {
		return 0, true
	}
	if text == "" {
		return 0, false
	}
	queryRunes := []rune(query)
	tolerance := 2
	if len(queryRunes) <= 3 {
		return 0, false // Short queries must match the exact substring check above.
	}
	if len(queryRunes) <= 5 {
		tolerance = 1
	}
	previous := make([]int, len(queryRunes)+1)
	current := make([]int, len(previous))
	for i := range previous {
		previous[i] = i
	}
	best := tolerance + 1
	for _, char := range text {
		current[0] = 0
		for i, queryChar := range queryRunes {
			cost := 0
			if char != queryChar {
				cost = 1
			}
			current[i+1] = min(previous[i+1]+1, current[i]+1, previous[i]+cost)
		}
		if d := current[len(queryRunes)]; d < best {
			best = d
		}
		previous, current = current, previous
	}
	if best <= tolerance {
		return best, true
	}
	return 0, false
}

// filterByStatus returns only instances with the specified status
func filterByStatus(instances []*Instance, status Status) []*Instance {
	filtered := make([]*Instance, 0)
	for _, inst := range instances {
		if inst.Status == status {
			filtered = append(filtered, inst)
		}
	}
	return filtered
}

// detectToolFromName tries to detect tool type from session name
func detectToolFromName(name string) string {
	nameLower := strings.ToLower(name)

	if strings.Contains(nameLower, "claude") {
		return "claude"
	}
	if strings.Contains(nameLower, "gemini") {
		return "gemini"
	}
	if strings.Contains(nameLower, "opencode") || strings.Contains(nameLower, "open-code") {
		return "opencode"
	}
	if strings.Contains(nameLower, "codex") {
		return "codex"
	}

	return "shell"
}

// extractProjectName extracts the parent directory name from a path
func extractProjectName(projectPath string) string {
	// Clean the path and split into parts
	cleanPath := filepath.Clean(projectPath)
	parts := strings.Split(cleanPath, string(filepath.Separator))

	// Filter out empty parts
	var filteredParts []string
	for _, part := range parts {
		if part != "" {
			filteredParts = append(filteredParts, part)
		}
	}

	// For /home/user/projects/devops, we want "projects" (second-to-last)
	if len(filteredParts) >= 2 {
		return filteredParts[len(filteredParts)-2]
	}

	// Fallback to the last part
	if len(filteredParts) > 0 {
		return filteredParts[len(filteredParts)-1]
	}

	return "unknown"
}

// ImportableTmuxSessions lists the live tmux sessions on the default socket
// that another agent-deck profile does not own: the candidates `agent-deck
// discover` offers for import. Unlike DiscoverExistingTmuxSessions it only
// reads: it never sets a tmux option and builds no Instance. Filtering out
// the sessions this profile already tracks is the caller's.
func ImportableTmuxSessions(profile string) ([]*tmux.Session, error) {
	tmuxSessions, err := tmux.DiscoverAllTmuxSessions()
	if err != nil {
		return nil, err
	}
	var out []*tmux.Session
	for _, sess := range tmuxSessions {
		foreign, err := tmuxOwnedByOtherProfile(sess, profile)
		if err != nil || foreign {
			continue
		}
		out = append(out, sess)
	}
	return out, nil
}
