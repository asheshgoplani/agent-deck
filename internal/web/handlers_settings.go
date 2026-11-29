package web

import (
	"net/http"
	"os"
	"runtime/debug"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.authorizeRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized")
		return
	}

	// The link-open allowlist (issue #1682) is always serialized as an array,
	// never null, so the client's `Array.isArray` hydration guard cannot be
	// tripped by an unconfigured server.
	trustedDomains := s.cfg.TrustedDomains
	if trustedDomains == nil {
		trustedDomains = []string{}
	}

	fileLinkRoots := s.cfg.FileLinkRoots
	if fileLinkRoots == nil {
		fileLinkRoots = []string{}
	}
	fileLinkHost, _ := os.Hostname()

	// Tool-visibility filter (issue #1259) is read from the process registry at
	// request time, so it reflects the current config (re-probed only when config
	// changes — see currentRegistry). It is a display filter only.
	writeJSON(w, http.StatusOK, SettingsResponse{
		Profile:            s.cfg.Profile,
		ReadOnly:           s.cfg.ReadOnly,
		WebMutations:       s.cfg.WebMutations,
		Version:            buildVersion(),
		ToolFilter:         session.ToolFilterActive(),
		VisibleTools:       session.VisibleToolNames(),
		ToolFilterFallback: session.ToolFilterFallbackActive(),
		HiddenTools:        session.ConfiguredHiddenToolNames(),
		PickerTools:        session.PickerToolNames(),
		TrustedDomains:     trustedDomains,
		ConfirmLinkOpen:    s.cfg.confirmLinkOpen(),
		FileLinkRoots:      fileLinkRoots,
		FileLinkHost:       strings.ToLower(fileLinkHost),
		PhoneView:          s.cfg.PhoneView,
		ModelCatalog:       modelCatalogForPicker(session.PickerToolNames()),
	})
}

// modelCatalogForPicker builds the web dialog's model and effort lists from
// the session catalog, the same source the TUI dialog and `launch
// -capabilities` read, so the three surfaces never disagree (#2388).
func modelCatalogForPicker(tools []string) map[string]ToolModelCatalog {
	catalog := map[string]ToolModelCatalog{}
	for _, tool := range tools {
		models := session.KnownModelIDsForTool(tool)
		efforts := session.LaunchReasoningEffortsForTool(tool)
		if len(models) == 0 && len(efforts) == 0 {
			continue
		}
		if models == nil {
			models = []string{}
		}
		if efforts == nil {
			efforts = []string{}
		}
		catalog[tool] = ToolModelCatalog{
			Models:           models,
			ReasoningEfforts: efforts,
			ModelEfforts:     session.LaunchModelEffortsForTool(tool),
		}
	}
	return catalog
}

func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !s.authorizeRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, ErrCodeUnauthorized, "unauthorized")
		return
	}
	profiles, err := session.ListProfiles()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, err.Error())
		return
	}
	// Ensure current profile appears in list even if its directory lacks state.db.
	current := s.cfg.Profile
	found := false
	for _, p := range profiles {
		if p == current {
			found = true
			break
		}
	}
	if !found {
		profiles = append([]string{current}, profiles...)
	}
	writeJSON(w, http.StatusOK, ProfilesResponse{
		Current:  current,
		Profiles: profiles,
	})
}

// buildVersion returns the binary version from embedded build info.
// Falls back to "dev" when build info is unavailable (e.g. during tests).
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	return info.Main.Version
}
