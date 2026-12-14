package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

func TestDoctorSharedAccountCLI(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "shared")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := []byte("[profiles.first.claude]\nconfig_dir='~/shared'\n[profiles.second.claude]\nconfig_dir='$HOME/shared'\n")
	path := filepath.Join(configDir, "config.toml")
	if err := os.WriteFile(path, config, 0600); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, home)
	stdout, stderr, code := runAgentDeck(t, home, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor exit %d: %s %s", code, stdout, stderr)
	}
	var report struct {
		AccountSlots []struct {
			Name       string   `json:"name"`
			State      string   `json:"state"`
			SharedWith []string `json:"shared_with"`
		} `json:"account_slots"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("doctor JSON: %v: %s", err, stdout)
	}
	if len(report.AccountSlots) != 2 {
		t.Fatalf("expected two diagnosed slots: %s", stdout)
	}
	for _, slot := range report.AccountSlots {
		if slot.State != "warning" || len(slot.SharedWith) != 1 {
			t.Fatalf("missing duplicate warning: %s", stdout)
		}
	}
	stdout, stderr, code = runAgentDeck(t, home, "doctor")
	if code != 0 || !strings.Contains(stdout, "WARNING") || !strings.Contains(stdout, `"first"`) || !strings.Contains(stdout, `"second"`) {
		t.Fatalf("human warning absent: exit %d: %s %s", code, stdout, stderr)
	}
	after := snapshotTree(t, home)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("doctor changed HOME: before=%v after=%v", before, after)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(config) {
		t.Fatalf("doctor changed config: %v", err)
	}
}

func TestDoctorHelpAndArguments(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"help", []string{"doctor", "--help"}, 0},
		{"short_help", []string{"doctor", "-h"}, 0},
		{"positional", []string{"doctor", "unexpected"}, 2},
		{"unknown_flag", []string{"doctor", "--unexpected"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			before := snapshotTree(t, home)
			stdout, stderr, code := runAgentDeck(t, home, tc.args...)
			if code != tc.code {
				t.Fatalf("exit %d expected %d: %s %s", code, tc.code, stdout, stderr)
			}
			if tc.code == 0 && !strings.Contains(stdout+stderr, "named Claude") {
				t.Fatalf("help missing diagnostic scope: %s %s", stdout, stderr)
			}
			if after := snapshotTree(t, home); !reflect.DeepEqual(before, after) {
				t.Fatalf("command changed HOME")
			}
		})
	}
}

func TestDoctorQuotesSlotControls(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".agent-deck")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := `[profiles."bad\u001b\u0007\u000a".claude]
config_dir = '~/missing'
[profiles.other.claude]
config_dir = '~/missing'
`
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runAgentDeck(t, home, "doctor")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, stdout, stderr)
	}
	if strings.ContainsAny(stdout, "\x1b\a") || !strings.Contains(stdout, `"bad\x1b\a\n"`) {
		t.Fatalf("unsafe or unquoted diagnostic: %q", stdout)
	}
	if !strings.Contains(stdout, "WARNING") || !strings.Contains(stdout, "path: unknown") {
		t.Fatalf("missing duplicate/unknown distinction: %s", stdout)
	}
}

func TestDoctorRemoteNeverRunsLocally(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".agent-deck")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := "[remotes.example]\nhost='unused.invalid'\n[profiles.local.claude]\nconfig_dir='~/local'\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(home, "bin")
	if err := os.Mkdir(shim, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(home, "ssh-called")
	if err := os.WriteFile(filepath.Join(shim, "ssh"), []byte("#!/bin/sh\nprintf called > \"$DOCTOR_SSH_SENTINEL\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCTOR_SSH_SENTINEL", sentinel)
	before := snapshotTree(t, home)
	stdout, stderr, code := runAgentDeck(t, home, "remote", "example", "doctor", "--json")
	out := strings.ToLower(stdout + stderr)
	if code != 2 || !strings.Contains(out, `unsupported remote command "doctor --json"`) {
		t.Fatalf("configured remote must explicitly reject doctor: exit %d: %s", code, out)
	}
	if strings.Contains(out, "account_slots") || strings.Contains(out, "named claude account directories") {
		t.Fatalf("remote ran doctor locally: %s", out)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("unsupported doctor called SSH: %v", err)
	}
	if after := snapshotTree(t, home); !reflect.DeepEqual(before, after) {
		t.Fatalf("remote rejection changed HOME")
	}
}

// #2334: doctor says nothing about Indic zero-width marks by default, and
// prints an INFO note (never a warning) for users who opted in.
func TestDoctorIndicZeroWidthMarksOnlyWhenOptedIn(t *testing.T) {
	home := t.TempDir()
	stdout, stderr, code := runAgentDeck(t, home, "doctor")
	if code != 0 || strings.Contains(stdout, "indic_zero_width_marks") {
		t.Fatalf("default doctor mentions the opt-in: exit %d: %s %s", code, stdout, stderr)
	}
	stdout, _, _ = runAgentDeck(t, home, "doctor", "--json")
	if strings.Contains(stdout, "tmux_indic_zero_width_marks") {
		t.Fatalf("default doctor JSON carries the opt-in: %s", stdout)
	}

	configDir := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte("[tmux]\nindic_zero_width_marks = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code = runAgentDeck(t, home, "doctor")
	if code != 0 || !strings.Contains(stdout, "tmux indic_zero_width_marks INFO: on") {
		t.Fatalf("opted-in doctor lacks the INFO note: exit %d: %s %s", code, stdout, stderr)
	}
	stdout, _, _ = runAgentDeck(t, home, "doctor", "--json")
	var report struct {
		Indic *struct {
			Applied bool   `json:"applied"`
			Detail  string `json:"detail"`
		} `json:"tmux_indic_zero_width_marks"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil || report.Indic == nil || report.Indic.Detail == "" {
		t.Fatalf("opted-in doctor JSON: %v: %s", err, stdout)
	}
}

func TestDoctorConfigSections(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".agent-deck")
	seedStoreCLI(t, root, "ch_support_test", 0)
	db, err := statedb.Open(seedStoreCLI(t, root, "personal", 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveGroups([]*statedb.GroupRow{{Path: "Work/Core-Team", Name: "Core Team"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().Exec("UPDATE instances SET group_path = 'lab/tools'"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ops-personal", "ops-default"} {
		dir := filepath.Join(root, "conductor", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		writeModeFixture(t, filepath.Join(dir, "meta.json"), `{"name":"`+name+`","profile":"personal"}`, 0600)
	}
	writeModeFixture(t, filepath.Join(root, "config.toml"), `
[conductors.ops.claude]
env_file = "~/private-env-path"
[conductors.ops-personal.claude]
[groups.old.claude]
env = { SAMPLE = "private-value" }
[groups."Work/Core-Team".claude]
[groups."Work/Core Team"]
default_path = "~/projects"
[groups.lab.claude]
[groups."lab/tools".claude]
[groups."new/child"]
create = true
`, 0600)

	want := []string{
		"config: [conductors.ops] names no conductor (have: ops-default, ops-personal)",
		"config: [groups.old] names no group",
	}
	for _, args := range [][]string{{"doctor"}, {"doctor", "--json"}} {
		stdout, stderr, code := runAgentDeck(t, home, args...)
		if code != 0 || strings.Contains(stdout+stderr, "private-") {
			t.Fatalf("%v exit %d or exposed config values", args, code)
		}
		var got []string
		if len(args) == 1 {
			for line := range strings.SplitSeq(stdout, "\n") {
				if strings.HasPrefix(line, "WARNING config:") {
					got = append(got, strings.TrimPrefix(line, "WARNING "))
				}
			}
		} else {
			var report struct {
				Warnings []struct{ State, Message string } `json:"config_warnings"`
			}
			if err := json.Unmarshal([]byte(stdout), &report); err != nil {
				t.Fatal(err)
			}
			for _, warning := range report.Warnings {
				if warning.State != "warning" {
					t.Errorf("unexpected state %q", warning.State)
				}
				got = append(got, warning.Message)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%v config warnings = %q, want %q", args, got, want)
		}
	}
}

func TestDoctorConfigLegacyGroups(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".agent-deck")
	dir := filepath.Join(root, "profiles", "archive")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeModeFixture(t, filepath.Join(dir, "sessions.json"), `{"groups":[{"path":"Work"}],"instances":[{"group_path":"lab/tools"}]}`, 0600)
	writeModeFixture(t, filepath.Join(root, "config.toml"), `
[groups.Work]
[groups.lab.claude]
[groups."bad\u001b\n".claude]
`, 0600)
	before := snapshotTree(t, home)
	stdout, stderr, code := runAgentDeck(t, home, "doctor")
	if code != 0 || strings.Contains(stdout+stderr, "\x1b") || strings.Count(stdout, "WARNING config:") != 1 ||
		!strings.Contains(stdout, `WARNING config: [groups."bad\x1b\n"] names no group`) {
		t.Fatalf("exit %d, expected one escaped group warning: %q %q", code, stdout, stderr)
	}
	if !reflect.DeepEqual(before, snapshotTree(t, home)) {
		t.Fatal("doctor modified legacy profile")
	}

	writeModeFixture(t, filepath.Join(dir, "state.db"), "unreadable database", 0600)
	stdout, stderr, code = runAgentDeck(t, home, "doctor")
	if code != 0 || strings.Contains(stdout, "names no group") {
		t.Fatalf("cannot rule out a match in an unreadable store: exit %d: %s %s", code, stdout, stderr)
	}
}

func doctorMessages(t *testing.T, home string) []string {
	t.Helper()
	stdout, stderr, code := runAgentDeck(t, home, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor exit %d: %s", code, stderr)
	}
	var report struct {
		Warnings []struct{ Message string } `json:"config_warnings"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range report.Warnings {
		got = append(got, w.Message)
	}
	return got
}

func TestDoctorStoreReadOnly(t *testing.T) {
	for _, profile := range []string{"ch_support_test", "archive"} {
		t.Run(profile, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, ".agent-deck")
			seedStoreCLI(t, root, profile, 1)
			writeModeFixture(t, filepath.Join(root, "config.toml"), "[groups.unknown.claude]\n", 0600)
			before := snapshotTree(t, root)
			if got := doctorMessages(t, home); !reflect.DeepEqual(got, []string{"config: [groups.unknown] names no group"}) {
				t.Errorf("warnings = %q", got)
			}
			if !reflect.DeepEqual(before, snapshotTree(t, root)) {
				t.Error("doctor changed profile data or created sidecars")
			}
		})
	}
}

func TestDoctorLiveStoreUnknown(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".agent-deck")
	path := seedStoreCLI(t, root, "ch_support_test", 1)
	writer, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.SaveGroups([]*statedb.GroupRow{{Path: "live/child", Name: "child"}}); err != nil {
		t.Fatal(err)
	}
	tx, err := writer.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE groups SET path = 'pending'"); err != nil {
		t.Fatal(err)
	}
	wal, shm := fileSignature(t, path+"-wal"), fileSignature(t, path+"-shm")
	writeModeFixture(t, filepath.Join(root, "config.toml"), "[groups.live.claude]\n[groups.pending.claude]\n", 0600)
	if got := doctorMessages(t, home); !reflect.DeepEqual(got, []string{"config: group check incomplete (busy or unreadable profile store)"}) {
		t.Errorf("live inventory should be unknown, got %q", got)
	}
	if wal != fileSignature(t, path+"-wal") || shm != fileSignature(t, path+"-shm") {
		t.Error("doctor changed live sidecars")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorGroupDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		profile      bool
		want         []string
	}{
		{"empty profile", "[groups.my-sessions.claude]", true, nil},
		{"empty declaration without a profile", `[groups."///"]
create = true
[groups.my-sessions.claude]`, false, []string{`config: [groups."///"] names no group`, "config: [groups.my-sessions] names no group"}},
		{"exact overrides", `[groups."/Lab Team//Core/"]
create = true
[groups."/Lab Team//Core/".claude]
model = "x"
[groups."Lab-Team/Core".claude]
[groups."Lab Team"]
default_path = "~/projects"
context_level = "primer"
[groups."Other Team"]
create = true`, true, []string{`config: [groups."/Lab Team//Core/"] names no group`, `config: [groups."Lab Team"] names no group`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, ".agent-deck")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.profile {
				seedStoreCLI(t, root, "default", 0)
			}
			writeModeFixture(t, filepath.Join(root, "config.toml"), tc.config, 0600)
			if got := doctorMessages(t, home); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("warnings = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDoctorGroupStoreLayouts(t *testing.T) {
	for _, layout := range []string{"pre-profile", "empty database", "empty archive", "both roots"} {
		t.Run(layout, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, ".agent-deck")
			dir := root
			switch layout {
			case "empty database":
				dir = filepath.Dir(seedStoreCLI(t, root, "ch_support_test", 0))
			case "empty archive":
				dir = filepath.Dir(seedStoreCLI(t, root, "archive", 0))
			case "both roots":
				seedStoreCLI(t, root, "active", 1)
				dir = filepath.Join(home, ".local", "share", "agent-deck", "profiles", "archive")
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			writeModeFixture(t, filepath.Join(dir, "sessions.json"), `{"groups":[{"path":"Work"}],"instances":[{"group_path":"lab/tools"}]}`, 0600)
			writeModeFixture(t, filepath.Join(root, "config.toml"), "[groups.Work.claude]\n[groups.lab.claude]\n[groups.stale.claude]\n", 0600)
			before := snapshotTree(t, home)
			if got := doctorMessages(t, home); !reflect.DeepEqual(got, []string{"config: [groups.stale] names no group"}) {
				t.Errorf("warnings = %q, want only stale", got)
			}
			if !reflect.DeepEqual(before, snapshotTree(t, home)) {
				t.Error("doctor changed legacy or split stores")
			}
		})
	}
}

func TestDoctorLinkedConductor(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".agent-deck")
	base, target := filepath.Join(root, "conductor"), filepath.Join(home, "linked")
	for _, dir := range []string{base, target} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeModeFixture(t, filepath.Join(target, "meta.json"), `{"name":"Ops.Team","profile":"archive"}`, 0600)
	if err := os.Symlink(target, filepath.Join(base, "Ops.Team")); err != nil {
		t.Fatal(err)
	}
	writeModeFixture(t, filepath.Join(root, "config.toml"), "[conductors.'Ops.Team'.claude]\n[conductors.ops.claude]\n", 0600)
	if got := doctorMessages(t, home); !reflect.DeepEqual(got, []string{`config: [conductors.ops] names no conductor (have: "Ops.Team")`}) {
		t.Errorf("linked conductor warnings = %q", got)
	}
}

func TestDoctorBoundedConductorSuggestions(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".agent-deck")
	for _, name := range []string{"a", "b", "c", "d", "e", "ops-default", "ops-personal"} {
		dir := filepath.Join(root, "conductor", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		writeModeFixture(t, filepath.Join(dir, "meta.json"), "{}", 0600)
	}
	writeModeFixture(t, filepath.Join(root, "config.toml"), "[conductors.ops.claude]\n", 0600)
	got := doctorMessages(t, home)
	if len(got) != 1 || !strings.Contains(got[0], "ops-default, ops-personal") || !strings.Contains(got[0], "2 more") || strings.Count(got[0], ", ") > 5 {
		t.Errorf("want five suggestions including prefix matches and remaining count, got %q", got)
	}
}

func TestDoctorCheckpointedStore(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".agent-deck")
	path := seedStoreCLI(t, root, "archive", 1)
	writer, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.SaveGroups([]*statedb.GroupRow{{Path: "work/child", Name: "child"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	wal, shm := fileSignature(t, path+"-wal"), fileSignature(t, path+"-shm")
	writeModeFixture(t, filepath.Join(root, "config.toml"), "[groups.work.claude]\n[groups.stale.claude]\n", 0600)
	if got := doctorMessages(t, home); !reflect.DeepEqual(got, []string{"config: [groups.stale] names no group"}) {
		t.Errorf("checkpointed inventory = %q", got)
	}
	if got := doctorStoreRoots(t, home).Legacy.Sessions; got != 1 {
		t.Errorf("checkpointed store count = %d, want 1", got)
	}
	if wal != fileSignature(t, path+"-wal") || shm != fileSignature(t, path+"-shm") {
		t.Error("doctor changed checkpointed sidecars")
	}
}

// A completed CLI command must release its writer so an idle profile remains
// inspectable. Keep the tests separate so a later command cannot mask a leak.
func TestDoctorAfterCLI(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"list", "--json"}, 2},
		{[]string{"status", "--json"}, 2},
		{[]string{"remove", "ch_support_test-seed-a"}, 1},
		{[]string{"profile", "create", "work"}, 2},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, ".agent-deck")
			seedStoreCLI(t, root, "ch_support_test", 2)
			if _, stderr, code := runAgentDeck(t, home, tc.args...); code != 0 {
				t.Fatalf("%v exit %d: %s", tc.args, code, stderr)
			}
			before := snapshotTree(t, root)
			got := doctorStoreRoots(t, home).Legacy
			if got.Unreadable != 0 || got.Sessions != tc.want {
				t.Errorf("after %v: sessions = %d, unreadable = %d, want %d readable", tc.args, got.Sessions, got.Unreadable, tc.want)
			}
			if !reflect.DeepEqual(before, snapshotTree(t, root)) {
				t.Error("doctor changed a completed command's store")
			}
		})
	}
}
