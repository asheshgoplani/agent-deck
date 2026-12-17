package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/asheshgoplani/agent-deck/internal/git"
)

// ErrGroupAlreadyExists is returned by RenameGroup when the target path collides with an existing group.
var ErrGroupAlreadyExists = errors.New("group already exists at target path")

// ErrGroupNotFound is returned by RenameGroup when oldPath does not resolve to an existing group.
var ErrGroupNotFound = errors.New("group not found")

// DefaultGroupName is the display name for the default group where ungrouped sessions go
const DefaultGroupName = "My Sessions"

// DefaultGroupPath is the normalized path for the default group (used for lookups and protection)
const DefaultGroupPath = "my-sessions"

// ItemType represents the type of item in the flattened list
type ItemType int

const (
	ItemTypeGroup ItemType = iota
	ItemTypeSession
	ItemTypeRemoteGroup
	ItemTypeRemoteSession
	ItemTypeWindow
	ItemTypeDivider // Non-selectable separator between view-mode sections (running-on-top, etc.)
)

// Item represents a single item in the flattened group tree view
type Item struct {
	Type          ItemType
	Group         *Group
	Session       *Instance
	RemoteSession *RemoteSessionInfo // Set for ItemTypeRemoteSession/ItemTypeRemoteGroup
	RemoteName    string             // Remote name for remote items
	Level         int                // Indentation level (0 for root groups, 1 for sessions)
	Path          string             // Group path for this item
	// IsLastInGroup, IsLastSubSession and ParentIsLastInGroup are set here for
	// cursor navigation but are TEMPORARY for the TUI: rebuildFlatItems calls
	// RecomputeTreeConnectors on the final visible list (after archived/status
	// filtering and view-mode partitioning), which recomputes all three from
	// scratch. Do not trust these three fields' values here for tree rendering.
	IsLastInGroup       bool   // True if this is the last session in its group (for tree rendering)
	RootGroupNum        int    // Pre-computed root group number for hotkey display (1-9, 0 if not a root group)
	IsSubSession        bool   // True if this session has a parent session
	IsLastSubSession    bool   // True if this is the last sub-session of its parent (for tree rendering)
	ParentIsLastInGroup bool   // True if parent session is last top-level item (for tree line rendering)
	IsWindow            bool   // True for ItemTypeWindow items
	IsLastWindow        bool   // True if last window of parent session
	WindowIndex         int    // Tmux window index (for ItemTypeWindow)
	WindowID            string // Stable tmux window id, e.g. "@12" (for ItemTypeWindow)
	WindowName          string // Tmux window name (for ItemTypeWindow)
	WindowSessionID     string // Parent session ID (for ItemTypeWindow)
	WindowTool          string // Detected tool in this window (claude, gemini, etc.)
	CreatingID          string // Non-empty for placeholder items (worktree creation in progress)
	CreatingTitle       string // Display title for creating placeholder
	CreatingTool        string // Tool for creating placeholder
	DividerLabel        string // Label shown on an ItemTypeDivider row (e.g. "idle / done")
}

// DrawsNested reports whether a session row is drawn nested under a parent
// session row, one level deeper than its group's top-level rows. IsSubSession
// alone does not say that: a sub-session whose parent is in another group, is
// gone, or is in the other archive partition keeps the flag (its parent link
// still routes events) but Flatten emits it at top-level depth (#2995).
// Renderers that draw the child layout (gutter, selection arrow) must ask
// this, not IsSubSession (#3169). The web sidebar uses the same depth rule.
func (it Item) DrawsNested() bool {
	return it.IsSubSession && it.Level > GetGroupLevel(it.Path)+1
}

// IsCreatingPlaceholder reports whether this row is a still-creating session
// placeholder: a session-typed row whose *Instance has not been created yet
// (Session == nil). Mutations (move/rename/fork) must be refused on such rows —
// dereferencing the nil Instance panics (#1540). This is the single model-layer
// predicate that generalizes the per-call-site nil guards.
func (it Item) IsCreatingPlaceholder() bool {
	return it.Type == ItemTypeSession && it.Session == nil
}

// Group represents a group of sessions
type Group struct {
	storageSnapshot atomic.Pointer[groupStorageSnapshot]
	saveOwner       *Group
	derived         bool

	Name        string
	Path        string // Full path like "projects" or "projects/devops"
	Expanded    bool
	Sessions    []*Instance
	Order       int
	DefaultPath string // Explicit default path for new sessions in this group
	// MaxConcurrent caps simultaneous running sessions in this group (v1.9.1).
	// 0 = unlimited (legacy default for groups predating this field); 1 = serial
	// (default for newly-created groups); N>=2 = bounded parallelism. Negative
	// values are treated as unlimited (explicit opt-out).
	MaxConcurrent int
}

// GroupTree manages hierarchical session organization
type GroupTree struct {
	groupDeletes  *groupDeletionQueue
	frozenDeletes bool
	savedDeletes  []*groupDeletion

	Groups    map[string]*Group // path -> group
	GroupList []*Group          // Ordered list of groups
	Expanded  map[string]bool   // Collapsed state persistence

	// DefaultMaxConcurrent is the max_concurrent value copied into groups
	// created via CreateGroup/CreateSubgroup. nil → built-in serial default (1),
	// preserving v1.9.1 behavior when [group_defaults] is unset. Seeded by the
	// command/UI layer from [group_defaults].max_concurrent before a create; an
	// explicit `group create --max-concurrent` flag still wins per-group.
	DefaultMaxConcurrent *int
}

// actionablePriority maps a session.Status to an "attention-needed" rank
// used by SortInstancesByActionable. Lower = more actionable = surfaces
// higher in the in-group list (issue #857).
//
// Buckets:
//
//	0  error                       (something broke, look at me)
//	1  waiting                     (model done, awaiting user input)
//	2  running, starting           (model actively working)
//	3  idle, queued, "" (unset)    (nothing to do; "" matches legacy
//	                                instances persisted before this field
//	                                was widely populated — TestSessionOrder*
//	                                rely on this neutral default)
//	4  stopped                     (user-parked, bottom of pile)
//
// Any future Status value not enumerated above defaults to 5 so it sorts
// after every known bucket rather than silently slotting into "idle".
func actionablePriority(s Status) int {
	switch s {
	case StatusError:
		return 0
	case StatusWaiting:
		return 1
	case StatusRunning, StatusStarting:
		return 2
	case StatusIdle, StatusQueued, "":
		return 3
	case StatusStopped:
		return 4
	}
	return 5
}

// GroupSort* are the within-group sort modes, stored as strings because they
// come from the `group_sort` config key and from ui_state. `creation` keeps the
// stored Order (the K/J manual order) and is the default; every other mode
// recomputes the order on every Flatten, so switching modes is live.
const (
	GroupSortCreation     = "creation"
	GroupSortAttention    = "attention"
	GroupSortStarted      = "started"
	GroupSortAlphabetical = "alphabetical"
	GroupSortActionable   = "actionable"
)

// GroupSortCycleOrder is the order the TUI's sort key steps through: manual,
// then the modes that need the user's attention, then the neutral ones.
var GroupSortCycleOrder = []string{
	GroupSortCreation,
	GroupSortAttention,
	GroupSortStarted,
	GroupSortAlphabetical,
	GroupSortActionable,
}

// NormalizeGroupSortMode maps any value to a supported mode. Anything
// unrecognized (including "") becomes `creation`, so a typo never silently
// reorders a list.
func NormalizeGroupSortMode(mode string) string {
	switch mode {
	case GroupSortAttention, GroupSortStarted, GroupSortAlphabetical, GroupSortActionable:
		return mode
	}
	return GroupSortCreation
}

// NextGroupSortMode returns the mode after mode in the cycle order. An
// unknown mode restarts the cycle at its second entry, since the caller is
// asking "what comes next" and `creation` is implicit there.
func NextGroupSortMode(mode string) string {
	mode = NormalizeGroupSortMode(mode)
	for i, m := range GroupSortCycleOrder {
		if m == mode {
			return GroupSortCycleOrder[(i+1)%len(GroupSortCycleOrder)]
		}
	}
	return GroupSortCycleOrder[1]
}

// GroupSortModeLabel is the short label shown in the filter bar. It names what
// the rows are ordered by, not the internal mode name.
func GroupSortModeLabel(mode string) string {
	switch NormalizeGroupSortMode(mode) {
	case GroupSortAttention:
		return "longest waiting"
	case GroupSortStarted:
		return "newest started"
	case GroupSortAlphabetical:
		return "name"
	case GroupSortActionable:
		return "status"
	}
	return "manual"
}

// attentionSince returns the instant a session started waiting for the user's
// attention: its last real activity, whether it is waiting or idle.
//
// It deliberately does NOT read the tmux tracker's waitingSince stamp.
// ResetAcknowledged overwrites that stamp with "now" on every unacknowledged
// status refresh (internal/session/instance.go's Codex waiting path), so it
// cannot order waits — a four-hour wait refreshed after a two-hour one would
// sort below it. Last activity is fixed for the whole wait: attaching does not
// move it (see DisplayLastActivityTime), and it is the moment the turn that
// left the session waiting finished.
func attentionSince(inst *Instance) time.Time {
	return inst.DisplayLastActivityTime()
}

// attentionPriority is the attention-mode tier: what is blocking the user
// first, then what has gone quiet, then what is busy, then what is parked.
//
//	0  error                    (something broke, look at me)
//	1  waiting                  (model done, waiting on the user)
//	2  idle, queued, ""         (finished, nothing running)
//	3  running, starting        (busy — nothing to do but wait)
//	4  stopped                  (user-parked)
//
// Within a tier the OLDEST attention time sorts first, so a session waiting
// four hours outranks one waiting two. Unknown statuses fall after every
// known tier.
func attentionPriority(s Status) int {
	switch s {
	case StatusError:
		return 0
	case StatusWaiting:
		return 1
	case StatusIdle, StatusQueued, "":
		return 2
	case StatusRunning, StatusStarting:
		return 3
	case StatusStopped:
		return 4
	}
	return 5
}

// pinZone maps a session to its outermost sort band (pin-sessions feature).
// Lower bands surface higher in the group's list.
//
//	-1 maestro      the fleet supervisor — a fixed point of reference that
//	                surfaces above everything, including pin-top
//	0  pin-top      fixed at the top, exempt from status/recency
//	1  normal       the within-group sort (creation Order, actionable
//	                status → recency → Order, or alphabetical title → Order
//	                — see group_sort config)
//	2  pin-bottom   fixed at the bottom, exempt from status/recency
func pinZone(inst *Instance) int {
	// Title and Pin as sortKeysThreadSafe reads them: SetField writes both
	// under the session's lock from the web and CLI goroutines (#3639).
	k := inst.sortKeysThreadSafe()
	if k.title == MaestroSessionTitle {
		return -1
	}
	switch k.pin {
	case PinTop:
		return 0
	case PinBottom:
		return 2
	default:
		return 1
	}
}

// stablePinPartition reorders insts in place into pin-top, normal, and
// pin-bottom bands (pinZone), preserving the relative order of sessions within
// each band. Unlike SortInstancesByActionable it never reorders by
// status/recency, so it is safe to run on every render (Flatten): it moves only
// pinned rows, leaving the load-time order (creation, actionable or
// alphabetical, per the group_sort config) — and any live K/J manual order — of the normal band
// untouched. This is what makes a pin edit take effect live instead of only
// after a restart.
func stablePinPartition(insts []*Instance) {
	sort.SliceStable(insts, func(i, j int) bool {
		zi, zj := pinZone(insts[i]), pinZone(insts[j])
		if zi != zj {
			return zi < zj
		}
		// Maestro (-1), pin-top (0), and pin-bottom (2) bands are fully fixed by
		// Order, matching the load-time SortInstancesByActionable. Ordering them
		// here means a freshly pinned row lands in its correct Order slot live —
		// not wherever it happened to sit in slice order before the pin edit.
		if zi != 1 {
			return insts[i].Order < insts[j].Order
		}
		// Normal (1) band is already sorted at load (creation Order, actionable
		// or alphabetical per group_sort); return false so SliceStable leaves its relative order
		// untouched.
		return false
	})
}

// SortInstancesByActionable sorts the given slice in place according to the
// active within-group sort mode (see SetGroupSortMode), while honoring
// per-session pins (pin-sessions feature). The outermost key is the pin zone
// (see pinZone); within the normal zone the sort depends on mode:
//
//   - "creation" (default): Order asc only — sessions keep their creation /
//     K/J manual order unchanged.
//   - "actionable" (issue #857): status→recency tiers apply before Order so
//     the most recently actionable sessions surface first.
//   - "alphabetical" (issue #2451): title A→Z, case-insensitive, before Order,
//     so sessions with equal titles (ignoring case) keep their creation order.
//   - "attention": error/waiting/idle tiers first, longest-since first inside
//     each tier, so the session that has waited longest surfaces on top.
//   - "started": CreatedAt descending (newest session first).
//
// Pin-top and pin-bottom bands are always ordered by Order alone (fully fixed
// — status and recency are ignored, so K/J reordering still works inside a
// band).
//
// Actionable-mode normal-zone key precedence:
//
//  1. actionablePriority(Status)   asc  — error/waiting/running first
//  2. LastAccessedAt              desc  — recent attention first
//  3. Order                        asc  — preserves user-customized
//     position as a stable tie-breaker
//     (TestSessionOrderPersistence,
//     TestSessionOrderMigration)
func SortInstancesByActionable(insts []*Instance) {
	mode := currentGroupSortMode()
	// Snapshot the status of every row once, under each instance's lock: the
	// background status worker writes Status concurrently (the -race suite
	// covers it), and a key read per comparison could also change mid-sort and
	// make the comparator inconsistent. Only the status-ranked modes read it.
	var statusOf map[*Instance]Status
	if mode == GroupSortActionable || mode == GroupSortAttention {
		statusOf = make(map[*Instance]Status, len(insts))
		for _, inst := range insts {
			statusOf[inst] = inst.GetStatusThreadSafe()
		}
	}
	// Fold each title once rather than on every comparison.
	var foldedTitle map[*Instance]string
	if mode == GroupSortAlphabetical {
		foldedTitle = make(map[*Instance]string, len(insts))
		for _, inst := range insts {
			foldedTitle[inst] = strings.ToLower(inst.sortKeysThreadSafe().title)
		}
	}
	// Read each attention stamp once too: DisplayLastActivityTime touches the
	// tmux tracker, which is far too much work per comparison.
	var attentionAt map[*Instance]time.Time
	if mode == GroupSortAttention {
		attentionAt = make(map[*Instance]time.Time, len(insts))
		for _, inst := range insts {
			attentionAt[inst] = attentionSince(inst)
		}
	}
	sort.SliceStable(insts, func(i, j int) bool {
		// The outermost key is the band: maestro (the fleet supervisor, a fixed
		// point of reference that surfaces first regardless of status), then
		// pin-top, normal, and pin-bottom (see pinZone).
		zi, zj := pinZone(insts[i]), pinZone(insts[j])
		if zi != zj {
			return zi < zj
		}
		// Maestro (-1), pin-top (0), and pin-bottom (2) bands are fully fixed:
		// Order only.
		if zi != 1 {
			return insts[i].Order < insts[j].Order
		}
		// Normal band. In actionable mode (issue #857) the status→recency tiers
		// apply before Order; in alphabetical mode (issue #2451) the folded
		// title does; in creation mode (default) Order alone decides, so
		// sessions keep their creation order (or K/J manual order).
		switch mode {
		case GroupSortAlphabetical:
			ti, tj := foldedTitle[insts[i]], foldedTitle[insts[j]]
			if ti != tj {
				return ti < tj
			}
		case GroupSortActionable:
			pi, pj := actionablePriority(statusOf[insts[i]]), actionablePriority(statusOf[insts[j]])
			if pi != pj {
				return pi < pj
			}
			ai, aj := insts[i].GetLastAccessedAtThreadSafe(), insts[j].GetLastAccessedAtThreadSafe()
			if !ai.Equal(aj) {
				return ai.After(aj)
			}
		case GroupSortAttention:
			pi, pj := attentionPriority(statusOf[insts[i]]), attentionPriority(statusOf[insts[j]])
			if pi != pj {
				return pi < pj
			}
			// Only the tiers that are *waiting on the user* rank on a clock.
			// A running session is not waiting for anything, and its activity
			// timestamp advances on every repaint: ranking it on that made the
			// busiest rows the ones that kept moving. They hold their stored
			// Order instead. (3 = running/starting, 5 = unknown.)
			if pi != 3 && pi != 5 {
				ai, aj := attentionAt[insts[i]], attentionAt[insts[j]]
				if !ai.Equal(aj) {
					return ai.Before(aj) // oldest attention time first
				}
			}
		case GroupSortStarted:
			ci, cj := insts[i].CreatedAt, insts[j].CreatedAt
			if !ci.Equal(cj) {
				return ci.After(cj) // newest start first
			}
		}
		return insts[i].Order < insts[j].Order
	})
}

// groupSortMode caches the active within-group sort mode ("creation",
// "actionable" or "alphabetical"). It is refreshed from LoadUserConfig on every config (re)load,
// so SortInstancesByActionable can read it without a disk hit and without
// threading a parameter through the tree constructors. Defaults to "creation"
// until SetGroupSortMode is first called.
var groupSortMode atomic.Value // holds string

// SetGroupSortMode updates the cached within-group sort mode. Any value that is
// not a supported mode (see NormalizeGroupSortMode) becomes "creation".
func SetGroupSortMode(mode string) {
	groupSortMode.Store(NormalizeGroupSortMode(mode))
}

// currentGroupSortMode returns the cached mode, defaulting to "creation" when
// it has never been set.
func currentGroupSortMode() string {
	if v, ok := groupSortMode.Load().(string); ok && v != "" {
		return v
	}
	return GroupSortCreation
}

// CurrentGroupSortMode is the exported view of the active within-group sort
// mode, for the UI layer (the sort key's label and the remote row builder).
func CurrentGroupSortMode() string {
	return currentGroupSortMode()
}

// sortByStoredOrder puts a group's sessions in their persisted order: the pin
// bands (maestro, pin-top, normal, pin-bottom) and then Order within a band.
//
// It is what the tree itself holds — the manual (K/J) arrangement, never a
// view-mode order. The pin bands are part of that stored order, not of the
// view: SessionPosition (what `session show` reports and `session set order`
// consumes) counts positions in it, and storage writes sessions in it, so a
// pinned row belongs at the top of the slice even before Flatten draws it.
func sortByStoredOrder(insts []*Instance) {
	sort.SliceStable(insts, func(i, j int) bool {
		zi, zj := pinZone(insts[i]), pinZone(insts[j])
		if zi != zj {
			return zi < zj
		}
		return insts[i].Order < insts[j].Order
	})
}

// SortRefreshInterval is how long a group's computed display order is held
// before the sort runs again. Rows can move at most once per interval, so the
// list stays readable while a session works; instant reordering is not
// required. Structural changes are not delayed: the mode, the stored Order, a
// pin, a title or a creation time changing recomputes at once, so a new
// session, a rename, a pin edit and a K/J move all show immediately. Set it to
// 0 to re-sort on every call.
var SortRefreshInterval = 30 * time.Second

type groupDisplayOrder struct {
	// signature covers everything except the volatile clock (status and last
	// activity): the mode, and each row's id, Order, pin, title and creation
	// time. A change in any of them must re-sort at once.
	signature string
	at        time.Time
	ids       []string
}

// Key by stable group identity so a tree reload or a new web snapshot can
// reuse the order. The cache holds IDs only, never pointers into an old tree.
type displayGroupKey struct {
	profile, remote, path string
	// Active-on-top can split one remote group into two disjoint buckets.
	bucket string
}

var displayOrderHold = struct {
	sync.Mutex
	byGroup map[displayGroupKey]groupDisplayOrder
}{byGroup: make(map[displayGroupKey]groupDisplayOrder)}

const displayOrderHoldLimit = 1024

func heldDisplayIDs(key displayGroupKey, signature string, now time.Time) []string {
	displayOrderHold.Lock()
	defer displayOrderHold.Unlock()
	held, ok := displayOrderHold.byGroup[key]
	if ok && held.signature == signature && now.Sub(held.at) < SortRefreshInterval {
		return held.ids
	}
	return nil
}

func rememberDisplayIDs(key displayGroupKey, signature string, now time.Time, ids []string) {
	displayOrderHold.Lock()
	defer displayOrderHold.Unlock()
	if _, ok := displayOrderHold.byGroup[key]; !ok && len(displayOrderHold.byGroup) >= displayOrderHoldLimit {
		for k, held := range displayOrderHold.byGroup {
			if now.Sub(held.at) >= SortRefreshInterval {
				delete(displayOrderHold.byGroup, k)
			}
		}
		if len(displayOrderHold.byGroup) >= displayOrderHoldLimit {
			return
		}
	}
	displayOrderHold.byGroup[key] = groupDisplayOrder{signature: signature, at: now, ids: ids}
}

// displaySignature is the cheap "did anything structural change" key for one
// group. It deliberately excludes Status and last activity: those are the
// clocks the hold exists to stop chasing.
func displaySignature(group *Group, mode string) string {
	var b strings.Builder
	b.Grow(len(group.Sessions)*40 + len(mode))
	b.WriteString(mode)
	for _, s := range group.Sessions {
		// Title is folded the way the alphabetical mode compares it, so a
		// case-only rename does not force a re-sort.
		k := s.sortKeysThreadSafe() // #3639: never the live fields
		fmt.Fprintf(&b, "|%q:%d:%q:%q:%d", s.ID, s.Order, k.pin, strings.ToLower(k.title), s.CreatedAt.UnixNano())
	}
	return b.String()
}

// sessionsByID returns insts ordered as ids says, and false when the two do not
// describe the same set (a row was added or removed, so the caller re-sorts).
func sessionsByID(insts []*Instance, ids []string) ([]*Instance, bool) {
	if len(ids) != len(insts) {
		return nil, false
	}
	byID := make(map[string]*Instance, len(insts))
	for _, inst := range insts {
		if _, dup := byID[inst.ID]; dup {
			return nil, false
		}
		byID[inst.ID] = inst
	}
	ordered := make([]*Instance, 0, len(ids))
	for _, id := range ids {
		inst, ok := byID[id]
		if !ok {
			return nil, false
		}
		ordered = append(ordered, inst)
	}
	return ordered, true
}

// DisplaySessions is the API the flat sidebar and other display consumers use:
// the group's sessions in the active sort mode's order, as a copy. The tree
// itself keeps stored Order.
func DisplaySessions(group *Group) []*Instance {
	if group == nil {
		return nil
	}
	return orderedForDisplay(group)
}

// orderedForDisplay returns the group's sessions in the active sort mode's
// display order, held for SortRefreshInterval (see there).
//
// Flatten calls it on every render instead of relying on the load-time sort:
// that is what makes a mode switch (and a newly created session) take effect
// immediately without a reload. The result is a copy — group.Sessions keeps the
// stored Order, so `creation` mode and the K/J manual reorder are never
// disturbed by a temporary view sort.
func orderedForDisplay(group *Group) []*Instance {
	insts := group.Sessions
	if len(insts) < 2 {
		return insts
	}
	mode := currentGroupSortMode()
	signature := displaySignature(group, mode)
	now := time.Now()

	key := displayGroupKey{profile: insts[0].storageProfile, path: group.Path}
	if ids := heldDisplayIDs(key, signature, now); ids != nil {
		if ordered, ok := sessionsByID(insts, ids); ok {
			return ordered
		}
	}

	ordered := make([]*Instance, len(insts))
	copy(ordered, insts)
	SortInstancesByActionable(ordered)
	ids := make([]string, len(ordered))
	for i, inst := range ordered {
		ids[i] = inst.ID
	}

	rememberDisplayIDs(key, signature, now, ids)
	return ordered
}

// nextOrder returns the Order that puts a new session last among sessions:
// max(Order)+1, or 0 for none. len(sessions) is wrong once orders have gaps or
// duplicates (#2933).
func nextOrder(sessions []*Instance) int {
	next := 0
	for _, s := range sessions {
		if s.Order >= next {
			next = s.Order + 1
		}
	}
	return next
}

// NextSessionOrder returns the Order that puts a new session last in
// groupPath ("" means the default group), computed over instances.
func NextSessionOrder(instances []*Instance, groupPath string) int {
	if groupPath == "" {
		groupPath = DefaultGroupPath
	}
	var inGroup []*Instance
	for _, inst := range instances {
		p := inst.GroupPath
		if p == "" {
			p = DefaultGroupPath
		}
		if p == groupPath {
			inGroup = append(inGroup, inst)
		}
	}
	return nextOrder(inGroup)
}

// NewGroupTree creates a new group tree from instances
func NewGroupTree(instances []*Instance) *GroupTree {
	tree := &GroupTree{
		groupDeletes: &groupDeletionQueue{},
		Groups:       make(map[string]*Group),
		Expanded:     make(map[string]bool),
	}

	// Build groups from instances
	for _, inst := range instances {
		groupPath := inst.GroupPath
		if groupPath == "" {
			groupPath = DefaultGroupPath
		}

		group, exists := tree.Groups[groupPath]
		if !exists {
			// Ensure parent groups exist for hierarchical paths
			tree.ensureParentGroupsExist(groupPath)
			// Use proper name for default group, otherwise extract name from path
			name := extractGroupName(groupPath)
			if groupPath == DefaultGroupPath {
				name = DefaultGroupName
			}
			group = &Group{
				derived:  true,
				Name:     name,
				Path:     groupPath,
				Expanded: true, // Default expanded
				Sessions: []*Instance{},
			}
			tree.Groups[groupPath] = group
			tree.Expanded[groupPath] = true
		}
		group.Sessions = append(group.Sessions, inst)
	}

	// Put each group's sessions in their persisted Order (the K/J arrangement)
	// and leave them there. The active sort mode is applied to a COPY per
	// render (orderedForDisplay, used by flatten), because the move functions
	// (MoveSessionUp/Down) swap by slice position and renumber Order from it:
	// a mode-sorted group.Sessions would make K/J move the wrong row and
	// rewrite the manual order the user never saw.
	for _, group := range tree.Groups {
		sortByStoredOrder(group.Sessions)
	}

	// Sort groups alphabetically and assign order
	tree.rebuildGroupList()

	// Update default paths for all groups
	for groupPath := range tree.Groups {
		tree.updateGroupDefaultPath(groupPath)
	}

	tree.initializeDerivedSnapshots()
	return tree
}

// NewGroupTreeWithGroups creates a group tree from instances and stored group data
func NewGroupTreeWithGroups(instances []*Instance, storedGroups []*GroupData) *GroupTree {
	tree := &GroupTree{
		groupDeletes: &groupDeletionQueue{},
		Groups:       make(map[string]*Group),
		Expanded:     make(map[string]bool),
	}

	// First, create groups from stored data (preserves empty groups)
	for _, gd := range storedGroups {
		group := &Group{
			Name:          gd.Name,
			Path:          gd.Path,
			Expanded:      gd.Expanded,
			Sessions:      []*Instance{},
			Order:         gd.Order,
			DefaultPath:   gd.DefaultPath,
			MaxConcurrent: gd.MaxConcurrent,
		}
		group.storageSnapshot.Store(gd.storageSnapshot)
		tree.Groups[gd.Path] = group
		tree.Expanded[gd.Path] = gd.Expanded
	}

	// Then add instances to their groups
	for _, inst := range instances {
		groupPath := inst.GroupPath
		if groupPath == "" {
			groupPath = DefaultGroupPath
		}

		group, exists := tree.Groups[groupPath]
		if !exists {
			// Ensure parent groups exist for hierarchical paths
			tree.ensureParentGroupsExist(groupPath)
			// Group doesn't exist in stored data, create it
			// Use proper name for default group, otherwise extract name from path
			name := extractGroupName(groupPath)
			if groupPath == DefaultGroupPath {
				name = DefaultGroupName
			}
			group = &Group{
				derived:  true,
				Name:     name,
				Path:     groupPath,
				Expanded: true,
				Sessions: []*Instance{},
			}
			tree.Groups[groupPath] = group
			tree.Expanded[groupPath] = true
		}
		group.Sessions = append(group.Sessions, inst)
	}

	// Put each group's sessions in their persisted Order (the K/J arrangement)
	// and leave them there. The active sort mode is applied to a COPY per
	// render (orderedForDisplay, used by flatten), because the move functions
	// (MoveSessionUp/Down) swap by slice position and renumber Order from it:
	// a mode-sorted group.Sessions would make K/J move the wrong row and
	// rewrite the manual order the user never saw.
	for _, group := range tree.Groups {
		sortByStoredOrder(group.Sessions)
	}

	// Rebuild group list maintaining stored order
	tree.rebuildGroupList()

	// Update default paths for all groups (may override stored if sessions have newer paths)
	for groupPath := range tree.Groups {
		tree.updateGroupDefaultPath(groupPath)
	}

	tree.initializeDerivedSnapshots()
	return tree
}

// Note: GroupData is defined in storage.go in the same package

// rebuildGroupList rebuilds the ordered group list
func (t *GroupTree) rebuildGroupList() {
	t.GroupList = make([]*Group, 0, len(t.Groups))
	for _, g := range t.Groups {
		// Always pin the "conductor" group to the top
		if g.Path == "conductor" && g.Order >= 0 {
			g.Order = -1
		}
		// The group holding the fleet supervisor (Maestro) pins above
		// everything, including the legacy "conductor" pin.
		if g.Order >= -1 {
			for _, inst := range g.Sessions {
				if inst.IsMaestro() {
					g.Order = -2
					break
				}
			}
		}
		t.GroupList = append(t.GroupList, g)
	}
	sort.Slice(t.GroupList, func(i, j int) bool {
		// Sort hierarchically: parents before children, siblings by order
		pathI := t.GroupList[i].Path
		pathJ := t.GroupList[j].Path

		// If one is a prefix of the other (parent-child), parent comes first
		if strings.HasPrefix(pathJ, pathI+"/") {
			return true // i is parent of j
		}
		if strings.HasPrefix(pathI, pathJ+"/") {
			return false // j is parent of i
		}

		// Get parent paths for comparison
		parentI := getParentPath(pathI)
		parentJ := getParentPath(pathJ)

		// If they have the same parent, sort by order then name
		if parentI == parentJ {
			if t.GroupList[i].Order != t.GroupList[j].Order {
				return t.GroupList[i].Order < t.GroupList[j].Order
			}
			return t.GroupList[i].Name < t.GroupList[j].Name
		}

		// Different parents - compare at root level to keep tree structure
		// This ensures subgroups stay grouped with their root ancestors
		rootI := getRootPath(pathI)
		rootJ := getRootPath(pathJ)

		if rootI == rootJ {
			// Same root - find the branch ancestors at the divergence point and compare as siblings
			// Example: comparing "a/b/c" with "a/d" - find "b" and "d" (children of common ancestor "a")
			partsI := strings.Split(pathI, "/")
			partsJ := strings.Split(pathJ, "/")

			// Find the first point where paths diverge
			divergeLevel := 0
			for divergeLevel < len(partsI) && divergeLevel < len(partsJ) {
				if partsI[divergeLevel] != partsJ[divergeLevel] {
					break
				}
				divergeLevel++
			}

			// Get the branch paths at the divergence point
			branchPathI := strings.Join(partsI[:divergeLevel+1], "/")
			branchPathJ := strings.Join(partsJ[:divergeLevel+1], "/")

			// Compare branch roots as siblings (by Order, then Name)
			branchI := t.Groups[branchPathI]
			branchJ := t.Groups[branchPathJ]

			if branchI != nil && branchJ != nil {
				if branchI.Order != branchJ.Order {
					return branchI.Order < branchJ.Order
				}
				return branchI.Name < branchJ.Name
			}

			// Fallback to path comparison if branches not found
			return pathI < pathJ
		}

		// Different root ancestors - compare roots by order then name
		// This ensures entire subtrees are kept together
		rootGroupI := t.Groups[rootI]
		rootGroupJ := t.Groups[rootJ]
		if rootGroupI != nil && rootGroupJ != nil {
			if rootGroupI.Order != rootGroupJ.Order {
				return rootGroupI.Order < rootGroupJ.Order
			}
			return rootGroupI.Name < rootGroupJ.Name
		}

		// Fallback to full path comparison if root groups not found
		return pathI < pathJ
	})
	// Note: Do NOT reassign Order values here - this would destroy user-customized
	// order stored in state.db. Order values are set:
	// 1. When loaded from storage (preserved)
	// 2. When creating new groups (Order = len(GroupList))
	// 3. When manually reordering with K/J keys (MoveGroupUp/Down)
}

// getParentPath returns the parent path of a group path
func getParentPath(path string) string {
	if idx := strings.LastIndex(path, "/"); idx != -1 {
		return path[:idx]
	}
	return "" // root level
}

// getRootPath returns the root-level path (first segment) of a hierarchical path
// e.g., "parent/child/grandchild" -> "parent", "root" -> "root"
func getRootPath(path string) string {
	if idx := strings.Index(path, "/"); idx != -1 {
		return path[:idx]
	}
	return path // already root level
}

// extractGroupName extracts the display name from a group path
// e.g., "parent/child" -> "child", "root" -> "root"
func extractGroupName(path string) string {
	if path == "" {
		return ""
	}
	if idx := strings.LastIndex(path, "/"); idx != -1 {
		return path[idx+1:]
	}
	return path // root level - path is the name
}

// ensureParentGroupsExist creates all parent groups for a given path if they don't exist
// e.g., for path "a/b/c", it creates groups "a" and "a/b" (but not "a/b/c")
func (t *GroupTree) ensureParentGroupsExist(path string) {
	parts := strings.Split(path, "/")
	if len(parts) <= 1 {
		return // No parents needed for root-level paths
	}

	// Create each parent level
	currentPath := ""
	for i := 0; i < len(parts)-1; i++ { // -1 to exclude the leaf
		if currentPath == "" {
			currentPath = parts[i]
		} else {
			currentPath = currentPath + "/" + parts[i]
		}

		if _, exists := t.Groups[currentPath]; !exists {
			name := extractGroupName(currentPath)
			group := &Group{
				derived:  true,
				Name:     name,
				Path:     currentPath,
				Expanded: true,
				Sessions: []*Instance{},
				Order:    len(t.GroupList),
			}
			t.Groups[currentPath] = group
			t.Expanded[currentPath] = true
		}
	}
}

// GetGroupLevel returns the nesting level of a group (0 for root, 1 for child, etc.)
func GetGroupLevel(path string) int {
	if path == "" {
		return 0
	}
	return strings.Count(path, "/")
}

// ancestorsExpanded reports whether every ancestor on path's chain is expanded,
// i.e. whether a group at that path is reachable in the rendered tree.
//
// Issue #1878: this used to be an immediate-parent check, so collapsing a
// top-level group hid its children but not its grandchildren — CollapseGroup
// flips only the targeted group's own Expanded flag and never cascades, so a
// grandchild's parent still reported Expanded == true and the row leaked out at
// the top level, disconnected from any visible parent. Visibility is a property
// of the whole chain, so the whole chain has to be walked.
//
// memo carries results across every group in one Flatten pass and must be
// non-nil. Each ancestor prefix is resolved at most once and then reused, so a
// whole pass is O(number of distinct group prefixes) — linear in the tree, not
// O(groups × depth) with a fresh string rescan per level. Recursion depth is
// the path depth (a handful of segments).
//
// A path segment that does not resolve to an existing group (a dangling
// intermediate, an empty segment from a malformed path like "a//b", or a
// trailing separator) is treated as expanded rather than collapsed: that
// preserves the pre-existing "unknown parent ⇒ still show it" tolerance, while
// the walk continues upward so a real collapsed ancestor above the gap still
// hides the subtree.
func (t *GroupTree) ancestorsExpanded(path string, memo map[string]bool) bool {
	if v, ok := memo[path]; ok {
		return v
	}

	visible := true
	// getParentPath strictly shortens the path, so this bottoms out at root.
	if parent := getParentPath(path); parent != "" {
		if g, exists := t.Groups[parent]; exists && !g.Expanded {
			visible = false
		} else {
			visible = t.ancestorsExpanded(parent, memo)
		}
	}

	memo[path] = visible
	return visible
}

// Flatten returns a flat list of items for cursor navigation, with every
// parent-child list expanded (the behavior before #2631). Equivalent to
// FlattenWithParentFolds(nil).
func (t *GroupTree) Flatten() []Item {
	return t.flatten(nil)
}

// FlattenWithParentFolds is Flatten with parent-child list folds (#2631):
// a session whose ID is true in foldedParents renders without its
// sub-sessions. The parent row itself always renders, mirroring how a
// collapsed group keeps its header while hiding its sessions.
func (t *GroupTree) FlattenWithParentFolds(foldedParents map[string]bool) []Item {
	return t.flatten(foldedParents)
}

func (t *GroupTree) flatten(foldedParents map[string]bool) []Item {
	items := []Item{}

	// Visibility memo shared by every group in this pass (see ancestorsExpanded).
	// Flatten runs on every render, so it is only allocated when some group is
	// actually collapsed: with nothing collapsed anywhere, every group is
	// visible and the ancestor walk is skipped entirely.
	var visibleMemo map[string]bool
	for _, g := range t.GroupList {
		if !g.Expanded {
			visibleMemo = make(map[string]bool, len(t.GroupList))
			break
		}
	}

	for _, group := range t.GroupList {
		// Calculate group nesting level from path
		groupLevel := GetGroupLevel(group.Path)

		// A group renders only when EVERY ancestor on its path is expanded —
		// not just its immediate parent (issue #1878).
		if groupLevel > 0 && visibleMemo != nil && !t.ancestorsExpanded(group.Path, visibleMemo) {
			continue // An ancestor is collapsed; this group and its sessions stay hidden
		}

		// Add group header
		items = append(items, Item{
			Type:  ItemTypeGroup,
			Group: group,
			Level: groupLevel,
			Path:  group.Path,
		})

		// Add sessions if expanded
		if group.Expanded {
			// Display order for the active sort mode, applied live (see
			// orderedForDisplay). In the default `creation` mode this is the
			// stored Order and changes nothing.
			ordered := orderedForDisplay(group)

			// Separate top-level rows from nested sub-sessions. A sub-session
			// nests only when its parent is a top-level row of this group
			// (rendersNested); otherwise it is drawn as a top-level row at its
			// own slice position, so the move functions, which use the same
			// predicate, reorder it among the other top-level rows (#2995).
			parentSessions := []*Instance{}
			subSessionsByParent := make(map[string][]*Instance) // parentID -> sub-sessions
			topLevel := topLevelSessionsByID(ordered)

			for _, sess := range ordered {
				if rendersNested(sess, topLevel) {
					subSessionsByParent[sess.ParentSessionID] = append(subSessionsByParent[sess.ParentSessionID], sess)
				} else {
					parentSessions = append(parentSessions, sess)
				}
			}

			// Apply pin ordering live (pin-sessions): a pin edit mutates
			// Instance.Pin but does not rebuild the tree, so the load-time
			// SortInstancesByActionable has not re-run. Stable-partition the
			// display slices by pin zone here so a pinned session moves to the
			// top/bottom of its group immediately — without this, the pin only
			// takes effect after a restart. Operates on Flatten's local copies,
			// never the tree's group.Sessions, and preserves unpinned order.
			stablePinPartition(parentSessions)
			for parentID := range subSessionsByParent {
				stablePinPartition(subSessionsByParent[parentID])
			}

			// Every top-level row, orphaned sub-sessions included, is in
			// parentSessions; IsLastInGroup is decided against this count.
			topLevelCount := len(parentSessions)

			topLevelIndex := 0
			for _, sess := range parentSessions {
				isLastTopLevel := topLevelIndex == topLevelCount-1

				// Get sub-sessions for this parent
				subs := subSessionsByParent[sess.ID]
				// A folded parent (#2631) omits its children but keeps its own row —
				// mirroring a collapsed group, which hides sessions and keeps the
				// header. Tree connectors must then describe the visible list, so
				// the fold zeroes the visual sub count rather than just skipping
				// emission below.
				visibleSubs := len(subs)
				parentFolded := foldedParents != nil && foldedParents[sess.ID]
				if parentFolded {
					visibleSubs = 0
				}
				// If this session has sub-sessions, it's not the last in group visually
				isLastInGroup := isLastTopLevel && visibleSubs == 0

				items = append(items, Item{
					Type:          ItemTypeSession,
					Session:       sess,
					Level:         groupLevel + 1,
					Path:          group.Path,
					IsLastInGroup: isLastInGroup,
					// An orphaned sub-session (parent in another group, deleted,
					// or in the other archive partition) is drawn at top-level
					// indent but keeps the flag: it is still a sub-session, and
					// RecomputeTreeConnectors relies on it.
					IsSubSession: sess.IsSubSession(),
				})

				// Add sub-sessions immediately after parent (skipped when folded)
				for subIdx, sub := range subs {
					if parentFolded {
						break
					}
					isLastSub := subIdx == len(subs)-1
					// Sub-session is last in group if parent was last top-level and this is last sub
					isSubLastInGroup := isLastTopLevel && isLastSub

					items = append(items, Item{
						Type:                ItemTypeSession,
						Session:             sub,
						Level:               groupLevel + 2, // One more level of indentation
						Path:                group.Path,
						IsLastInGroup:       isSubLastInGroup,
						IsSubSession:        true,
						IsLastSubSession:    isLastSub,
						ParentIsLastInGroup: isLastTopLevel, // For tree line rendering (│ vs spaces)
					})
				}

				// Remove these subs from the map so we don't add them again
				delete(subSessionsByParent, sess.ID)

				topLevelIndex++
			}
		}
	}

	return items
}

// ToggleGroup toggles the expanded state of a group
func (t *GroupTree) ToggleGroup(path string) {
	if group, exists := t.Groups[path]; exists {
		group.Expanded = !group.Expanded
		t.Expanded[path] = group.Expanded
	}
}

// ExpandGroup expands a group
func (t *GroupTree) ExpandGroup(path string) {
	if group, exists := t.Groups[path]; exists {
		group.Expanded = true
		t.Expanded[path] = true
	}
}

// ExpandGroupWithParents expands a group and all its parent groups
// This ensures the group and its contents are visible in the flattened view
func (t *GroupTree) ExpandGroupWithParents(path string) {
	// Expand all parent groups first
	parts := strings.Split(path, "/")
	currentPath := ""
	for i := 0; i < len(parts); i++ {
		if currentPath == "" {
			currentPath = parts[i]
		} else {
			currentPath = currentPath + "/" + parts[i]
		}
		if group, exists := t.Groups[currentPath]; exists {
			group.Expanded = true
			t.Expanded[currentPath] = true
		}
	}
}

// CollapseGroup collapses a group
func (t *GroupTree) CollapseGroup(path string) {
	if group, exists := t.Groups[path]; exists {
		group.Expanded = false
		t.Expanded[path] = false
	}
}

// MoveGroupUp moves a group up in the order (only within siblings at same level)
func (t *GroupTree) MoveGroupUp(path string) {
	t.moveGroupAmongSiblings(path, -1)
}

// MoveGroupDown moves a group down in the order (only within siblings at same level)
func (t *GroupTree) MoveGroupDown(path string) {
	t.moveGroupAmongSiblings(path, 1)
}

// moveGroupAmongSiblings swaps a group with the sibling delta positions away in
// display order (-1 = up, +1 = down).
//
// It works over the group's siblings rather than over adjacent GroupList entries.
// GroupList is a flattened depth-first tree, so the slot next to a root group is
// usually one of some group's subgroups, not the next root group: with "todolist"
// (two date subgroups) sitting above "ai", the entry before "ai" is
// "todolist/<date>", whose parent is "todolist" and not "". The old adjacency
// check saw a non-sibling there and gave up, which made "ai" impossible to move
// above "todolist" no matter how many times the key was pressed.
func (t *GroupTree) moveGroupAmongSiblings(path string, delta int) {
	if _, exists := t.Groups[path]; !exists {
		return
	}

	// GroupList is already in display order, so filtering it by parent yields the
	// siblings in the order they appear on screen.
	parentPath := getParentPath(path)
	siblings := make([]*Group, 0, len(t.GroupList))
	idx := -1
	for _, g := range t.GroupList {
		if getParentPath(g.Path) != parentPath {
			continue
		}
		if g.Path == path {
			idx = len(siblings)
		}
		siblings = append(siblings, g)
	}

	target := idx + delta
	if idx < 0 || target < 0 || target >= len(siblings) {
		return
	}

	// Negative Order is a pin (conductor, and the Maestro group above it); every
	// rebuildGroupList re-applies it, so a group swapped past a pin would just snap
	// back on the next redraw. Refuse the move instead.
	if siblings[idx].Order < 0 || siblings[target].Order < 0 {
		return
	}

	// Normalize sibling Order to current display positions before swapping.
	// Groups routinely share an Order value (anything created before ordering
	// existed is Order 0) and are then tie-broken by name, so swapping the Order
	// values as-is would be a no-op for the whole equal-Order block.
	for i, g := range siblings {
		if g.Order >= 0 {
			g.Order = i
		}
	}
	siblings[idx].Order, siblings[target].Order = siblings[target].Order, siblings[idx].Order

	t.rebuildGroupList()
}

// topLevelSessionsByID indexes the sessions of one group that have no parent.
// It is the lookup rendersNested needs; build it once per group.
func topLevelSessionsByID(sessions []*Instance) map[string]*Instance {
	top := make(map[string]*Instance, len(sessions))
	for _, s := range sessions {
		if !s.IsSubSession() {
			top[s.ID] = s
		}
	}
	return top
}

// rendersNested reports whether Flatten draws inst nested under its parent:
// inst has a parent, and that parent is a top-level session of the same group
// in the same archive partition. Any other sub-session (parent in another
// group, parent deleted, parent itself a sub-session, or parent archived while
// the child is not) is drawn as a top-level row.
//
// Flatten and MoveSessionUp/Down must share this predicate. When they
// disagreed, a row drawn at top level was still moved as a sub-session, found
// no same-parent sibling, and Shift+Up/Down silently did nothing (#2995).
func rendersNested(inst *Instance, topLevel map[string]*Instance) bool {
	if !inst.IsSubSession() {
		return false
	}
	parent, ok := topLevel[inst.ParentSessionID]
	return ok && SameArchivePartition(parent, inst)
}

// sameMoveTier reports whether a and b are visual siblings for
// MoveSessionUp/Down: both drawn as top-level rows of the group, or both
// nested under the same parent. Archive partitions never mix.
func sameMoveTier(a, b *Instance, topLevel map[string]*Instance) bool {
	if !SameArchivePartition(a, b) {
		return false
	}
	// Pin bands are display bands: with stored [A, P(pin-top), B] the list
	// draws [P, A, B], so B's previous visible peer is A, not P. Without this
	// a K/J move swapped across a band and Flatten put the pin back, making
	// the key look inert.
	if pinZone(a) != pinZone(b) {
		return false
	}
	aNested, bNested := rendersNested(a, topLevel), rendersNested(b, topLevel)
	if aNested != bNested {
		return false
	}
	return !aNested || a.ParentSessionID == b.ParentSessionID
}

// MoveSessionUp moves a session up among its visual siblings: rows drawn at
// top level reorder among the group's other top-level rows; nested
// sub-sessions reorder among the other children of the same parent.
// Non-siblings interleaved in the flat slice are skipped. "Drawn at top
// level" includes orphaned sub-sessions whose parent is in another group or
// gone (rendersNested, #2995); they keep their parent link.
//
// When a nested sub-session has no previous same-parent sibling (it is at
// the top of its parent's children block), it is promoted to top-level and
// inserted in the slice immediately before the parent. At the group's
// top boundary (no previous top-level peer) the call is a no-op;
// cross-group moves remain on the M shortcut.
func (t *GroupTree) MoveSessionUp(inst *Instance) {
	group, exists := t.Groups[inst.GroupPath]
	if !exists {
		return
	}

	topLevel := topLevelSessionsByID(group.Sessions)
	nested := rendersNested(inst, topLevel)
	currentIdx, prevSiblingIdx, parentIdx := -1, -1, -1
	for i, s := range group.Sessions {
		if s.ID == inst.ID {
			currentIdx = i
			continue
		}
		if currentIdx < 0 && sameMoveTier(s, inst, topLevel) {
			prevSiblingIdx = i
		}
		if nested && s.ID == inst.ParentSessionID {
			parentIdx = i
		}
	}
	if currentIdx < 0 {
		return
	}

	switch {
	case prevSiblingIdx >= 0:
		group.Sessions[currentIdx], group.Sessions[prevSiblingIdx] = group.Sessions[prevSiblingIdx], group.Sessions[currentIdx]
	case nested && parentIdx >= 0:
		// Promote sub-session to top-level: clear parent and reposition
		// the slice entry immediately before the parent so the renderer
		// shows it as a top-level peer just above the parent's block.
		inst.ClearParent()
		inst.ClearReportsTo() // issue #3165: a moved session reports to its new place
		s := group.Sessions[currentIdx]
		group.Sessions = append(group.Sessions[:currentIdx], group.Sessions[currentIdx+1:]...)
		if parentIdx > currentIdx {
			parentIdx--
		}
		group.Sessions = append(group.Sessions[:parentIdx], append([]*Instance{s}, group.Sessions[parentIdx:]...)...)
	default:
		return
	}

	for i, s := range group.Sessions {
		s.Order = i
	}
}

// MoveSessionDown moves a session down among its visual siblings.
// See MoveSessionUp for the sibling-aware semantics; this is the symmetric
// case that swaps with the next same-parent session in the slice.
//
// When a nested sub-session has no following same-parent sibling (it is at
// the bottom of its parent's children block), it is promoted to top-level
// at its current slice position so the renderer shows it as a top-level
// peer immediately after the parent's block. At the group's bottom
// boundary (no following top-level peer) the call is a no-op.
func (t *GroupTree) MoveSessionDown(inst *Instance) {
	group, exists := t.Groups[inst.GroupPath]
	if !exists {
		return
	}

	topLevel := topLevelSessionsByID(group.Sessions)
	nested := rendersNested(inst, topLevel)
	currentIdx, nextSiblingIdx, parentIdx := -1, -1, -1
	for i, s := range group.Sessions {
		if s.ID == inst.ID {
			currentIdx = i
			continue
		}
		if currentIdx >= 0 && sameMoveTier(s, inst, topLevel) && nextSiblingIdx < 0 {
			nextSiblingIdx = i
		}
		if nested && s.ID == inst.ParentSessionID {
			parentIdx = i
		}
	}
	if currentIdx < 0 {
		return
	}

	switch {
	case nextSiblingIdx >= 0:
		group.Sessions[currentIdx], group.Sessions[nextSiblingIdx] = group.Sessions[nextSiblingIdx], group.Sessions[currentIdx]
	case nested:
		// Promote sub-session to top-level and place it right after the
		// parent's contiguous children block so an interleaved orphan or
		// top-level peer between parent and child is not skipped over.
		parentID := inst.ParentSessionID
		inst.ClearParent()
		inst.ClearReportsTo() // issue #3165: a moved session reports to its new place
		if parentIdx >= 0 {
			s := group.Sessions[currentIdx]
			group.Sessions = append(group.Sessions[:currentIdx], group.Sessions[currentIdx+1:]...)
			if parentIdx > currentIdx {
				parentIdx--
			}
			insertIdx := parentIdx + 1
			for insertIdx < len(group.Sessions) &&
				group.Sessions[insertIdx].ParentSessionID == parentID &&
				rendersNested(group.Sessions[insertIdx], topLevel) {
				insertIdx++
			}
			group.Sessions = append(group.Sessions[:insertIdx], append([]*Instance{s}, group.Sessions[insertIdx:]...)...)
		}
	default:
		return
	}

	for i, s := range group.Sessions {
		s.Order = i
	}
}

// PromoteSession converts a sub-session into a top-level peer in the same
// group. Slice position is preserved so the renderer places the session as
// a top-level peer immediately after its former parent's children block.
// A top-level session that reports to a launcher loses that link; other
// top-level sessions are unchanged.
func (t *GroupTree) PromoteSession(inst *Instance) {
	// A top-level worker that reports to its launcher (issue #3165) is
	// promoted by dropping that link: it then reports to nobody.
	if inst.ParentSessionID == "" && inst.ReportsTo == "" {
		return
	}
	group, exists := t.Groups[inst.GroupPath]
	if !exists {
		return
	}
	inst.ClearParent()
	inst.ClearReportsTo() // issue #3165
	for i, s := range group.Sessions {
		s.Order = i
	}
}

// DemoteSession converts a top-level session into a sub-session of the
// previous top-level peer in the same group, inserting it as that peer's
// last child. No-op if there is no previous peer (group's first
// top-level), if the session is already a sub-session, or if it has its
// own children — single-level nesting only, mirroring the validation in
// `session set-parent`.
func (t *GroupTree) DemoteSession(inst *Instance) {
	if inst.ParentSessionID != "" {
		return
	}
	group, exists := t.Groups[inst.GroupPath]
	if !exists {
		return
	}

	for _, s := range group.Sessions {
		if s.ParentSessionID == inst.ID {
			return
		}
	}

	// The new parent is the row drawn ABOVE this one, not the row stored above
	// it: pins (and, were a mode ever active here, the mode) can separate the
	// two. Demote runs in manual mode only (the UI refuses it while sorted), so
	// the display order is the pin-partitioned stored order.
	var parent *Instance
	for _, s := range orderedForDisplay(group) {
		if s.ID == inst.ID {
			break
		}
		if s.ParentSessionID == "" && SameArchivePartition(s, inst) {
			parent = s
		}
	}
	if parent == nil {
		return
	}

	currentIdx := -1
	for i, s := range group.Sessions {
		if s.ID == inst.ID {
			currentIdx = i
			break
		}
	}
	prevTopIdx := -1
	for i, s := range group.Sessions {
		if s.ID == parent.ID {
			prevTopIdx = i
			break
		}
	}
	if currentIdx < 0 || prevTopIdx < 0 {
		return
	}
	inst.SetParentWithPath(parent.ID, parent.ProjectPath)
	inst.ClearReportsTo() // issue #3165: the new parent receives its records

	insertIdx := prevTopIdx + 1
	for i := prevTopIdx + 1; i < len(group.Sessions); i++ {
		if i == currentIdx {
			continue
		}
		if group.Sessions[i].ParentSessionID == parent.ID {
			insertIdx = i + 1
		}
	}

	s := group.Sessions[currentIdx]
	group.Sessions = append(group.Sessions[:currentIdx], group.Sessions[currentIdx+1:]...)
	if insertIdx > currentIdx {
		insertIdx--
	}
	group.Sessions = append(group.Sessions[:insertIdx], append([]*Instance{s}, group.Sessions[insertIdx:]...)...)

	for i, s := range group.Sessions {
		s.Order = i
	}
}

// SessionPosition returns the index of inst in its group's session slice
// (the order the storage layer sorts it in, sub-sessions and archived rows
// included), or -1 when the group or the session is not in the tree. This
// is the position `session set <id> order <n>` consumes, unlike the raw
// Order value, which ties at 0 on every launch-appended row.
func (t *GroupTree) SessionPosition(inst *Instance) int {
	group, exists := t.Groups[inst.GroupPath]
	if !exists {
		return -1
	}
	for i, s := range group.Sessions {
		if s.ID == inst.ID {
			return i
		}
	}
	return -1
}

// SetSessionOrder moves inst to index n in its group's session slice
// (clamped to the last index) and renumbers the group 0..len-1, the same
// way the K/J reorder keys do. Parent links and pins are untouched. No-op
// when the group or the session is not in the tree.
func (t *GroupTree) SetSessionOrder(inst *Instance, n int) {
	group, exists := t.Groups[inst.GroupPath]
	if !exists {
		return
	}
	currentIdx := t.SessionPosition(inst)
	if currentIdx < 0 {
		return
	}

	s := group.Sessions[currentIdx]
	group.Sessions = append(group.Sessions[:currentIdx], group.Sessions[currentIdx+1:]...)
	if n > len(group.Sessions) {
		n = len(group.Sessions)
	}
	if n < 0 {
		n = 0
	}
	group.Sessions = append(group.Sessions[:n], append([]*Instance{s}, group.Sessions[n:]...)...)

	for i, s := range group.Sessions {
		s.Order = i
	}
}

// ResolveMoveTargetGroup maps a user-supplied move target to a group path the
// way `agent-deck group move` always has: "" and "root" mean the default
// group; otherwise an exact match, then a case-insensitive match against the
// existing groups, and failing both a new group via CreateGroup (which
// sanitizes the name). Shared by the CLI and the web move endpoint (#2368) so
// the same input lands a session in the same group from either surface.
func (t *GroupTree) ResolveMoveTargetGroup(target string) string {
	if target == "" || target == "root" || target == DefaultGroupPath {
		return DefaultGroupPath
	}
	if _, ok := t.Groups[target]; ok {
		return target
	}
	lower := strings.ToLower(target)
	for path := range t.Groups {
		if strings.ToLower(path) == lower {
			return path
		}
	}
	return t.CreateGroup(target).Path
}

// MoveSessionToGroup moves a session to a different group
func (t *GroupTree) MoveSessionToGroup(inst *Instance, newGroupPath string) {
	// Defense in depth: a creating-session placeholder row (Item.Type ==
	// ItemTypeSession but Item.Session == nil) can reach a caller that forgets
	// to nil-check. Refuse to dereference a nil instance instead of panicking.
	if inst == nil {
		return
	}
	oldGroupPath := inst.GroupPath

	// Remove from old group
	if oldGroup, exists := t.Groups[oldGroupPath]; exists {
		for i, s := range oldGroup.Sessions {
			if s.ID == inst.ID {
				oldGroup.Sessions = append(oldGroup.Sessions[:i], oldGroup.Sessions[i+1:]...)
				break
			}
		}
		// NOTE: We do NOT delete empty groups here - user-created groups should persist
	}

	// Add to new group
	inst.GroupPath = newGroupPath
	newGroup, exists := t.Groups[newGroupPath]
	if !exists {
		newGroup = &Group{
			derived:  true,
			Name:     newGroupPath,
			Path:     newGroupPath,
			Expanded: true,
			Sessions: []*Instance{},
		}
		t.Groups[newGroupPath] = newGroup
		t.rebuildGroupList()
	}
	inst.Order = len(newGroup.Sessions)
	newGroup.Sessions = append(newGroup.Sessions, inst)

	// Update default paths for both old and new groups
	t.updateGroupDefaultPath(oldGroupPath)
	t.updateGroupDefaultPath(newGroupPath)
	t.initializeDerivedSnapshots()
}

// sanitizeGroupName removes dangerous characters from group names
// to prevent path traversal and other security issues
func sanitizeGroupName(name string) string {
	// Remove or replace dangerous characters
	var result strings.Builder
	result.Grow(len(name))

	for _, r := range name {
		// Allow letters, digits, spaces, hyphens, and underscores
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' || r == '_' {
			result.WriteRune(r)
		} else if r == '/' || r == '\\' || r == '.' {
			// Replace path separators and dots with hyphens
			result.WriteRune('-')
		}
		// Other characters are dropped
	}

	// Clean up multiple consecutive hyphens
	cleaned := result.String()
	for strings.Contains(cleaned, "--") {
		cleaned = strings.ReplaceAll(cleaned, "--", "-")
	}

	// Trim leading/trailing hyphens and spaces
	cleaned = strings.Trim(cleaned, "- ")

	// If the result is empty after sanitization, use a default
	if cleaned == "" {
		return "unnamed"
	}

	return cleaned
}

// newGroupMaxConcurrent resolves the MaxConcurrent assigned to a group made
// via CreateGroup/CreateSubgroup. nil tree-default → 1 (serial, the v1.9.1
// built-in). A configured value is used as-is (0 = unlimited, N = cap).
func (t *GroupTree) newGroupMaxConcurrent() int {
	if t.DefaultMaxConcurrent != nil {
		return *t.DefaultMaxConcurrent
	}
	return 1
}

// CreateGroup creates a new empty group
func (t *GroupTree) CreateGroup(name string) *Group {
	// Sanitize name to prevent path traversal and security issues
	sanitizedName := sanitizeGroupName(name)
	path := strings.ReplaceAll(sanitizedName, " ", "-")
	if _, exists := t.Groups[path]; exists {
		return t.Groups[path]
	}

	// Count existing root-level groups to assign sibling-relative order
	rootCount := 0
	for p := range t.Groups {
		if getParentPath(p) == "" { // Root level
			rootCount++
		}
	}

	group := &Group{
		Name:     sanitizedName,
		Path:     path,
		Expanded: true,
		Sessions: []*Instance{},
		Order:    rootCount, // Order among root groups
		// v1.9.1: newly-created groups default to serial (max_concurrent=1)
		// to prevent the parallel-worker cascade observed on 2026-05-08.
		// Pre-existing groups loaded via NewGroupTreeWithGroups keep their
		// stored MaxConcurrent (0 → unlimited for backward compat).
		// [group_defaults].max_concurrent can override this default via the
		// DefaultMaxConcurrent the caller seeds; nil keeps the serial 1.
		MaxConcurrent: t.newGroupMaxConcurrent(),
	}
	t.Groups[path] = group
	t.Expanded[path] = true
	t.rebuildGroupList()
	return group
}

// CreateSubgroup creates a new empty group under a parent group
func (t *GroupTree) CreateSubgroup(parentPath, name string) *Group {
	// Sanitize name to prevent path traversal and security issues
	sanitizedName := sanitizeGroupName(name)
	childPath := strings.ReplaceAll(sanitizedName, " ", "-")
	fullPath := parentPath + "/" + childPath

	if _, exists := t.Groups[fullPath]; exists {
		return t.Groups[fullPath]
	}

	// Count existing siblings to assign sibling-relative order
	siblingCount := 0
	for p := range t.Groups {
		if getParentPath(p) == parentPath {
			siblingCount++
		}
	}

	group := &Group{
		Name:     sanitizedName,
		Path:     fullPath,
		Expanded: true,
		Sessions: []*Instance{},
		Order:    siblingCount, // Order among siblings
		// v1.9.1: subgroups also default to serial. See CreateGroup.
		// [group_defaults].max_concurrent overrides via DefaultMaxConcurrent.
		MaxConcurrent: t.newGroupMaxConcurrent(),
	}
	t.Groups[fullPath] = group
	t.Expanded[fullPath] = true
	t.rebuildGroupList()
	return group
}

// CreateGroupPath ensures every level of a (possibly nested) group path exists,
// creating any missing intermediate groups, and returns the leaf group.
//
// Unlike CreateGroup, it treats "/" as a path separator instead of letting
// sanitizeGroupName flatten it into a hyphen, so "work/bar" creates "work" and
// "work/bar" rather than a single flat "work-bar" group (see issue #1357).
func (t *GroupTree) CreateGroupPath(path string) *Group {
	var parentPath string
	var leaf *Group
	for _, segment := range strings.Split(path, "/") {
		if strings.TrimSpace(segment) == "" {
			continue // tolerate leading/trailing/duplicate separators
		}
		if parentPath == "" {
			leaf = t.CreateGroup(segment)
		} else {
			leaf = t.CreateSubgroup(parentPath, segment)
		}
		if leaf == nil {
			return nil
		}
		parentPath = leaf.Path
	}
	return leaf
}

// typedLevelNames maps each level of path to the display name the user typed
// for it, when typed is path as typed (same levels, each canonical to the
// level's last segment, case aside for levels that matched an existing group).
func typedLevelNames(path, typed string) map[string]string {
	var typedLevels []string
	for _, segment := range strings.Split(typed, "/") {
		if strings.TrimSpace(segment) != "" {
			typedLevels = append(typedLevels, segment)
		}
	}
	levels := strings.Split(path, "/")
	if len(levels) != len(typedLevels) {
		return nil
	}
	names := make(map[string]string, len(levels))
	for i, level := range levels {
		if !strings.EqualFold(CanonicalGroupPath(typedLevels[i]), level) {
			return nil
		}
		names[strings.Join(levels[:i+1], "/")] = sanitizeGroupName(typedLevels[i])
	}
	return names
}

// CreateGroupPathTyped is CreateGroupPath for a path resolved from what the
// user typed: a level it creates gets the typed display name, as `group
// create` gives it ("New Team" at path "New-Team"). Existing levels are kept.
func (t *GroupTree) CreateGroupPathTyped(path, typed string) *Group {
	names := typedLevelNames(path, typed)
	var existed []string
	for level := path; level != ""; level = getParentPath(level) {
		if _, ok := t.Groups[level]; ok {
			existed = append(existed, level)
		}
	}
	leaf := t.CreateGroupPath(path)
	for level := path; level != ""; level = getParentPath(level) {
		group, ok := t.Groups[level]
		if !ok || names[level] == "" || slices.Contains(existed, level) {
			continue
		}
		group.Name = names[level]
	}
	return leaf
}

// EnsureGroupForNewSession makes sure the group of inst, a session being
// created, exists at every level and returns it. A level that is in the tree
// only because inst points at it (no stored row, no other session in it or
// below it) is a new group: when typed is the group path as the user typed it
// (or as it was taken from the project directory), the level gets the typed
// name, as `group create` gives it ("My Team" at path "My-Team"). Groups that
// existed before keep their name.
func (t *GroupTree) EnsureGroupForNewSession(inst *Instance, typed string) *Group {
	if inst == nil || inst.GroupPath == "" {
		return nil
	}
	// The tree was built with inst, so its group is normally there already;
	// a group stored under a path that is not canonical (older data) is
	// kept as it is, never doubled by a canonical twin.
	leaf, ok := t.Groups[inst.GroupPath]
	if !ok {
		leaf = t.CreateGroupPath(inst.GroupPath)
	}
	for path, name := range typedLevelNames(inst.GroupPath, typed) {
		if group, ok := t.Groups[path]; ok && group.derived && path != DefaultGroupPath && t.holdsOnly(path, inst) {
			group.Name = name
		}
	}
	return leaf
}

// holdsOnly reports whether no session other than inst is in the group at
// path or in a group below it.
func (t *GroupTree) holdsOnly(path string, inst *Instance) bool {
	for groupPath, group := range t.Groups {
		if groupPath != path && !strings.HasPrefix(groupPath, path+"/") {
			continue
		}
		for _, s := range group.Sessions {
			if s != inst {
				return false
			}
		}
	}
	return true
}

// RenameTargetPath returns the group path that RenameGroup(oldPath, newName)
// would move the group to, applying the same sanitization and parent-path
// preservation. Exposed so callers can detect a collision with an existing,
// different group at the target before renaming (see the reload-race reapply).
func (t *GroupTree) RenameTargetPath(oldPath, newName string) string {
	newBasePath := strings.ReplaceAll(sanitizeGroupName(newName), " ", "-")
	if parentPath := getParentPath(oldPath); parentPath != "" {
		return parentPath + "/" + newBasePath
	}
	return newBasePath
}

// RenameGroup renames a group and updates all subgroups.
// Returns ErrGroupNotFound if oldPath doesn't exist, or ErrGroupAlreadyExists if the target path collides.
func (t *GroupTree) RenameGroup(oldPath, newName string) error {
	group, exists := t.Groups[oldPath]
	if !exists {
		return fmt.Errorf("%w: %s", ErrGroupNotFound, oldPath)
	}

	// Sanitize name to prevent path traversal and security issues
	sanitizedName := sanitizeGroupName(newName)
	newPath := t.RenameTargetPath(oldPath, newName)

	if newPath == oldPath {
		group.Name = sanitizedName
		return nil
	}

	if _, clash := t.Groups[newPath]; clash {
		return fmt.Errorf("%w: %s", ErrGroupAlreadyExists, newPath)
	}
	for path := range t.Groups {
		if strings.HasPrefix(path, oldPath+"/") {
			newSubPath := newPath + path[len(oldPath):]
			if _, clash := t.Groups[newSubPath]; clash {
				return fmt.Errorf("%w: %s", ErrGroupAlreadyExists, newSubPath)
			}
		}
	}

	// Update all sessions in the group
	for _, sess := range group.Sessions {
		sess.GroupPath = newPath
	}

	// Update all subgroups (groups whose path starts with oldPath + "/")
	subgroupsToUpdate := make(map[string]*Group)
	for path, g := range t.Groups {
		if strings.HasPrefix(path, oldPath+"/") {
			newSubPath := newPath + path[len(oldPath):] // Replace prefix
			// Update sessions in subgroup
			for _, sess := range g.Sessions {
				sess.GroupPath = newSubPath
			}
			g.Path = newSubPath
			subgroupsToUpdate[path] = g
		}
	}

	// Remove old subgroup entries and add with new paths
	for oldSubPath, g := range subgroupsToUpdate {
		delete(t.Groups, oldSubPath)
		t.Groups[g.Path] = g
		expanded := t.Expanded[oldSubPath]
		delete(t.Expanded, oldSubPath)
		t.Expanded[g.Path] = expanded
	}

	// Update the main group
	group.Name = sanitizedName
	group.Path = newPath

	// Update maps for main group
	delete(t.Groups, oldPath)
	t.Groups[newPath] = group
	delete(t.Expanded, oldPath)
	t.Expanded[newPath] = group.Expanded

	t.rebuildGroupList()
	return nil
}

// MoveGroupTo reparents a group (and its entire subtree) under destParentPath.
// An empty destParentPath promotes the group to root level. Returns an error
// for: unknown source, source == DefaultGroupPath, unknown destParent,
// destParent == source or its descendant (circular), or a collision at the
// target path. Same-parent call is a no-op.
//
// This is the engine behind the #447 "group change" CLI / TUI.
func (t *GroupTree) MoveGroupTo(sourcePath, destParentPath string) error {
	if sourcePath == "" {
		return fmt.Errorf("source group path is required")
	}
	if sourcePath == DefaultGroupPath {
		return fmt.Errorf("the default group %q cannot be moved", DefaultGroupPath)
	}

	src, ok := t.Groups[sourcePath]
	if !ok {
		return fmt.Errorf("source group %q does not exist", sourcePath)
	}

	if destParentPath != "" {
		if _, ok := t.Groups[destParentPath]; !ok {
			return fmt.Errorf("destination parent group %q does not exist", destParentPath)
		}
	}

	if destParentPath == sourcePath ||
		strings.HasPrefix(destParentPath, sourcePath+"/") {
		return fmt.Errorf("cannot move %q under itself or its descendant %q", sourcePath, destParentPath)
	}

	baseName := sourcePath
	if idx := strings.LastIndex(sourcePath, "/"); idx >= 0 {
		baseName = sourcePath[idx+1:]
	}
	currentParent := getParentPath(sourcePath)
	if currentParent == destParentPath {
		return nil
	}

	newPath := baseName
	if destParentPath != "" {
		newPath = destParentPath + "/" + baseName
	}
	if _, collide := t.Groups[newPath]; collide {
		return fmt.Errorf("target path %q already exists", newPath)
	}

	subgroupsToRewrite := make(map[string]*Group)
	for path, g := range t.Groups {
		if strings.HasPrefix(path, sourcePath+"/") {
			newSubPath := newPath + path[len(sourcePath):]
			if _, collide := t.Groups[newSubPath]; collide {
				return fmt.Errorf("target subpath %q already exists", newSubPath)
			}
			for _, sess := range g.Sessions {
				sess.GroupPath = newSubPath
			}
			g.Path = newSubPath
			subgroupsToRewrite[path] = g
		}
	}

	for _, sess := range src.Sessions {
		sess.GroupPath = newPath
	}
	src.Path = newPath

	delete(t.Groups, sourcePath)
	t.Groups[newPath] = src
	expanded := t.Expanded[sourcePath]
	delete(t.Expanded, sourcePath)
	t.Expanded[newPath] = expanded

	for oldSubPath, g := range subgroupsToRewrite {
		delete(t.Groups, oldSubPath)
		t.Groups[g.Path] = g
		e := t.Expanded[oldSubPath]
		delete(t.Expanded, oldSubPath)
		t.Expanded[g.Path] = e
	}

	t.rebuildGroupList()
	return nil
}

// DeleteGroupDestination returns the path of the group that receives the
// sessions of the group at path (and of its subgroups) when it is deleted: the
// parent group, or the default group for a root group or a parent that is not
// in the tree. It is the one rule for the CLI, the TUI and the web.
func (t *GroupTree) DeleteGroupDestination(path string) string {
	if parent := getParentPath(path); parent != "" {
		if _, ok := t.Groups[parent]; ok {
			return parent
		}
	}
	return DefaultGroupPath
}

// DeleteGroupDestinationName is the display name of DeleteGroupDestination.
func (t *GroupTree) DeleteGroupDestinationName(path string) string {
	dest := t.DeleteGroupDestination(path)
	if group, ok := t.Groups[dest]; ok && group.Name != "" {
		return group.Name
	}
	return DefaultGroupName
}

// DeleteGroup deletes a group and all its subgroups, and moves their sessions
// to DeleteGroupDestination(path): the parent group, else the default group.
func (t *GroupTree) DeleteGroup(path string) []*Instance {
	group, exists := t.Groups[path]
	if !exists || path == DefaultGroupPath {
		return nil
	}

	// Collect all sessions from this group and all subgroups
	allMovedSessions := []*Instance{}

	// Find and delete all subgroups first (groups whose path starts with this path + "/")
	subgroupPaths := []string{}
	for groupPath := range t.Groups {
		if strings.HasPrefix(groupPath, path+"/") {
			subgroupPaths = append(subgroupPaths, groupPath)
		}
	}

	// Collect sessions from subgroups and delete them
	for _, subPath := range subgroupPaths {
		if subGroup, exists := t.Groups[subPath]; exists {
			t.queueGroupDeletion(subGroup)
			allMovedSessions = append(allMovedSessions, subGroup.Sessions...)
			delete(t.Groups, subPath)
			delete(t.Expanded, subPath)
		}
	}

	t.queueGroupDeletion(group)

	// Add sessions from the main group
	allMovedSessions = append(allMovedSessions, group.Sessions...)

	// Only touch the default group when there are sessions that need a new home.
	// Otherwise deleting an empty non-default group would spuriously materialize
	// a "My Sessions" group the user never asked for.
	if len(allMovedSessions) > 0 {
		destPath := t.DeleteGroupDestination(path)
		for _, sess := range allMovedSessions {
			sess.GroupPath = destPath
		}

		destGroup, exists := t.Groups[destPath]
		if !exists {
			// Only the default group can be missing here.
			destGroup = &Group{
				derived:  true,
				Name:     DefaultGroupName,
				Path:     DefaultGroupPath,
				Expanded: true,
				Sessions: []*Instance{},
			}
			t.Groups[DefaultGroupPath] = destGroup
		}
		destGroup.Sessions = append(destGroup.Sessions, allMovedSessions...)
	}

	// Remove the main group
	delete(t.Groups, path)
	delete(t.Expanded, path)
	t.rebuildGroupList()

	t.initializeDerivedSnapshots()
	return allMovedSessions
}

// GetAllInstances returns all instances in order
func (t *GroupTree) GetAllInstances() []*Instance {
	instances := []*Instance{}
	for _, group := range t.GroupList {
		instances = append(instances, group.Sessions...)
	}
	return instances
}

// GetGroupNames returns all group names for selection
func (t *GroupTree) GetGroupNames() []string {
	names := make([]string, len(t.GroupList))
	for i, g := range t.GroupList {
		names[i] = g.Name
	}
	return names
}

// SessionCount returns total session count
func (t *GroupTree) SessionCount() int {
	count := 0
	for _, g := range t.Groups {
		count += len(g.Sessions)
	}
	return count
}

// SessionCountForGroup returns session count for a group INCLUDING all its subgroups
// This enables hierarchical counts like "Project (5)" where 5 includes all nested sessions
func (t *GroupTree) SessionCountForGroup(groupPath string) int {
	count := 0
	for path, g := range t.Groups {
		// Count this group if it matches OR is a subgroup (prefix match)
		if path == groupPath || strings.HasPrefix(path, groupPath+"/") {
			count += len(g.Sessions)
		}
	}
	return count
}

// GroupCount returns total group count
func (t *GroupTree) GroupCount() int {
	return len(t.Groups)
}

// AddSession adds a session to the appropriate group
func (t *GroupTree) AddSession(inst *Instance) {
	groupPath := inst.GroupPath
	if groupPath == "" {
		groupPath = DefaultGroupPath
		inst.GroupPath = groupPath
	}

	group, exists := t.Groups[groupPath]
	if !exists {
		// Ensure parent groups exist for hierarchical paths
		t.ensureParentGroupsExist(groupPath)
		// Use proper name for default group, otherwise extract name from path
		name := extractGroupName(groupPath)
		if groupPath == DefaultGroupPath {
			name = DefaultGroupName
		}
		group = &Group{
			derived:  true,
			Name:     name,
			Path:     groupPath,
			Expanded: true,
			Sessions: []*Instance{},
			Order:    len(t.GroupList),
		}
		t.Groups[groupPath] = group
		t.Expanded[groupPath] = true
		t.rebuildGroupList()
	}
	inst.Order = nextOrder(group.Sessions)
	group.Sessions = append(group.Sessions, inst)
	t.updateGroupDefaultPath(groupPath)
	t.initializeDerivedSnapshots()
}

// RemoveSession removes a session from its group
func (t *GroupTree) RemoveSession(inst *Instance) {
	groupPath := inst.GroupPath
	if groupPath == "" {
		groupPath = DefaultGroupPath
	}

	if group, exists := t.Groups[groupPath]; exists {
		for i, s := range group.Sessions {
			if s.ID == inst.ID {
				group.Sessions = append(group.Sessions[:i], group.Sessions[i+1:]...)
				break
			}
		}
		// NOTE: We do NOT delete empty groups - they persist until explicitly deleted
	}
}

// GetGroupPaths returns all group paths for selection
func (t *GroupTree) GetGroupPaths() []string {
	paths := make([]string, len(t.GroupList))
	for i, g := range t.GroupList {
		paths[i] = g.Path
	}
	return paths
}

// SyncWithInstances updates the tree with a new set of instances
// while preserving existing group structure (including empty groups)
func (t *GroupTree) SyncWithInstances(instances []*Instance) {
	// Clear all sessions from groups (but keep the groups)
	for _, group := range t.Groups {
		group.Sessions = []*Instance{}
	}

	// Re-add all instances to their groups
	for _, inst := range instances {
		groupPath := inst.GroupPath
		if groupPath == "" {
			groupPath = DefaultGroupPath
			inst.GroupPath = groupPath
		}

		group, exists := t.Groups[groupPath]
		if !exists {
			// Ensure parent groups exist for hierarchical paths
			t.ensureParentGroupsExist(groupPath)
			// Create new group for this session's path
			// Use proper name for default group, otherwise extract name from path
			name := extractGroupName(groupPath)
			if groupPath == DefaultGroupPath {
				name = DefaultGroupName
			}
			group = &Group{
				derived:  true,
				Name:     name,
				Path:     groupPath,
				Expanded: true,
				Sessions: []*Instance{},
				Order:    len(t.GroupList),
			}
			t.Groups[groupPath] = group
			t.Expanded[groupPath] = true
			t.rebuildGroupList()
		}
		group.Sessions = append(group.Sessions, inst)
	}

	// Sort sessions within each group by persisted Order
	for _, group := range t.Groups {
		sort.SliceStable(group.Sessions, func(i, j int) bool {
			return group.Sessions[i].Order < group.Sessions[j].Order
		})
	}

	// Always rebuild GroupList at the end to ensure consistency between
	// Groups map and GroupList slice. This fixes the bug where flatItems
	// could be empty while instances has data (filter bar shows counts
	// but main panel shows "No Sessions Yet").
	t.rebuildGroupList()

	// Update default paths for all groups after syncing
	for groupPath := range t.Groups {
		t.updateGroupDefaultPath(groupPath)
	}
	t.initializeDerivedSnapshots()
}

// ShallowCopyForSave creates a copy of the GroupTree that's safe to use
// from a goroutine for saving purposes. It deep copies the Group structs
// to prevent data races when the main thread modifies group fields
// (Name, Path, Expanded, Order) while a background goroutine reads them.
func (t *GroupTree) ShallowCopyForSave() *GroupTree {
	if t == nil {
		return nil
	}

	// Deep copy Group structs to prevent data races
	// The save goroutine reads Name, Path, Expanded, Order fields
	// which could be modified by the main thread (e.g., renaming, collapsing)
	groupListCopy := make([]*Group, len(t.GroupList))
	for i, g := range t.GroupList {
		groupListCopy[i] = &Group{
			saveOwner: g, derived: g.derived,
			Name:          g.Name,
			Path:          g.Path,
			Expanded:      g.Expanded,
			Order:         g.Order,
			DefaultPath:   g.DefaultPath,
			MaxConcurrent: g.MaxConcurrent,
			// Don't copy Sessions - not needed for save, only metadata is saved
		}
		groupListCopy[i].storageSnapshot.Store(g.storageSnapshot.Load())
	}

	return &GroupTree{
		groupDeletes: t.groupDeletes, frozenDeletes: true, savedDeletes: t.deletionSnapshot(),
		GroupList: groupListCopy,
		// Groups and Expanded maps not needed since only GroupList is iterated in save
	}
}

// mostRecentPathForSessions returns the project path from the most recently accessed session
// in the given list. Returns empty string if no sessions have paths. Each
// session's path and worktree root are read under its lock: a web or CLI
// edit writes ProjectPath under it (#3639). Its callers are dialog opens
// and quick-create, action paths that may wait for that lock, never draws.
func mostRecentPathForSessions(sessions []*Instance) string {
	if len(sessions) == 0 {
		return ""
	}

	var mostRecent time.Time
	found := false
	path := ""
	for _, s := range sessions {
		p, root := s.projectPathAndWorktreeRoot()
		if p == "" {
			continue
		}
		accessed := s.GetLastAccessedAtThreadSafe()
		if !found || accessed.After(mostRecent) {
			found, mostRecent = true, accessed
			// Prefer the original repo root over a worktree path so the new-session
			// dialog doesn't pre-populate with a path that may not exist.
			path = p
			if root != "" {
				path = root
			}
		}
	}
	return path
}

// projectPathAndWorktreeRoot reads ProjectPath and WorktreeRepoRoot under
// the read lock, as one copy.
func (inst *Instance) projectPathAndWorktreeRoot() (path, worktreeRoot string) {
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.ProjectPath, inst.WorktreeRepoRoot
}

// resolveGroupDefaultPath normalizes a default path and maps linked git
// worktree paths to their base repository root.
func resolveGroupDefaultPath(defaultPath string) string {
	defaultPath = strings.TrimSpace(defaultPath)
	if defaultPath == "" {
		return ""
	}

	// Expand ~ for user-supplied paths.
	if defaultPath == "~" || strings.HasPrefix(defaultPath, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if defaultPath == "~" {
				defaultPath = home
			} else {
				defaultPath = filepath.Join(home, defaultPath[2:])
			}
		}
	}

	if !filepath.IsAbs(defaultPath) {
		if abs, err := filepath.Abs(defaultPath); err == nil {
			defaultPath = abs
		}
	}

	info, err := os.Stat(defaultPath)
	if err != nil || !info.IsDir() {
		return defaultPath
	}

	if !git.IsGitRepo(defaultPath) {
		return defaultPath
	}

	// Only collapse LINKED worktrees (`git worktree add`) to their base
	// repository root — a transient worktree path shouldn't become the stored
	// default. A plain subdirectory inside the main working tree is a
	// legitimate default path, so store it verbatim: GetWorktreeBaseRoot would
	// otherwise map it to the repo root via GetRepoRoot.
	if !git.IsLinkedWorktree(defaultPath) {
		return defaultPath
	}

	baseRoot, err := git.GetWorktreeBaseRoot(defaultPath)
	if err != nil || baseRoot == "" {
		return defaultPath
	}

	return baseRoot
}

// resolveGroupDefaultPath does an os.Stat plus up to three git subprocess calls
// (IsGitRepo, IsLinkedWorktree, GetWorktreeBaseRoot). updateGroupDefaultPath
// calls it once per group on EVERY tree build, and a tree build runs on the
// bubbletea main goroutine inside the loadSessionsMsg handler (fired on each
// storage change). On a large deck this measured ~21ms × N groups ≈ 800ms of
// main-goroutine freeze per reload — the same subprocess-storm class as the
// nav-freeze fix, just in the group-tree path.
//
// The result is a pure function of the path's on-disk git/worktree state, which
// is effectively static across reloads (a repo does not flip linked-worktree
// status every 30s). So cache it stale-while-revalidate: serve the last known
// result to the main goroutine instantly and, when the entry is past TTL,
// refresh it once in the background. Only the first-ever resolution of a path
// blocks (cold cache, one-time splash cost); every subsequent reload is O(map
// lookup). The background refresher touches ONLY this mutex-guarded map — never
// a GroupTree/Group/Instance — so it cannot corrupt group state.
//
// Set-time callers (SetDefaultPathForGroup, ReconcileDeclarativeGroups,
// DefaultPathForGroup) deliberately keep using resolveGroupDefaultPath directly
// so an explicit "use this path" always resolves fresh; only the defensive
// per-load re-normalization in updateGroupDefaultPath goes through the cache.

const defaultPathCacheTTL = 60 * time.Second

type resolvedDefaultPathEntry struct {
	result     string
	computedAt time.Time
	refreshing bool
}

var (
	defaultPathCacheMu sync.Mutex
	defaultPathCache   = map[string]*resolvedDefaultPathEntry{}
)

// resolveGroupDefaultPathCached is the reload-path variant of
// resolveGroupDefaultPath: non-blocking after the first resolution of a given
// path (stale-while-revalidate). See resolveGroupDefaultPath's header.
func resolveGroupDefaultPathCached(defaultPath string) string {
	if strings.TrimSpace(defaultPath) == "" {
		return ""
	}

	defaultPathCacheMu.Lock()
	if entry, ok := defaultPathCache[defaultPath]; ok {
		if time.Since(entry.computedAt) > defaultPathCacheTTL && !entry.refreshing {
			entry.refreshing = true
			go refreshGroupDefaultPathCache(defaultPath)
		}
		result := entry.result
		defaultPathCacheMu.Unlock()
		return result
	}
	defaultPathCacheMu.Unlock()

	// Cold cache: resolve synchronously (first-ever lookup of this path).
	result := resolveGroupDefaultPath(defaultPath)
	defaultPathCacheMu.Lock()
	defaultPathCache[defaultPath] = &resolvedDefaultPathEntry{result: result, computedAt: time.Now()}
	defaultPathCacheMu.Unlock()
	return result
}

// refreshGroupDefaultPathCache re-resolves a path off the main goroutine and
// replaces its cache entry. Runs only via resolveGroupDefaultPathCached, one at
// a time per path (guarded by the entry.refreshing flag).
func refreshGroupDefaultPathCache(defaultPath string) {
	result := resolveGroupDefaultPath(defaultPath)
	defaultPathCacheMu.Lock()
	defaultPathCache[defaultPath] = &resolvedDefaultPathEntry{result: result, computedAt: time.Now()}
	defaultPathCacheMu.Unlock()
}

// ExplicitDefaultPathForGroup returns the group's explicitly configured
// default_path (resolved), and whether one is set at all. It never falls back
// to the most-recent-session heuristic.
//
// Issue #1879: DefaultPathForGroup collapses "the user configured this group's
// default_path" and "nothing is configured, here's a guess from the group's
// sessions" into one string, so a caller cannot tell them apart. Any CLI that
// implements the documented resolution chain (group default_path → global
// config default_path → cwd) must consult this, not DefaultPathForGroup —
// otherwise a single session in the group makes the global default_path
// unreachable.
func (t *GroupTree) ExplicitDefaultPathForGroup(groupPath string) (string, bool) {
	group, exists := t.Groups[groupPath]
	if !exists || group.DefaultPath == "" {
		return "", false
	}

	resolved := resolveGroupDefaultPath(group.DefaultPath)
	if resolved == "" {
		return "", false
	}
	return resolved, true
}

// RecentSessionPathForGroup returns the derived, non-authoritative default: the
// project path (or worktree repo root) of the group's most recently accessed
// session. It is a convenience guess, not a configured value — see
// ExplicitDefaultPathForGroup.
func (t *GroupTree) RecentSessionPathForGroup(groupPath string) string {
	group, exists := t.Groups[groupPath]
	if !exists {
		return ""
	}

	return resolveGroupDefaultPath(mostRecentPathForSessions(group.Sessions))
}

// DefaultPathForGroup returns the effective default path for creating new sessions
// in the group: explicit configured default_path first, then most recent session path.
//
// The two sources are indistinguishable in the return value, which is fine for
// UI prefill (the TUI new-session dialog) but wrong for the CLI resolution
// chain — see ExplicitDefaultPathForGroup / RecentSessionPathForGroup.
func (t *GroupTree) DefaultPathForGroup(groupPath string) string {
	if explicit, ok := t.ExplicitDefaultPathForGroup(groupPath); ok {
		return explicit
	}

	return t.RecentSessionPathForGroup(groupPath)
}

// SetDefaultPathForGroup sets (or clears) an explicit default path for a group.
func (t *GroupTree) SetDefaultPathForGroup(groupPath, defaultPath string) bool {
	group, exists := t.Groups[groupPath]
	if !exists {
		return false
	}

	group.DefaultPath = resolveGroupDefaultPath(defaultPath)
	return true
}

// updateGroupDefaultPath normalizes persisted explicit default paths.
// Derived fallback paths are computed on demand in DefaultPathForGroup().
func (t *GroupTree) updateGroupDefaultPath(groupPath string) {
	group, exists := t.Groups[groupPath]
	if !exists {
		return
	}

	if group.DefaultPath != "" {
		// Cached (stale-while-revalidate): this runs once per group on every
		// tree build, which happens on the bubbletea main goroutine during the
		// loadSessionsMsg handler. The uncached resolveGroupDefaultPath here was
		// ~800ms of main-thread freeze per reload on a large deck.
		group.DefaultPath = resolveGroupDefaultPathCached(group.DefaultPath)
	}
}
