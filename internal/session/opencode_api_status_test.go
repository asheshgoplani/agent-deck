package session

import (
	"os"
	"path/filepath"
	"testing"
)

// openCodeAPIStatusInstance is a local OpenCode session whose launcher stub
// prints serviceURL from `opencode service status`, with service.json describing
// the same URL. Helpers only: the regression test drives updateStatus, which
// exists on the base, and must not call symbols this fix adds.
func openCodeAPIStatusInstance(t *testing.T, serviceURL, password string) *Instance {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "opencode")
	script := "#!/bin/sh\nif [ \"$1\" = service ] && [ \"$2\" = status ]; then echo call >> \"$0.calls\"; printf '%s\\n' '" + serviceURL + "'; exit 0; fi\necho 'opencode v2.0.20'\nexit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	isolateOpenCodeConfig(t, path)
	writeOpenCodeServiceRegistration(t, serviceURL, password)
	return &Instance{ID: "inst-api", Tool: "opencode", Command: path, OpenCodeSessionID: "ses_bound"}
}

func writeOpenCodeServiceRegistration(t *testing.T, serviceURL, password string) {
	t.Helper()
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	dir := filepath.Join(stateHome, "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := `{"url":"` + serviceURL + `","password":"` + password + `"}`
	if err := os.WriteFile(filepath.Join(dir, "service.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("write registration: %v", err)
	}
}

func setOpenCodeSSEStatusDisabled(t *testing.T, command string, disabled bool) {
	t.Helper()
	configPath, err := GetUserConfigPath()
	if err != nil {
		t.Fatalf("GetUserConfigPath: %v", err)
	}
	body := "[opencode]\ncommand = '" + command + "'\n"
	if disabled {
		body += "disable_sse_status = true\n"
	}
	if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	ClearUserConfigCache()
}
