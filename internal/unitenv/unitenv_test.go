package unitenv

import "testing"

// Neither unit format can carry a Unicode noncharacter: launchd's XML
// writes U+FFFE/U+FFFF as U+FFFD (another directory) and systemd refuses
// the assignment. Check refuses them like control characters.
func TestCheck_RefusesNoncharacters(t *testing.T) {
	for _, v := range []string{
		"/tmp/a￾b", "/tmp/a￿b", "/tmp/a﷐b", "/tmp/a﷯b",
		"/tmp/a\U0001FFFEb", "/tmp/a\U0010FFFFb",
	} {
		if err := Check(ConfigHomeEnv, v, "the update timer"); err == nil {
			t.Errorf("Check(%q) = nil; want it refused", v)
		}
	}
	for _, v := range []string{"/tmp/a﷏b", "/tmp/aﷰb", "/tmp/a�b", "/srv/ünï cødé/cfg"} {
		if err := Check(ConfigHomeEnv, v, "the update timer"); err != nil {
			t.Errorf("Check(%q) = %v; want it accepted", v, err)
		}
	}
}

// Normalize trims surrounding blanks (as agentpaths does), but a value
// whose raw form holds a control character must not be trimmed into one
// Check accepts: it is refused, not silently carried as another value.
func TestNormalize_DoesNotTrimAnUncarriableValue(t *testing.T) {
	if got := Normalize("  /srv/cfg  "); got != "/srv/cfg" {
		t.Fatalf("Normalize(blanks) = %q; want /srv/cfg", got)
	}
	if got := Normalize("relative"); got != "" {
		t.Fatalf("Normalize(relative) = %q; want \"\"", got)
	}
	for _, raw := range []string{"/srv/cfg\n", "\r/srv/cfg", "/srv/cfg\x1f", "/srv/cfg\v"} {
		if err := Check(ConfigHomeEnv, Normalize(raw), "the update timer"); err == nil {
			t.Errorf("Check(Normalize(%q)) = nil; want it refused", raw)
		}
		t.Setenv(ConfigHomeEnv, raw)
		if _, err := CarriedConfigHome("the notify daemon"); err == nil {
			t.Errorf("CarriedConfigHome with %q = nil error; want it refused", raw)
		}
	}
}
