package web

import (
	"net/http"
	"sort"
	"strings"

	agentdeck "github.com/asheshgoplani/agent-deck"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// whatsNewMaxEntries caps how many releases one /api/whats-new answer
// lists, and whatsNewMaxItems how many lines each release shows.
const (
	whatsNewMaxEntries = 5
	whatsNewMaxItems   = 5
)

// WhatsNewEntry is one release in GET /api/whats-new: its plain,
// user-facing lines (the changelog's Highlights, markdown stripped).
type WhatsNewEntry struct {
	Version string   `json:"version"`
	Date    string   `json:"date"`
	Items   []string `json:"items"`
}

// WhatsNewResponse is returned by GET /api/whats-new.
type WhatsNewResponse struct {
	Version string          `json:"version"`
	Entries []WhatsNewEntry `json:"entries"`
}

// handleWhatsNew answers GET /api/whats-new[?since=<version>] from the
// CHANGELOG.md embedded in the binary (no network). Without since it lists
// the running version's release; with since every release in
// (since, running], newest first, at most whatsNewMaxEntries. A running
// version the changelog does not know (a dev build) gives no entries, and a
// since that is not a version is ignored.
func (s *Server) handleWhatsNew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.authorizeRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized")
		return
	}
	version := buildVersion()
	changelog := agentdeck.Changelog
	if s.changelog != nil {
		changelog = s.changelog()
	}
	since := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("since")), "v")
	if !isComparableVersion(since) {
		since = ""
	}
	writeJSON(w, http.StatusOK, WhatsNewResponse{Version: version, Entries: whatsNewEntries(changelog, version, since)})
}

func whatsNewEntries(changelog, version, since string) []WhatsNewEntry {
	out := []WhatsNewEntry{}
	if !isComparableVersion(version) {
		return out
	}
	var picked []update.ChangelogEntry
	known := false
	for _, e := range update.ParseChangelog(changelog) {
		ev := strings.TrimPrefix(e.Version, "v")
		if !isComparableVersion(ev) {
			continue // "Unreleased"
		}
		cmp := update.CompareVersions(ev, version)
		if cmp == 0 {
			known = true
		}
		switch {
		case since == "" && cmp == 0:
			picked = append(picked, e)
		case since != "" && cmp <= 0 && update.CompareVersions(ev, since) > 0:
			picked = append(picked, e)
		}
	}
	if !known {
		return out
	}
	sort.SliceStable(picked, func(i, j int) bool {
		return update.CompareVersions(picked[i].Version, picked[j].Version) > 0
	})
	for _, e := range picked {
		if len(out) == whatsNewMaxEntries {
			break
		}
		items := update.ChangelogPlainItems(e, whatsNewMaxItems)
		if items == nil {
			items = []string{}
		}
		out = append(out, WhatsNewEntry{Version: strings.TrimPrefix(e.Version, "v"), Date: e.Date, Items: items})
	}
	return out
}
