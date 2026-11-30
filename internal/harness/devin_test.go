package harness

import (
	"reflect"
	"testing"
)

func TestDevinMetadata(t *testing.T) {
	var found []Entry
	for _, entry := range All(nil) {
		if entry.Name == "devin" {
			found = append(found, entry)
		}
	}
	if len(found) != 1 {
		t.Fatalf("Devin entries = %d, want exactly one", len(found))
	}
	entry := found[0]
	if entry.DisplayName != "Devin CLI" || entry.Binary != "devin" {
		t.Errorf("identity = %+v", entry)
	}
	if !reflect.DeepEqual(entry.VersionArgs, []string{"--version"}) {
		t.Errorf("VersionArgs = %v", entry.VersionArgs)
	}
	if entry.InstallCommand != "curl -fsSL https://cli.devin.ai/install.sh | bash" {
		t.Errorf("InstallCommand = %q", entry.InstallCommand)
	}
	if entry.LoginCommand != "devin auth login" {
		t.Errorf("LoginCommand = %q", entry.LoginCommand)
	}
	// `devin auth status` exists, but its exit code when signed out is
	// unverified, so the table makes no sign-in status claim yet.
	if entry.StatusArgs != nil {
		t.Errorf("StatusArgs = %v, want no sign-in status claim", entry.StatusArgs)
	}
	if entry.DocsURL != "https://docs.devin.ai" {
		t.Errorf("DocsURL = %q", entry.DocsURL)
	}
	if entry.Images {
		t.Error("Images = true, want unverified image capability disabled")
	}
}
