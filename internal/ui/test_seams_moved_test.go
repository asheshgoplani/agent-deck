package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Moved from internal/ui/embedded_sidebar.go.
func (h *Home) sidebarItemRenderHeightAtWidth(item session.Item, width int) int {
	return h.sidebarItemRenderHeightAtWidthLines(item, width, h.sidebarRowLines())
}

// Moved from internal/ui/embedded_sidebar.go.
func (h *Home) sidebarItemsHeight(items []session.Item, start, end, width int) int {
	return h.sidebarItemsHeightWithLines(items, start, end, width, h.sidebarRowLines())
}

// Moved from internal/ui/forkdialog.go.
//
// currentFocusName returns the lowercase name of the current focus target.
func (d *ForkDialog) currentFocusName() string {
	switch d.currentFocus() {
	case forkFocusName:
		return "name"
	case forkFocusGroup:
		return "group"
	case forkFocusConductor:
		return "conductor"
	case forkFocusBranch:
		return "branch"
	case forkFocusCarryState:
		return "carryState"
	case forkFocusGitignored:
		return "gitignored"
	case forkFocusOptions:
		return "options"
	}
	return ""
}

// Moved from internal/ui/home_conductor_delivery.go.
//
// deliverToConductorPaneTuned is deliverToConductorPaneAttributed without
// pre-send provenance: a paste marker in the composer counts as foreign —
// never nudged, never read as submitted. Kept for callers with no guard
// capture to attribute against.
func deliverToConductorPaneTuned(p conductorPane, msg string, maxChecks int, checkDelay time.Duration) error {
	return deliverToConductorPaneAttributed(p, msg, false, maxChecks, checkDelay)
}

// Moved from internal/ui/home_keys_main.go.
//
// overlayJumpHint paints the hint in the row gutter.
func (h *Home) overlayJumpHint(line string, hint string, buffer string) string {
	return h.overlayJumpHintAtWidth(line, hint, buffer, h.width)
}

// Moved from internal/ui/home_persist.go.
//
// loadSessions loads sessions from storage and initializes the pool
func (h *Home) loadSessions() tea.Msg {
	return h.sessionLoadCmd(nil, true)()
}

// Moved from internal/ui/home_view_list.go.
func (h *Home) renderRemoteGroupItem(b *strings.Builder, item session.Item, selected bool, listWidth int) {
	h.renderRemoteGroupItemSuffix(b, item, selected, listWidth, "")
}

// Moved from internal/ui/home_view_list.go.
//
// renderRemoteSessionItem renders a single remote session row
func (h *Home) renderRemoteSessionItem(b *strings.Builder, item session.Item, selected bool) {
	h.renderRemoteSessionItemAtWidth(b, item, selected, embeddedCardMinWidth-1)
}

// Moved from internal/ui/pills.go.
func renderToolPills(presets []string, cursor int) string {
	return renderLabelPills(toolPillLabels(presets), cursor)
}

// Moved from internal/ui/remote_tree.go.
//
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

// Moved from internal/ui/remote_tree.go.
//
// buildRemoteFlatItemsOrdered is buildRemoteFlatItems with the manual
// row-order overlay (#1875) applied. order holds THIS remote's group path ->
// session IDs (i.e. remoteOrder.forRemote(remoteName)) and may be nil, in
// which case each bucket keeps the order the remote listed.
func buildRemoteFlatItemsOrdered(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string) []session.Item {
	return buildRemoteFlatItemsWithGroups(remoteName, sessions, collapsed, order, nil)
}

// Moved from internal/ui/remote_tree.go.
//
// buildRemoteFlatItemsWithGroups is buildRemoteFlatItemsWithEmptyGroups with
// empty groups left out: only groups that currently hold a session get a
// header row. Filtered views (status, time, archived) use this form so a
// filter never surfaces an empty folder as if it matched.
func buildRemoteFlatItemsWithGroups(remoteName string, sessions []session.RemoteSessionInfo, collapsed map[string]bool, order map[string][]string, groupPaths []string) []session.Item {
	return buildRemoteFlatItemsWithEmptyGroups(remoteName, sessions, collapsed, order, groupPaths, false)
}

// Moved from internal/ui/remote_tree.go.
//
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

// Moved from internal/ui/remote_version.go.
//
// remoteStatsPreviewLines renders the stats block below the version line:
// sessions by status and running harnesses (both derived from the sessions
// this poll already fetched — no extra round trip), then the remote host's
// own load/memory/disk and the last poll's latency, or one line saying the
// stats are unknown when the remote never answered (or cannot: an older
// agent-deck without `system stats`).
func remoteStatsPreviewLines(sessions []session.RemoteSessionInfo, result remoteHostStatsResult, hasResult bool, state session.RemoteVersionState, controller string) []string {
	lines := []string{remoteSessionStatusLine(sessions), remoteHarnessLine(sessions)}
	if !hasResult || !result.Stats.Ok {
		return append(lines, remoteStatsUnknownLine(state, controller))
	}
	lines = append(lines, remoteHostLoadLine(result.Stats, state, controller))
	lines = append(lines, fmt.Sprintf("Last poll %s · %s", formatPollLatency(result.Latency), remoteStatsPolledLabel(result.FetchedAt)))
	return lines
}

// Moved from internal/ui/remote_version.go.
//
// remoteHostLoadLine renders the remote host's CPU/memory/disk the same
// shape as the controller's own header for this Mac, e.g.
// "28% · 38.2G/48.0G · 715G/926G". A stat the remote could not collect
// (wrong platform, missing /proc) is simply left out.
func remoteHostLoadLine(stats session.RemoteHostStats, state session.RemoteVersionState, controller string) string {
	return remoteHostLoadLineFiltered(stats, []string{session.PreviewFieldLoad, session.PreviewFieldMemory, session.PreviewFieldDisk}, state, controller)
}

// Moved from internal/ui/storage_watcher.go.
func (sw *StorageWatcher) beginLoad() (storageLoadTicket, error) {
	return sw.probeLoad(sw.issueLoad())
}

// Moved from internal/ui/hotkeys.go.
//
// Enabled reports whether any trigger is configured.
func (t ScrollbackTrigger) Enabled() bool {
	return t.KeyByte != 0 || t.OnPageUp
}

// Moved from internal/ui/styles.go.
//
// ToolColor returns the brand color for a given tool
// Claude=orange (Anthropic), Gemini=purple (Google AI), Codex=cyan, Pi=accent, Aider=red
//
// The tool registry is the source of truth: built-ins carry a palette slot
// name that is resolved against the active theme here, and custom tools may
// set color = "<lipgloss value>" in config. The switch below is the fallback
// for names the registry does not know (issue #2136).
func ToolColor(tool string) lipgloss.Color {
	tool = session.CanonicalToolName(tool)
	if c, ok := paletteColor(session.ToolColorFor(tool)); ok {
		return c
	}
	switch tool {
	case "claude":
		return ColorOrange // Anthropic's orange
	case "gemini":
		return ColorPurple // Google AI purple
	case "codex":
		return ColorCyan // Light blue for OpenAI
	case "copilot":
		return ColorAccent // Blue for GitHub Copilot
	case "crush":
		return ColorPurple // Pink/magenta for Charm Crush
	case "muse":
		return ColorGreen // Green for Muse Code
	case "cursor":
		return ColorAccent // Blue for Cursor
	case "hermes":
		return ColorYellow // Gold for Hermes Agent
	case "deepseek":
		return ColorCyan // DeepSeek Harness
	case "devin":
		return ColorPurple // Devin CLI
	case "pi":
		return ColorAccent
	case "omp":
		return ColorAccent
	case "aider":
		return ColorRed // Red for Aider
	default:
		return ColorTextDim // Default gray
	}
}

// Moved from internal/ui/cost_dashboard.go.
//
// Moved from internal/ui/cost_dashboard.go.
func newCostDashboard(store *costs.Store, width, height int) costDashboard {
	return newCostDashboardPriced(store, nil, width, height)
}

// Moved from internal/ui/storage_watcher.go.
//
// Moved from internal/ui/storage_watcher.go.
func (sw *StorageWatcher) acknowledge(ticket storageLoadTicket, snapshot *statedb.RegistrySnapshotResult, success bool) {
	sw.acknowledgeWithSignal(ticket, snapshot, success, true)
}

// Moved from internal/ui/styles.go.
//
// Moved from internal/ui/styles.go.
//
// GetCurrentTheme returns the active theme
func GetCurrentTheme() Theme {
	return currentTheme
}
