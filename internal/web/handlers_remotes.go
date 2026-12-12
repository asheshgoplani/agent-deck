package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/provider"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// RemoteFleetLoader is a server-owned source of remote fleet snapshots.
// Start may perform background I/O; Snapshot must only read memory.
type RemoteFleetLoader interface {
	Start(context.Context)
	Snapshot() session.RemoteFleetSnapshot
}

func (s *Server) handleRemotes(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if s.remoteFleet == nil {
		writeAPIError(w, http.StatusServiceUnavailable, ErrCodeNotImplemented, "remote fleet is unavailable")
		return
	}
	view := labelRemoteFleet(s.remoteFleet.Snapshot(), loadRemoteLabels())
	if s.remoteVersionLoader != nil {
		addRemoteVersions(&view, s.remoteVersionLoader(), buildVersion())
	}
	writeJSON(w, http.StatusOK, view)
}

// remoteLabels is what the config says about one remote beyond the fleet
// snapshot: its kind ("sandbox (provider docker)") and, for a sandbox, its
// owner. Both are empty for a plain remote.
type remoteLabels struct {
	Kind  string
	Owner string
}

// remoteFleetRemoteView is one fleet remote plus its kind label
// ("sandbox (provider docker)") and its owner; both omitted for a plain
// remote.
type remoteFleetRemoteView struct {
	session.RemoteFleetRemote
	Kind  string `json:"kind,omitempty"`
	Owner string `json:"owner,omitempty"`
	// Version is the agent-deck version the remote last reported, from
	// the cache the TUI's remote poll keeps (session.LoadRemoteVersions;
	// "" unknown). VersionCheckedAt is when it was read. Outdated is true
	// when that version is older than this server's release.
	Version          string     `json:"version"`
	VersionCheckedAt *time.Time `json:"versionCheckedAt,omitempty"`
	Outdated         bool       `json:"outdated"`
}

// addRemoteVersions fills each remote's cached version fields. It reads
// only the cache: no SSH from a request handler.
func addRemoteVersions(view *remoteFleetView, versions map[string]session.RemoteVersionState, server string) {
	for i := range view.Remotes {
		state, ok := versions[view.Remotes[i].Name]
		if !ok || !state.Found {
			continue
		}
		view.Remotes[i].Version = strings.TrimPrefix(strings.TrimSpace(state.Version), "v")
		if !state.CheckedAt.IsZero() {
			at := state.CheckedAt.UTC()
			view.Remotes[i].VersionCheckedAt = &at
		}
		view.Remotes[i].Outdated = state.Outdated(server)
	}
}

// remoteFleetView is the /api/remotes body: the fleet snapshot with each
// remote's kind label and owner.
type remoteFleetView struct {
	ObservedAt time.Time                 `json:"observedAt"`
	Remotes    []remoteFleetRemoteView   `json:"remotes"`
	Counts     session.RemoteFleetCounts `json:"counts"`
}

func labelRemoteFleet(snap session.RemoteFleetSnapshot, labels map[string]remoteLabels) remoteFleetView {
	view := remoteFleetView{ObservedAt: snap.ObservedAt, Counts: snap.Counts, Remotes: make([]remoteFleetRemoteView, 0, len(snap.Remotes))}
	for _, r := range snap.Remotes {
		r.Sessions = remoteSessionsForDisplay(r.Name, r.Sessions)
		view.Remotes = append(view.Remotes, remoteFleetRemoteView{RemoteFleetRemote: r, Kind: labels[r.Name].Kind, Owner: labels[r.Name].Owner})
	}
	return view
}

// Keep each group's slots in the flat web list. Only reorder the response
// copy, using the same display order and status hold as the terminal tree.
func remoteSessionsForDisplay(host string, rows []session.RemoteSessionInfo) []session.RemoteSessionInfo {
	if session.CurrentGroupSortMode() == session.GroupSortCreation || len(rows) < 2 {
		return rows
	}
	groups := make(map[string][]int)
	for i := range rows {
		group := strings.Trim(strings.TrimSpace(rows[i].Group), "/")
		if group == "" {
			group = session.DefaultGroupPath
		}
		groups[group] = append(groups[group], i)
	}
	out := slices.Clone(rows)
	for group, indices := range groups {
		if len(indices) < 2 {
			continue
		}
		byID := make(map[string]int, len(indices))
		for _, idx := range indices {
			byID[rows[idx].ID] = idx
		}
		if len(byID) != len(indices) {
			continue // Ambiguous IDs, preserve the fetched rows.
		}
		for i, id := range session.RemoteDisplayOrder(host, group, rows, indices) {
			out[indices[i]] = rows[byID[id]]
		}
	}
	return out
}

// remoteLabelsFromConfig maps each sandbox remote to its
// provider.DisplayKind and owner; plain remotes are absent.
func remoteLabelsFromConfig(cfg *session.UserConfig) map[string]remoteLabels {
	labels := map[string]remoteLabels{}
	if cfg == nil {
		return labels
	}
	for name, rc := range cfg.Remotes {
		if kind := provider.DisplayKind(rc); kind != "" {
			labels[name] = remoteLabels{Kind: kind, Owner: session.PrintableOwner(rc.Owner)}
		}
	}
	return labels
}

// loadRemoteLabels reads the remote labels from the user config (cached by
// session.LoadUserConfig); a test substitutes it.
var loadRemoteLabels = func() map[string]remoteLabels {
	cfg, err := session.LoadUserConfig()
	if err != nil {
		return map[string]remoteLabels{}
	}
	return remoteLabelsFromConfig(cfg)
}
