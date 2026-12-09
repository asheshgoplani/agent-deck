package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// buildRemoteFlatItems renders a single remote's sessions as a nested
// group tree instead of a flat Level-1 dump (#1553).
//
// Before this helper the remote-append loop in rebuildFlatItems emitted one
// ItemTypeRemoteGroup header per remote and appended every session flat at
// Level 1, discarding sessions[i].Group even though RemoteSessionInfo.Group
// crosses the wire (internal/session/ssh.go). This buckets each remote's
// sessions by their Group path (empty Group -> session.DefaultGroupPath),
// emits intermediate headers for nested "a/b/c" paths, and places sessions one
// level below their owning group — mirroring how the local tree nests groups.
// A session whose parent_session_id names another session of the same bucket
// (a conductor's child) sits directly under that parent, one level deeper
// (#2450, see remoteNestedParents).
//
// The returned slice always starts with the Level-0 remote header
// (Path = "remotes/<name>"), so callers append it directly. Sub-group headers
// carry Path = "remotes/<name>/<group-path>" so cursor-identity restore, which
// matches ItemTypeRemoteGroup on RemoteName+Path, keeps working unchanged.
//
// collapsed holds the header paths the user has folded shut, keyed exactly like
// Item.Path. A collapsed header is still emitted — only its descendants are
// withheld — so the row stays on screen and can be reopened. Passing nil emits
// the full tree, which is what every caller did before collapsing existed.
func buildRemoteFlatItems(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool) []session.Item {
	return buildRemoteFlatItemsOrdered(remoteName, sessions, collapsed, nil)
}

// buildRemoteFlatItemsOrdered is buildRemoteFlatItems with the manual
// row-order overlay (#1875) applied. order holds THIS remote's group path ->
// session IDs (i.e. remoteOrder.forRemote(remoteName)) and may be nil, in
// which case each bucket keeps the order the remote listed.
func buildRemoteFlatItemsOrdered(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string) []session.Item {
	return buildRemoteFlatItemsWithGroups(remoteName, sessions, collapsed, order, nil)
}

// buildRemoteFlatItemsWithGroups is buildRemoteFlatItemsWithEmptyGroups with
// empty groups left out: only groups that currently hold a session get a
// header row. Filtered views (status, time, archived) use this form so a
// filter never surfaces an empty folder as if it matched.
func buildRemoteFlatItemsWithGroups(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string, groupPaths []string) []session.Item {
	return buildRemoteFlatItemsWithEmptyGroups(remoteName, sessions, collapsed, order, groupPaths, false)
}

// buildRemoteFlatItemsWithEmptyGroups is buildRemoteFlatItemsOrdered with the
// remote's OWN group order applied to the group headers. groupPaths is the
// remote's group list as `group list --json` returned it (see
// SSHRunner.FetchGroupPaths): siblings in the remote's persisted order, a
// parent before its children. It may be nil or incomplete, in which case the
// groups it does not mention keep their lexicographic order, so a remote too
// old to report the list, or a group seen only on a session, renders exactly
// as before.
//
// With includeEmpty set, every path in groupPaths also gets a header row even
// when no session lives in it, so a group just created on the remote (or one
// emptied by moves) stays visible and addressable, the way an empty local
// group renders as "name (0)". This is the remote's own list, so a remote too
// old to report one simply shows no empty groups.
func buildRemoteFlatItemsWithEmptyGroups(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string, groupPaths []string, includeEmpty bool) []session.Item {
	var emptyPaths []string
	if includeEmpty {
		emptyPaths = groupPaths
	}
	return buildRemoteRows(remoteName, sessions, collapsed, order, groupPaths, emptyPaths, nil, nil)
}

// buildRemoteRows is buildRemoteFlatItemsWithEmptyGroups with the two uses of
// the group list apart: groupPaths only ranks siblings, and each path in
// emptyPaths that holds none of sessions gets a header-only row.
//
// parentFolds holds the IDs of this remote's parent rows whose child list the
// user folded shut (#3223). A folded parent keeps its row; only the children
// nested under it are withheld. A child shown top-level because its parent is
// not in sessions (filtered, archived or in another group) is never hidden.
// childCounts, when not nil, receives each emitted parent's ID -> the number
// of children nested under it, folded or not, so the fold keys and badge
// follow the same nesting the rows do.
func buildRemoteRows(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string, groupPaths, emptyPaths []string, parentFolds map[string]bool, childCounts map[string]int) []session.Item {
	items := make([]session.Item, 0, len(sessions)+2)

	// The sort key orders remote rows by the same mode as local ones. In
	// `creation` mode this is a no-op and the caller's order (the remote's own
	// listing order) stands, with the manual overlay applied below; any other
	// mode replaces both, so the overlay is skipped.
	sortMode := session.CurrentGroupSortMode()
	if sortMode != session.GroupSortCreation {
		sorted := make([]session.RemoteSessionInfo, len(sessions))
		copy(sorted, sessions)
		session.SortRemoteSessionInfos(sorted)
		sessions = sorted
		order = nil
	}

	remoteRoot := "remotes/" + remoteName

	// Level-0 remote header. Rendering/latency for this row is unchanged.
	items = append(items, session.Item{
		Type:       session.ItemTypeRemoteGroup,
		RemoteName: remoteName,
		Path:       remoteRoot,
		Level:      0,
	})

	// Whole remote folded shut: the header alone, no groups and no sessions.
	if collapsed[remoteRoot] {
		return items
	}

	// Bucket sessions by normalized group path. Preserve input order within a
	// bucket (the fetch layer already sorted them) by tracking indices.
	buckets := make(map[string][]int)
	for i := range sessions {
		g := normalizeRemoteGroupPath(sessions[i].Group)
		buckets[g] = append(buckets[g], i)
	}

	// Sort group paths so that a parent path lands directly before all of its
	// descendants ("a" < "a/b" < "a/c" < "b"), which lets us emit intermediate
	// headers with a simple prefix walk. Siblings follow the remote's own
	// group order where it is known and their names otherwise.
	bucketPaths := make([]string, 0, len(buckets)+len(groupPaths))
	for g := range buckets {
		bucketPaths = append(bucketPaths, g)
	}
	for _, p := range emptyPaths {
		g := normalizeRemoteGroupPath(p)
		if _, has := buckets[g]; !has {
			buckets[g] = nil // header only, no session rows
			bucketPaths = append(bucketPaths, g)
		}
	}
	sortRemoteGroupPaths(bucketPaths, remoteGroupRank(groupPaths))

	emitted := make(map[string]bool) // group paths whose header we already wrote

	for _, gp := range bucketPaths {
		// Emit a header for every not-yet-emitted prefix of this group path so
		// nested "a/b/c" gets headers for "a", "a/b", "a/b/c" in order.
		segments := strings.Split(gp, "/")
		prefix := ""
		hidden := false // an ancestor header (or gp itself) is collapsed
		for depth, seg := range segments {
			if prefix == "" {
				prefix = seg
			} else {
				prefix = prefix + "/" + seg
			}
			// Set by the previous iteration: everything below that ancestor
			// stays unwritten, including the deeper headers of this path.
			if hidden {
				break
			}
			full := remoteRoot + "/" + prefix
			if !emitted[prefix] {
				emitted[prefix] = true
				items = append(items, session.Item{
					Type:       session.ItemTypeRemoteGroup,
					RemoteName: remoteName,
					Path:       full,
					Level:      depth + 1, // Level 0 is the remote header
				})
			}
			// Checked outside the emit guard: a header emitted while walking an
			// earlier sibling path must still hide this path's descendants.
			if collapsed[full] {
				hidden = true
			}
		}
		if hidden {
			continue // sessions of a collapsed group stay folded away
		}

		// Sessions sit one level below their owning group header.
		sessionLevel := len(segments) + 1
		// #1875: the user's manual order for this bucket, if any.
		idxs := orderRemoteBucket(sessions, buckets[gp], order[gp])

		// #2450: a child whose parent is in this bucket sits directly under
		// it, one level deeper, like a local sub-session. The overlay order
		// above still decides the order of top-level rows and, among
		// themselves, of one parent's children.
		ids := make([]string, len(idxs))
		parents := make([]string, len(idxs))
		for k, idx := range idxs {
			ids[k] = sessions[idx].ID
			parents[k] = sessions[idx].ParentSessionID
		}
		nested := remoteNestedParents(ids, parents)
		top := make([]int, 0, len(idxs))
		children := make(map[string][]int, len(nested))
		for _, idx := range idxs {
			if parentID, ok := nested[sessions[idx].ID]; ok {
				children[parentID] = append(children[parentID], idx)
				continue
			}
			top = append(top, idx)
		}
		if childCounts != nil {
			for parentID, kids := range children {
				childCounts[parentID] = len(kids)
			}
		}

		path := remoteRoot + "/" + gp
		for t, idx := range top {
			lastTop := t == len(top)-1
			kids := children[sessions[idx].ID]
			if parentFolds[sessions[idx].ID] {
				kids = nil
			}
			items = append(items, session.Item{
				Type:          session.ItemTypeRemoteSession,
				RemoteSession: &sessions[idx],
				RemoteName:    remoteName,
				Path:          path,
				Level:         sessionLevel,
				IsLastInGroup: lastTop && len(kids) == 0,
			})
			for k, kidx := range kids {
				lastKid := k == len(kids)-1
				items = append(items, session.Item{
					Type:                session.ItemTypeRemoteSession,
					RemoteSession:       &sessions[kidx],
					RemoteName:          remoteName,
					Path:                path,
					Level:               sessionLevel + 1,
					IsLastInGroup:       lastTop && lastKid,
					IsSubSession:        true,
					IsLastSubSession:    lastKid,
					ParentIsLastInGroup: lastTop,
				})
			}
		}
	}

	return items
}

// buildRemoteFlatItemsForViewMode is buildRemoteFlatItemsWithEmptyGroups with
// the "Active on top" view mode applied inside this one remote's section
// (#2947). The host header stays first; below it come the groups holding a
// live session with only those sessions, then a divider, then the groups again
// with the rest. Empty groups go below the divider. A parent row and its
// children move as one block (live if any of them is), so a child never
// renders away from its parent, and a folded group shows once: on top when
// anything under it is live. Every other mode, a folded host, or a remote
// with nothing to split builds the rows exactly as before.
//
// parentFolds and childCounts are passed on to buildRemoteRows: a folded
// parent's children stay hidden in whichever section the parent's block lands.
func buildRemoteFlatItemsForViewMode(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string, groupPaths []string, includeEmpty bool, mode session.GroupViewMode, opts session.ViewModeOptions, parentFolds map[string]bool, childCounts map[string]int) []session.Item {
	remoteRoot := "remotes/" + remoteName
	all := func() []session.Item {
		var emptyPaths []string
		if includeEmpty {
			emptyPaths = groupPaths
		}
		return buildRemoteRows(remoteName, sessions, collapsed, order, groupPaths, emptyPaths, parentFolds, childCounts)
	}
	if mode != session.GroupViewActiveTop || collapsed[remoteRoot] {
		return all()
	}
	top, bottom := splitRemoteSessionsActiveTop(remoteRoot, sessions, collapsed, opts)
	if len(top) == 0 {
		return all()
	}
	// Only a group with no session anywhere under it is empty. A group whose
	// sessions all went on top is not, and must not come back below the
	// divider as a header with nothing under it.
	var emptyPaths []string
	if includeEmpty {
		emptyPaths = genuinelyEmptyRemoteGroups(remoteRoot, sessions, collapsed, groupPaths)
	}
	if len(bottom) == 0 && len(emptyPaths) == 0 { // nothing sits below
		return all()
	}
	bottomRows := buildRemoteRows(remoteName, bottom, collapsed, order, groupPaths, emptyPaths, parentFolds, childCounts)
	rows := buildRemoteRows(remoteName, top, collapsed, order, groupPaths, nil, parentFolds, childCounts)
	rows = append(rows, session.Item{Type: session.ItemTypeDivider, DividerLabel: mode.DividerLabel(opts)})
	return append(rows, bottomRows[1:]...)
}

// genuinelyEmptyRemoteGroups returns the paths of groupPaths that hold no
// session, directly or in a subgroup. A path inside a folded group that does
// hold sessions is left out too: that folded header already shows once, with
// its sessions, and the empty path would only draw it a second time.
func genuinelyEmptyRemoteGroups(remoteRoot string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, groupPaths []string) []string {
	occupied := make(map[string]bool) // every group path, and each ancestor, holding a session
	for i := range sessions {
		prefix := ""
		for _, seg := range strings.Split(normalizeRemoteGroupPath(sessions[i].Group), "/") {
			prefix = joinGroupSegment(prefix, seg)
			occupied[prefix] = true
		}
	}
	var out []string
	for _, p := range groupPaths {
		g := normalizeRemoteGroupPath(p)
		if occupied[g] {
			continue
		}
		underOccupiedFold := false
		prefix := ""
		for _, seg := range strings.Split(g, "/") {
			prefix = joinGroupSegment(prefix, seg)
			if collapsed[remoteRoot+"/"+prefix] && occupied[prefix] {
				underOccupiedFold = true
				break
			}
		}
		if !underOccupiedFold {
			out = append(out, p)
		}
	}
	return out
}

// splitRemoteSessionsActiveTop sorts one remote's sessions into the rows
// above and below the active-on-top divider, keeping each slice in input
// order. Status comes from the remote's last snapshot; an archived row never
// counts as live (#1945).
func splitRemoteSessionsActiveTop(remoteRoot string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, opts session.ViewModeOptions) (top, bottom []session.RemoteSessionInfo) {
	live := func(s session.RemoteSessionInfo) bool {
		return !s.Archived && opts.CountsAsActive(session.Status(s.Status))
	}
	// unit names what a row moves with: its outermost folded ancestor group,
	// or else its parent block in its bucket (the same nesting the builder
	// draws, see remoteNestedParents).
	buckets := make(map[string][]int)
	for i := range sessions {
		g := normalizeRemoteGroupPath(sessions[i].Group)
		buckets[g] = append(buckets[g], i)
	}
	unit := make([]string, len(sessions))
	for g, idxs := range buckets {
		folded := ""
		prefix := ""
		for _, seg := range strings.Split(g, "/") {
			prefix = joinGroupSegment(prefix, seg)
			if collapsed[remoteRoot+"/"+prefix] {
				folded = prefix
				break
			}
		}
		if folded != "" {
			for _, i := range idxs {
				unit[i] = "fold\x00" + folded
			}
			continue
		}
		ids := make([]string, len(idxs))
		parents := make([]string, len(idxs))
		for k, i := range idxs {
			ids[k] = sessions[i].ID
			parents[k] = sessions[i].ParentSessionID
		}
		nested := remoteNestedParents(ids, parents)
		for k, i := range idxs {
			root := ids[k]
			if p, ok := nested[root]; ok {
				root = p
			}
			unit[i] = "row\x00" + g + "\x00" + root
			if root == "" {
				unit[i] = fmt.Sprintf("idx\x00%d", i) // ID-less rows stand alone
			}
		}
	}
	liveUnit := make(map[string]bool)
	for i := range sessions {
		if live(sessions[i]) {
			liveUnit[unit[i]] = true
		}
	}
	for i := range sessions {
		if liveUnit[unit[i]] {
			top = append(top, sessions[i])
		} else {
			bottom = append(bottom, sessions[i])
		}
	}
	return top, bottom
}

// remoteNestedParents decides which rows of one remote group bucket nest
// under another (#2450). ids and parents are parallel: each row's session ID
// and its ParentSessionID as the remote reported it. The result maps a child
// row's ID to the ID of the row it renders under; a row absent from the map
// stays top level.
//
// It follows the local tree's rules: nesting is a single level, so a row
// nests only when its parent is in the same bucket and that parent is not
// itself nested there (a grandchild, or both halves of a parent cycle, render
// flat). A parent outside the bucket, archived and filtered out, in another
// group, or a remote too old to send parent_session_id, leaves the row flat
// exactly as before. A bucket with duplicate IDs cannot say which row is the
// parent, so nothing in it nests and every row is still emitted once.
func remoteNestedParents(ids, parents []string) map[string]string {
	parentOf := make(map[string]string, len(ids))
	for k, id := range ids {
		if id == "" {
			continue // an ID-less row can be neither a parent nor a child
		}
		if _, dup := parentOf[id]; dup {
			return nil
		}
		parentOf[id] = parents[k]
	}
	// linked reports whether id names a parent, other than itself, that is
	// in this bucket.
	linked := func(id string) bool {
		p := parentOf[id]
		if p == "" || p == id {
			return false
		}
		_, ok := parentOf[p]
		return ok
	}
	nested := make(map[string]string)
	for id, p := range parentOf {
		if linked(id) && !linked(p) {
			nested[id] = p
		}
	}
	return nested
}

// remoteGroupRank maps each remote group path to its index in the remote's
// own listing. A nil or empty listing yields an empty map, and every path
// then falls back to name order in sortRemoteGroupPaths.
func remoteGroupRank(groupPaths []string) map[string]int {
	rank := make(map[string]int, len(groupPaths))
	for i, p := range groupPaths {
		p = normalizeRemoteGroupPath(p)
		if _, seen := rank[p]; !seen {
			rank[p] = i
		}
	}
	return rank
}

// sortRemoteGroupPaths orders group paths for the header walk in
// buildRemoteFlatItemsWithGroups: a parent always precedes its descendants,
// and two paths that part ways at some segment are ordered by the remote's
// rank of the prefixes ending in that segment. Prefixes the remote did not
// rank compare by name, and a ranked prefix precedes an unranked one, which
// mirrors how the remote's own list puts persisted groups before anything
// that exists only as a session's Group string.
func sortRemoteGroupPaths(paths []string, rank map[string]int) {
	sort.SliceStable(paths, func(i, j int) bool {
		return remoteGroupPathLess(paths[i], paths[j], rank)
	})
}

func remoteGroupPathLess(a, b string, rank map[string]int) bool {
	sa := strings.Split(a, "/")
	sb := strings.Split(b, "/")
	prefixA, prefixB := "", ""
	for k := 0; k < len(sa) && k < len(sb); k++ {
		prefixA = joinGroupSegment(prefixA, sa[k])
		prefixB = joinGroupSegment(prefixB, sb[k])
		if sa[k] == sb[k] {
			continue
		}
		ra, okA := rank[prefixA]
		rb, okB := rank[prefixB]
		switch {
		case okA && okB:
			return ra < rb
		case okA != okB:
			return okA
		default:
			return sa[k] < sb[k]
		}
	}
	return len(sa) < len(sb) // the shorter path is the ancestor
}

func joinGroupSegment(prefix, seg string) string {
	if prefix == "" {
		return seg
	}
	return prefix + "/" + seg
}

// normalizeRemoteGroupPath maps an empty remote group to the default group
// path so ungrouped remote sessions nest under "my-sessions" just like local
// ungrouped sessions.
func normalizeRemoteGroupPath(group string) string {
	g := strings.Trim(strings.TrimSpace(group), "/")
	if g == "" {
		return session.DefaultGroupPath
	}
	return g
}

// remoteSubGroupCount counts sessions belonging to a remote sub-group header
// (Path "remotes/<name>/<group>") or any of its descendant groups. Used by the
// header renderer to show a subtree count without threading a count field
// through session.Item.
func remoteSubGroupCount(sessions []session.RemoteSessionInfo, groupPath string) int {
	count := 0
	for i := range sessions {
		g := normalizeRemoteGroupPath(sessions[i].Group)
		if g == groupPath || strings.HasPrefix(g, groupPath+"/") {
			count++
		}
	}
	return count
}

// remoteStatusCounts aggregates running/waiting session counts for a remote
// group header, mirroring the local group-header status glyphs (#1864 parity).
// An empty groupPath aggregates the whole remote (the Level-0 host header).
func remoteStatusCounts(sessions []session.RemoteSessionInfo, groupPath string) (running, waiting int) {
	for i := range sessions {
		if groupPath != "" {
			g := normalizeRemoteGroupPath(sessions[i].Group)
			if g != groupPath && !strings.HasPrefix(g, groupPath+"/") {
				continue
			}
		}
		// #1945: archiving tears down the pane but does NOT reset Status, so an
		// archived remote session keeps whatever it was doing when it was
		// archived — commonly "running". Counting it here makes the header
		// disagree with its own rows: #1944 gives the archived row the stopped
		// glyph while this tally still calls it running. rowStatusGlyph applies
		// the same override for exactly this reason; the counts have to follow
		// the same rule or the number and the glyphs describe different sets.
		if sessions[i].Archived {
			continue
		}
		switch sessions[i].Status {
		case "running":
			running++
		case "waiting":
			waiting++
		}
	}
	return running, waiting
}

// remoteHeaderCount is what a remote header row shows: the sessions under it
// (the whole remote for the host header, the subtree for a group header) and
// how many of those are running or waiting.
type remoteHeaderCount struct {
	total, running, waiting int
}

// remoteHeaderCounts computes the counts of every header row one remote's
// rows can have, keyed by Item.Path, in one pass over the sessions: the host
// header ("remotes/<name>") and every group prefix a session's Group path
// implies. The numbers equal remoteSubGroupCount and remoteStatusCounts for
// the same slice; computing them once with the rows spares the renderer a
// rescan of every session for every visible header on every frame.
func remoteHeaderCounts(remoteName string, sessions []session.RemoteSessionInfo) map[string]remoteHeaderCount {
	root := "remotes/" + remoteName
	counts := make(map[string]remoteHeaderCount)
	add := func(path string, running, waiting bool) {
		c := counts[path]
		c.total++
		if running {
			c.running++
		}
		if waiting {
			c.waiting++
		}
		counts[path] = c
	}
	for i := range sessions {
		// Archived rows count as sessions but never as running or waiting,
		// matching remoteStatusCounts (#1945).
		running := !sessions[i].Archived && sessions[i].Status == "running"
		waiting := !sessions[i].Archived && sessions[i].Status == "waiting"
		add(root, running, waiting)
		prefix := ""
		for _, seg := range strings.Split(normalizeRemoteGroupPath(sessions[i].Group), "/") {
			prefix = joinGroupSegment(prefix, seg)
			add(root+"/"+prefix, running, waiting)
		}
	}
	return counts
}
