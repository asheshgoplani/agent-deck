package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3781: the heartbeat found a conductor's children by group name, so a
// conductor whose children live in another group saw none of them, and one
// whose name starts another conductor's groups saw that conductor's children.
// One fleet holds the five shapes from the issue plus the rows that must not
// change; `heartbeat-tick` and the `supervised_by` field the bridge reads from
// `list --json` must agree on every conductor.
func TestHeartbeatTick_CountsChildrenByParent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		out, stderr, code := runAgentDeck(t, home, args...)
		if code != 0 {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", args, code, out, stderr)
		}
		return out
	}
	ids := map[string]string{}
	add := func(title, group, parent string) {
		t.Helper()
		args := []string{"add", "-t", title, "-c", "claude", "--json"}
		if group != "" {
			args = append(args, "-g", group)
		}
		if parent == "" {
			args = append(args, "--no-parent")
		} else {
			args = append(args, "--parent", ids[parent])
		}
		var added struct {
			ID string `json:"id"`
		}
		out := run(append(args, project)...)
		if err := json.Unmarshal([]byte(out), &added); err != nil || added.ID == "" {
			t.Fatalf("add %s: %v %s", title, err, out)
		}
		ids[title] = added.ID
	}

	// Error is the actionable status a session without a pane can hold, and
	// the tick names every session in it.
	want := map[string][]string{
		"alpha":   {"a1"},                         // 1. group differs by case only
		"team":    {"t-loose", "t1"},              // 2. its name starts beta's group
		"beta":    {"b1"},                         //
		"family":  {"f1"},                         // 3. a family of conductors
		"gamma":   {"g1"},                         //
		"delta":   {"d1"},                         //
		"epsilon": {"e1"},                         //
		"left":    {"l1"},                         // 4. one group shared by two conductors
		"right":   {"r1"},                         //
		"zeta":    {"z-boss", "z-nested", "z1"},   // 5. unrelated group; a worker's worker
		"lead":    {"lead1"},                      // conductor with a conductor as child
		"sub":     {"sub1"},                       // ... which has a child of its own
		"legacy":  {"by-user", "loose", "orphan"}, // own group, no conductor above: counted as before
		"empty":   nil,                            // nothing, and no other conductor's child in its group
	}
	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := session.SaveConductorMeta(&session.ConductorMeta{Name: name, Profile: "default"}); err != nil {
			t.Fatal(err)
		}
		add("conductor-"+name, "conductor", "")
	}
	run("session", "set-parent", ids["conductor-sub"], ids["conductor-lead"])

	add("a1", "Alpha", "conductor-alpha")
	add("t1", "team", "conductor-team")
	add("t-loose", "team/tools", "")
	add("b1", "team/beta", "conductor-beta")
	add("f1", "family", "conductor-family")
	add("g1", "family/gamma", "conductor-gamma")
	add("d1", "family/delta", "conductor-delta")
	add("e1", "family/epsilon", "conductor-epsilon")
	add("l1", "shared", "conductor-left")
	add("r1", "shared", "conductor-right")
	add("z1", "unrelated", "conductor-zeta")
	add("z-boss", "unrelated", "conductor-zeta")
	add("z-nested", "elsewhere", "")
	add("lead1", "work", "conductor-lead")
	add("sub1", "work", "")
	add("loose", "legacy/tools", "")
	add("user-session", "mine", "")
	add("by-user", "legacy", "user-session")
	add("orphan", "legacy", "user-session")
	add("in-empty", "empty", "conductor-alpha")
	add("z-stopped", "unrelated", "conductor-zeta")
	add("z-archived", "unrelated", "conductor-zeta")

	db := openSubprocessDB(t, home)
	setToolData := func(title, key, value string) {
		t.Helper()
		if _, err := db.DB().Exec(`UPDATE instances SET tool_data = json_set(tool_data, '$.' || ?, ?) WHERE id = ?`, key, value, ids[title]); err != nil {
			t.Fatal(err)
		}
	}
	setParent := func(title, parent string) {
		t.Helper()
		if _, err := db.DB().Exec(`UPDATE instances SET parent_session_id = ? WHERE id = ?`, parent, ids[title]); err != nil {
			t.Fatal(err)
		}
	}
	// A launch from a sub-session records its launcher in reports_to and has
	// no parent (nest_under_parent off).
	setToolData("z-nested", "reports_to", ids["z-boss"])
	setToolData("sub1", "reports_to", ids["conductor-sub"])
	setParent("orphan", "0000-removed")
	want["alpha"] = append(want["alpha"], "in-empty")

	for title := range ids {
		if !strings.HasPrefix(title, "conductor-") {
			setStoredStatus(t, home, ids[title], session.StatusError)
		}
	}
	setStoredStatus(t, home, ids["z-stopped"], session.StatusStopped)
	run("session", "archive", "z-archived")

	var rows []struct {
		Title        string `json:"title"`
		Group        string `json:"group"`
		SupervisedBy string `json:"supervised_by"`
		Archived     bool   `json:"archived"`
		Status       string `json:"status"`
	}
	if err := json.Unmarshal([]byte(run("list", "--json")), &rows); err != nil {
		t.Fatal(err)
	}
	entry := regexp.MustCompile(`([A-Za-z0-9-]+) \(project: `)
	for _, name := range names {
		out := run("conductor", "heartbeat-tick", name)
		var got []string
		for _, m := range entry.FindAllStringSubmatch(out, -1) {
			got = append(got, m[1])
		}
		sort.Strings(got)
		sort.Strings(want[name])
		if !reflect.DeepEqual(got, want[name]) {
			t.Errorf("conductor %s: tick counts %v, want %v\n%s", name, got, want[name], out)
		}
		if name == "zeta" && !strings.Contains(out, "3 error, 1 stopped.") {
			t.Errorf("a stopped child is counted, an archived one is not: %q", out)
		}
		var listed []string
		for _, r := range rows {
			if r.SupervisedBy == name && !r.Archived && r.Status == "error" {
				listed = append(listed, r.Title)
			}
		}
		sort.Strings(listed)
		if !reflect.DeepEqual(listed, want[name]) {
			t.Errorf("conductor %s: list --json supervised_by gives %v, want %v", name, listed, want[name])
		}
	}
	for _, r := range rows {
		if strings.HasPrefix(r.Title, "conductor-") && r.SupervisedBy != "" {
			t.Errorf("%s: a conductor is not a supervised session, got %q", r.Title, r.SupervisedBy)
		}
		if r.Title == "user-session" && r.SupervisedBy != "" {
			t.Errorf("user-session belongs to no conductor, got %q", r.SupervisedBy)
		}
	}
}

func TestHeartbeatTick_SupersededParent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	conductor := func(name, title string) *session.Instance {
		c := session.NewInstanceWithTool(title, t.TempDir(), "shell")
		c.GroupPath = "conductor"
		c.IsConductor = true
		c.ConductorName = name
		return c
	}
	old := conductor("ops", "old-ops")
	current := conductor("ops", "conductor-ops")
	billing := conductor("billing", "conductor-billing")
	old.SupersededBy, old.ArchivedAt = current.ID, time.Now().UTC()
	current.Supersedes = old.ID
	child := session.NewInstanceWithTool("earlier-child", t.TempDir(), "shell")
	child.GroupPath, child.ParentSessionID = "billing", old.ID
	if err := saveSessionData(storage, []*session.Instance{old, current, billing, child}, nil); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"1", "0"} {
		_ = storage.Close()
		for _, args := range [][]string{{"list", "--json"}, {"list", "--all", "--json"}, {"list", "--no-archived", "--json"}} {
			out, _, rc := runAgentDeckEnv(t, home, "", []string{"AGENT_DECK_CORE_REGISTRY=" + mode}, args...)
			var rows []struct {
				ID         string `json:"id"`
				Owner      string `json:"supervised_by"`
				ParentPath string `json:"parent_project_path"`
			}
			if rc != 0 || json.Unmarshal([]byte(out), &rows) != nil {
				t.Fatalf("%v failed (%d)", args, rc)
			}
			found := false
			for _, row := range rows {
				if row.ID == old.ID {
					t.Errorf("%v listed hidden source", args)
				}
				if row.ID == child.ID {
					found = true
					if row.Owner != "ops" {
						t.Errorf("registry=%s %v got %q want ops", mode, args, row.Owner)
					}
					if row.ParentPath == old.ProjectPath {
						t.Errorf("%v recovered a hidden path", args)
					}
				}
			}
			if !found {
				t.Fatalf("%v missing child", args)
			}
		}
	}
}
