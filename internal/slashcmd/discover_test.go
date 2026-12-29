package slashcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscover(t *testing.T) {
	cfg := t.TempDir()
	project := t.TempDir()
	plug := t.TempDir()
	off := t.TempDir()

	write(t, filepath.Join(cfg, "commands", "catchup.md"), "---\ndescription: Catch up on the branch\n---\nbody")
	write(t, filepath.Join(cfg, "commands", "git", "sync.md"), "no frontmatter")
	write(t, filepath.Join(cfg, "skills", "disturb-me", "SKILL.md"), "---\nname: disturb-me\ndescription: \"Ping me when done\"\n---\n")
	write(t, filepath.Join(cfg, "skills", "hidden", "SKILL.md"), "---\nname: hidden\nuser-invocable: false\ndescription: x\n---\n")
	write(t, filepath.Join(project, ".claude", "commands", "deploy.md"), "---\ndescription: Deploy it\n---\n")
	write(t, filepath.Join(plug, "skills", "on", "SKILL.md"), "---\nname: on\ndescription: Voice on\n---\n")
	write(t, filepath.Join(plug, "commands", "status.md"), "---\ndescription: Voice status\n---\n")
	write(t, filepath.Join(off, "commands", "nope.md"), "---\ndescription: disabled plugin\n---\n")
	write(t, filepath.Join(cfg, "plugins", "installed_plugins.json"), `{"version":2,"plugins":{
		"voice-mode@claude-code-voice":[{"scope":"user","installPath":"`+plug+`"}],
		"off@mkt":[{"scope":"user","installPath":"`+off+`"}]}}`)
	write(t, filepath.Join(cfg, "settings.json"), `{"enabledPlugins":{"voice-mode@claude-code-voice":true,"off@mkt":false}}`)

	cmds := Discover(cfg, project)
	byName := map[string]Entry{}
	for _, c := range cmds {
		byName[c.Name] = c
	}
	want := map[string]string{
		"/model":             "builtin",
		"/compact":           "builtin",
		"/catchup":           "user",
		"/git:sync":          "user",
		"/disturb-me":        "user-skill",
		"/deploy":            "project",
		"/voice-mode:on":     "plugin:voice-mode",
		"/voice-mode:status": "plugin:voice-mode",
	}
	for name, source := range want {
		got, ok := byName[name]
		if !ok {
			t.Errorf("missing %s", name)
			continue
		}
		if got.Source != source {
			t.Errorf("%s source = %q, want %q", name, got.Source, source)
		}
	}
	if byName["/catchup"].Description != "Catch up on the branch" || byName["/disturb-me"].Description != "Ping me when done" {
		t.Errorf("descriptions not read from frontmatter: %+v %+v", byName["/catchup"], byName["/disturb-me"])
	}
	for _, absent := range []string{"/hidden", "/off:nope"} {
		if _, ok := byName[absent]; ok {
			t.Errorf("%s must not be listed", absent)
		}
	}
	if !byName["/model"].Verified || byName["/catchup"].Verified {
		t.Errorf("verified flag wrong: model=%v catchup=%v", byName["/model"].Verified, byName["/catchup"].Verified)
	}
}

func TestDiscoverSkipsEmptyPluginInstallPath(t *testing.T) {
	cwd := t.TempDir()
	write(t, filepath.Join(cwd, "commands", "cwd-leak.md"), "---\ndescription: from cwd\n---\n")
	write(t, filepath.Join(cwd, "skills", "cwd-skill", "SKILL.md"), "---\nname: cwd-skill\ndescription: from cwd\n---\n")
	t.Chdir(cwd)

	cfg := t.TempDir()
	write(t, filepath.Join(cfg, "plugins", "installed_plugins.json"), `{"version":2,"plugins":{
		"broken@mkt":[{"scope":"user","installPath":""}],
		"blank@mkt":[{"scope":"user","installPath":"   "}]}}`)
	write(t, filepath.Join(cfg, "settings.json"), `{"enabledPlugins":{"broken@mkt":true,"blank@mkt":true}}`)

	for _, e := range Discover(cfg, "") {
		if e.Source == "plugin:broken" || e.Source == "plugin:blank" {
			t.Errorf("plugin with empty installPath leaked CWD entry: %+v", e)
		}
	}
}

func TestReview3714AbsolutePathWithTrailingSpace(t *testing.T) {
	cfg := t.TempDir()
	plugin := filepath.Join(t.TempDir(), "example plugin ")
	write(t, filepath.Join(plugin, "commands", "status.md"), "---\ndescription: Example status\n---\n")
	encoded, err := json.Marshal(plugin)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(cfg, "plugins", "installed_plugins.json"), `{"plugins":{"example@mkt":[{"installPath":`+string(encoded)+`}]}}`)
	write(t, filepath.Join(cfg, "settings.json"), `{"cleanupPeriodDays":36500,"enabledPlugins":{"example@mkt":true}}`)
	for _, e := range Discover(cfg, "") {
		if e.Name == "/example:status" && e.Description == "Example status" {
			return
		}
	}
	t.Error("existing absolute plugin directory with trailing space was not discovered")
}

func TestDiscoverSkipsRelativePluginInstallPaths(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "project")
	for _, root := range []string{cwd, filepath.Join(cwd, "sub"), filepath.Join(cwd, "..", "x")} {
		write(t, filepath.Join(root, "commands", "local.md"), "---\ndescription: local command\n---\n")
		write(t, filepath.Join(root, "skills", "local-skill", "SKILL.md"), "---\nname: local-skill\n---\n")
	}
	t.Chdir(cwd)

	cfg := t.TempDir()
	write(t, filepath.Join(cfg, "settings.json"), `{"cleanupPeriodDays":36500,"enabledPlugins":{"example@mkt":true}}`)
	for _, path := range []string{".", "./", "sub", "../x"} {
		write(t, filepath.Join(cfg, "plugins", "installed_plugins.json"), `{"plugins":{"example@mkt":[{"installPath":"`+path+`"}]}}`)
		for _, e := range Discover(cfg, "") {
			if e.Source == "plugin:example" {
				t.Errorf("relative installPath %q leaked local entry: %+v", path, e)
			}
		}
	}
}

func TestFrontmatterMatchingQuotesAndIndentation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cmd.md")
	write(t, p, "---\ndescription: Run \"git status\"\n\tdescription: nested\nname: \"'quoted'\"\nuser-invocable: False\n---\n")

	fm := frontmatter(p)
	if got := fm["description"]; got != `Run "git status"` {
		t.Errorf("description = %q, want %q", got, `Run "git status"`)
	}
	if got := fm["name"]; got != `'quoted'` {
		t.Errorf("name = %q, want %q", got, `'quoted'`)
	}

	cfg := t.TempDir()
	write(t, filepath.Join(cfg, "skills", "hidden-case", "SKILL.md"), "---\nname: hidden-case\nuser-invocable: False\ndescription: hidden\n---\n")
	for _, e := range Discover(cfg, "") {
		if e.Name == "/hidden-case" {
			t.Errorf("skill with user-invocable: False must not be listed: %+v", e)
		}
	}
}

func TestDiscoverPluginSkillsInBothCacheLayouts(t *testing.T) {
	cfg := t.TempDir()
	nested := t.TempDir()
	flat := t.TempDir()
	write(t, filepath.Join(nested, "skills", "scrape", "SKILL.md"), "---\nname: scrape\ndescription: Old layout\n---\n")
	write(t, filepath.Join(flat, "agent-deck", "SKILL.md"), "---\nname: agent-deck\ndescription: Skills-folder source\n---\n")
	write(t, filepath.Join(cfg, "plugins", "installed_plugins.json"), `{"version":2,"plugins":{
		"firecrawl@mk":[{"scope":"user","installPath":"`+nested+`"}],
		"agent-deck@agent-deck":[{"scope":"user","installPath":"`+flat+`"}]}}`)
	write(t, filepath.Join(cfg, "settings.json"), `{"enabledPlugins":{"firecrawl@mk":true,"agent-deck@agent-deck":true}}`)

	byName := map[string]Entry{}
	for _, e := range Discover(cfg, "") {
		byName[e.Name] = e
	}
	for name, source := range map[string]string{
		"/firecrawl:scrape":      "plugin:firecrawl",
		"/agent-deck:agent-deck": "plugin:agent-deck",
	} {
		if got, ok := byName[name]; !ok || got.Source != source {
			t.Errorf("%s = %+v (listed %v), want source %q", name, got, ok, source)
		}
	}
}
