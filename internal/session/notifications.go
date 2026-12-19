package session

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// NotificationEntry represents a waiting session in the notification bar
type NotificationEntry struct {
	SessionID    string
	TmuxName     string
	Title        string
	AssignedKey  string
	WaitingSince time.Time
	Status       Status // For icon rendering when show_all enabled
}

// NotificationManager tracks waiting sessions for the notification bar
type NotificationManager struct {
	entries      []*NotificationEntry // Ordered: newest first
	maxShown     int
	showAll      bool           // Show all sessions vs only waiting
	minimal      bool           // Show compact icon+count summary only (no names, no key bindings)
	statusCounts map[Status]int // Per-status counts across all sessions (for minimal mode)
	sortMode     string         // NotificationSortWaiting (default) or NotificationSortLastAccessed
	mu           sync.RWMutex
}

// NewNotificationManager creates a new notification manager
func NewNotificationManager(maxShown int, showAll, minimal bool) *NotificationManager {
	if maxShown <= 0 {
		maxShown = 6
	}
	return &NotificationManager{
		entries:      make([]*NotificationEntry, 0),
		maxShown:     maxShown,
		showAll:      showAll,
		minimal:      minimal,
		statusCounts: make(map[Status]int),
		sortMode:     NotificationSortWaiting,
	}
}

// SetSortMode sets the bar order from [notifications] sort (#2949).
// Unknown values fall back to NotificationSortWaiting.
func (nm *NotificationManager) SetSortMode(mode string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()
	nm.sortMode = normalizeNotificationSort(mode)
}

// IsMinimal reports whether this manager is in minimal (icon+count) mode.
// home.go uses this to skip key binding updates when minimal=true.
func (nm *NotificationManager) IsMinimal() bool {
	return nm.minimal
}

// Add registers a session as waiting (newest goes to position [0])
func (nm *NotificationManager) Add(inst *Instance) error {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	// Already tracked?
	for _, e := range nm.entries {
		if e.SessionID == inst.ID {
			return nil
		}
	}

	// Create entry
	tmuxName := ""
	if ts := inst.GetTmuxSession(); ts != nil {
		tmuxName = ts.TmuxName()
	}
	entry := &NotificationEntry{
		SessionID:    inst.ID,
		TmuxName:     tmuxName,
		Title:        inst.Title,
		WaitingSince: time.Now(),
	}

	// Prepend (newest first)
	nm.entries = append([]*NotificationEntry{entry}, nm.entries...)

	// Trim to max
	if len(nm.entries) > nm.maxShown {
		nm.entries = nm.entries[:nm.maxShown]
	}

	// Reassign keys (1, 2, 3, ...)
	nm.reassignKeys()

	return nil
}

// Remove removes a session from notifications
func (nm *NotificationManager) Remove(sessionID string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	for i, e := range nm.entries {
		if e.SessionID == sessionID {
			nm.entries = append(nm.entries[:i], nm.entries[i+1:]...)
			break
		}
	}

	// Reassign keys
	nm.reassignKeys()
}

// reassignKeys assigns keys 1-6 based on position
func (nm *NotificationManager) reassignKeys() {
	for i, e := range nm.entries {
		e.AssignedKey = fmt.Sprintf("%d", i+1)
	}
}

// GetEntries returns a copy of current entries (newest first)
func (nm *NotificationManager) GetEntries() []*NotificationEntry {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	result := make([]*NotificationEntry, len(nm.entries))
	copy(result, nm.entries)
	return result
}

// GetSessionByKey returns the entry for a given key (1-6)
func (nm *NotificationManager) GetSessionByKey(key string) *NotificationEntry {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	for _, e := range nm.entries {
		if e.AssignedKey == key {
			return e
		}
	}
	return nil
}

// Count returns number of notifications
func (nm *NotificationManager) Count() int {
	nm.mu.RLock()
	defer nm.mu.RUnlock()
	return len(nm.entries)
}

// Clear removes all notifications
func (nm *NotificationManager) Clear() {
	nm.mu.Lock()
	defer nm.mu.Unlock()
	nm.entries = make([]*NotificationEntry, 0)
}

// Has checks if a session is in notifications
func (nm *NotificationManager) Has(sessionID string) bool {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	for _, e := range nm.entries {
		if e.SessionID == sessionID {
			return true
		}
	}
	return false
}

// FormatBar returns the formatted status bar text
func (nm *NotificationManager) FormatBar() string {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	if nm.minimal {
		return nm.formatBarMinimal()
	}

	if len(nm.entries) == 0 {
		return ""
	}

	var parts []string
	for _, e := range nm.entries {
		var formatted string
		if nm.showAll {
			// Show status icon when in show_all mode
			icon := statusIcon(e.Status)
			formatted = fmt.Sprintf("[%s] %s %s", e.AssignedKey, icon, tmux.FormatLiteral(e.Title))
		} else {
			// Original format without icons (backward compatible)
			formatted = fmt.Sprintf("[%s] %s", e.AssignedKey, tmux.FormatLiteral(e.Title))
		}
		parts = append(parts, formatted)
	}

	return "⚡ " + strings.Join(parts, " ")
}

// statusColor returns the tmux fg color escape for a given status, matching the TUI palette.
func statusColor(status Status) string {
	switch status {
	case StatusRunning:
		return "#9ece6a" // green
	case StatusWaiting:
		return "#e0af68" // yellow
	case StatusIdle:
		return "#787fa0" // dim/muted
	case StatusError:
		return "#f7768e" // red
	case StatusStopped:
		return "#787fa0" // dim/muted (same as idle)
	default:
		return "#787fa0"
	}
}

// formatBarMinimal renders the compact icon+count format: ⚡ ● 2 │ ◐ 3 │ ○ 1  (with tmux colors)
// Called with nm.mu read lock already held.
func (nm *NotificationManager) formatBarMinimal() string {
	var parts []string
	// Treat "starting" as active work in minimal mode so launching sessions are visible.
	runningCount := nm.statusCounts[StatusRunning] + nm.statusCounts[StatusStarting]
	if runningCount > 0 {
		colored := fmt.Sprintf("#[fg=%s]%s %d#[default]", statusColor(StatusRunning), statusIcon(StatusRunning), runningCount)
		parts = append(parts, colored)
	}
	// Render remaining statuses in a consistent order.
	for _, s := range []Status{StatusWaiting, StatusIdle, StatusStopped, StatusError} {
		if n := nm.statusCounts[s]; n > 0 {
			colored := fmt.Sprintf("#[fg=%s]%s %d#[default]", statusColor(s), statusIcon(s), n)
			parts = append(parts, colored)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "⚡ " + strings.Join(parts, " │ ") + "  "
}

// statusIcon returns the Unicode icon for a given session status
func statusIcon(status Status) string {
	switch status {
	case StatusRunning:
		return "●"
	case StatusWaiting:
		return "◐"
	case StatusIdle:
		return "○"
	case StatusError:
		return "✕"
	case StatusStopped:
		return "■"
	default:
		return "○"
	}
}

// SyncFromInstances updates notifications based on current instance states
// Call this periodically to sync with actual session statuses
func (nm *NotificationManager) SyncFromInstances(instances []*Instance, currentSessionID string) (added, removed []string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	// Always compute per-status counts across all non-current sessions (used by minimal mode)
	counts := make(map[Status]int)
	for _, inst := range instances {
		if inst.ID != currentSessionID {
			counts[inst.GetStatusThreadSafe()]++
		}
	}
	nm.statusCounts = counts

	// Minimal mode: counts are all we need; entries stay empty (no key bindings)
	if nm.minimal {
		return nil, nil
	}

	// Build set of sessions to show (based on showAll mode)
	var sessionSet map[string]*Instance
	if nm.showAll {
		// Show all sessions (excluding current)
		sessionSet = make(map[string]*Instance)
		for _, inst := range instances {
			if inst.ID != currentSessionID {
				sessionSet[inst.ID] = inst
			}
		}
	} else {
		// Show only waiting sessions (backward compatible)
		sessionSet = make(map[string]*Instance)
		for _, inst := range instances {
			if inst.GetStatusThreadSafe() == StatusWaiting && inst.ID != currentSessionID {
				sessionSet[inst.ID] = inst
			}
		}
	}

	// Remove entries that are no longer in the session set
	newEntries := make([]*NotificationEntry, 0)
	for _, e := range nm.entries {
		if inst, stillPresent := sessionSet[e.SessionID]; stillPresent {
			// Update status for existing entries
			e.Status = inst.GetStatusThreadSafe()
			newEntries = append(newEntries, e)
			delete(sessionSet, e.SessionID) // Don't re-add
		} else {
			removed = append(removed, e.SessionID)
		}
	}
	nm.entries = newEntries

	// Add new sessions to entries
	for _, inst := range sessionSet {
		tmuxName := ""
		if ts := inst.GetTmuxSession(); ts != nil {
			tmuxName = ts.TmuxName()
		}
		entry := &NotificationEntry{
			SessionID:    inst.ID,
			TmuxName:     tmuxName,
			Title:        inst.GetTitleThreadSafe(), // a web rename writes it under mu (#3639)
			WaitingSince: inst.GetWaitingSince(),
			Status:       inst.GetStatusThreadSafe(),
		}
		nm.entries = append(nm.entries, entry)
		added = append(added, inst.ID)
	}

	if nm.sortMode == NotificationSortLastAccessed {
		// #2949: most recently attached first, like Alt+Tab. Read the access
		// time fresh on every sync so entries already on the bar move when the
		// user attaches to them. Never-accessed sessions (zero time) sort last;
		// ties keep the waiting order.
		accessed := make(map[string]time.Time, len(instances))
		for _, inst := range instances {
			accessed[inst.ID] = inst.GetLastAccessedAtThreadSafe()
		}
		sort.SliceStable(nm.entries, func(i, j int) bool {
			ai, aj := accessed[nm.entries[i].SessionID], accessed[nm.entries[j].SessionID]
			if !ai.Equal(aj) {
				return ai.After(aj)
			}
			return nm.entries[i].WaitingSince.After(nm.entries[j].WaitingSince)
		})
	} else {
		// Sort ALL entries by WaitingSince (newest first)
		// This ensures correct ordering regardless of how entries were added
		sort.Slice(nm.entries, func(i, j int) bool {
			return nm.entries[i].WaitingSince.After(nm.entries[j].WaitingSince)
		})
	}

	// Trim to maxShown (keeps the first sessions in the chosen order)
	if len(nm.entries) > nm.maxShown {
		nm.entries = nm.entries[:nm.maxShown]
	}

	// Reassign keys
	nm.reassignKeys()

	return added, removed
}
