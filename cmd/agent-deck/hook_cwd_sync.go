package main

import (
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// applyClaudeCwdSync propagates Claude Code's `/cd` working-directory change
// (v2.1.169+) into the persisted project_path for instanceID. Silent no-op on
// any failure — the hook must not fail the Claude turn.
func applyClaudeCwdSync(instanceID, newCwd string) {
	if instanceID == "" || newCwd == "" {
		return
	}

	for _, profile := range hookSyncProfiles() {
		storage, err := session.OpenStorage(profile, session.ExistingProfileOnly)
		if err != nil {
			continue
		}
		found, _ := storage.SyncInstanceCwd(instanceID, newCwd)
		_ = storage.Close()
		if found {
			return
		}
	}
}
