package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The repo ships exactly one skill: everything about Agent Deck is a
// reference file under skills/agent-deck, triggered from its SKILL.md
// (owner rule, ASK-104). A second SKILL.md under skills/ would be a sibling
// skill agents have to discover separately, and the plugin manifest would
// drift from the folder.
func TestRepoShipsOneAgentDeckSkill(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..", "skills")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}
	for _, e := range entries {
		if e.Name() != "agent-deck" {
			t.Errorf("skills/%s: the repo ships one skill; fold it into skills/agent-deck/references", e.Name())
		}
	}

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "SKILL.md" && path != filepath.Join(root, "agent-deck", "SKILL.md") {
			t.Errorf("%s: nested SKILL.md; make it a reference file of the agent-deck skill", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", ".claude-plugin", "marketplace.json"))
	if err != nil {
		t.Fatalf("read marketplace.json: %v", err)
	}
	var manifest struct {
		Plugins []struct {
			Source string   `json:"source"`
			Skills []string `json:"skills"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse marketplace.json: %v", err)
	}
	// The plugin root is what Claude Code copies on install, and the desktop
	// app uploads it to every SSH host, so it must be skills/, not the repo.
	if len(manifest.Plugins) != 1 {
		t.Fatalf("marketplace.json lists %d plugins, want 1", len(manifest.Plugins))
	}
	for _, p := range manifest.Plugins {
		if p.Source != "./skills" || len(p.Skills) != 1 || p.Skills[0] != "./agent-deck" {
			t.Errorf("marketplace.json plugin source = %q, skills = %v, want ./skills and [./agent-deck]", p.Source, p.Skills)
		}
	}
}

// realPath is the absolute path with every symlink resolved, so a link that
// stays inside the skill on paper but points out through a symlink is caught.
func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

var markdownLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// Every relative link in the skill must resolve, so a folded or renamed
// reference cannot leave the SKILL.md table pointing at a missing file. It
// must also stay inside skills/agent-deck, the only part of the repo the
// plugin installs; repo docs are linked by GitHub URL.
func TestAgentDeckSkillRelativeLinksResolve(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..", "skills", "agent-deck")
	realRoot, err := realPath(root)
	if err != nil {
		t.Fatalf("resolve %s: %v", root, err)
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(content), "\n") {
			for _, m := range markdownLink.FindAllStringSubmatch(line, -1) {
				target, _, _ := strings.Cut(m[1], "#")
				if target == "" || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
					continue
				}
				resolved, err := realPath(filepath.Join(filepath.Dir(path), target))
				if err != nil {
					t.Errorf("%s:%d links %q, which does not exist", path, i+1, m[1])
					continue
				}
				if rel, err := filepath.Rel(realRoot, resolved); err != nil || !filepath.IsLocal(rel) {
					t.Errorf("%s:%d links %q, which resolves outside the installed skill; use a GitHub URL", path, i+1, m[1])
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// Each area folded into the skill keeps its own task evals, so a with/without
// skill run can show the reference still helps.
func TestAgentDeckSkillEvalsCoverEveryArea(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("..", "..", "skills", "agent-deck", "evals", "evals.json"))
	if err != nil {
		t.Fatalf("read evals.json: %v", err)
	}
	var doc struct {
		Evals []struct {
			ID       int    `json:"id"`
			Area     string `json:"area"`
			Prompt   string `json:"prompt"`
			Expected string `json:"expected_output"`
		} `json:"evals"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse evals.json: %v", err)
	}
	count := map[string]int{}
	seen := map[int]bool{}
	for _, e := range doc.Evals {
		if seen[e.ID] {
			t.Errorf("eval id %d is duplicated", e.ID)
		}
		seen[e.ID] = true
		if e.Prompt == "" || e.Expected == "" {
			t.Errorf("eval %d needs both prompt and expected_output", e.ID)
		}
		count[e.Area]++
	}
	for _, area := range []string{"core", "fleet", "session-share", "recall", "retro", "repro", "contributing", "observability"} {
		if count[area] < 2 {
			t.Errorf("area %q has %d task evals, want at least 2", area, count[area])
		}
	}
}

// removedSkillPath matches paths of skills that were folded into
// skills/agent-deck (ASK-104 fleet/session-share/retro/repro/recall,
// ASK-103 the .github contributor skill).
var removedSkillPath = regexp.MustCompile(`skills/(fleet|session-share|deck-retro|deck-repro)\b|\.\./(fleet|session-share|deck-retro|deck-repro)/|recall/SKILL\.md|\.github/skills/agent-deck-contributor`)

// removedSkillPathAllowed lists files that may still name a removed path:
// history, and this test's own pattern.
var removedSkillPathAllowed = map[string]string{
	"CHANGELOG.md": "",
	"cmd/agent-deck/skill_layout_docs_test.go": "",
}

// No file in the repo may point at a skill path that was folded away, so a
// moved script or reference cannot leave a dead link or a broken command.
func TestNoReferenceToRemovedSkillPaths(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", ".claude-worktrees", "worktrees":
				return filepath.SkipDir
			}
			return nil
		}
		allowedLine, allowed := removedSkillPathAllowed[rel]
		if allowed && allowedLine == "" {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 4<<20 {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil || strings.IndexByte(string(content), 0) >= 0 {
			return nil
		}
		for i, line := range strings.Split(string(content), "\n") {
			if !removedSkillPath.MatchString(line) || (allowed && line == allowedLine) {
				continue
			}
			t.Errorf("%s:%d names a removed skill path: %s", rel, i+1, strings.TrimSpace(line))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// The skill's deterministic evals (skills/agent-deck/evals/check.py, ASK-122):
// every promise anchored in the text and covered, every eval's checks grounded
// in the sections it cites, trigger terms in the description, config keys real,
// and every eval killed when its sections are deleted. The CLI flag drift check
// needs a built binary and runs from skills/agent-deck/evals/run.sh instead.
func TestAgentDeckSkillEvalsDeterministic(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH; run skills/agent-deck/evals/run.sh")
	}
	check := filepath.Join("..", "..", "skills", "agent-deck", "evals", "check.py")
	for _, mode := range []string{"static", "mutate"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		out, err := exec.CommandContext(ctx, python, "-I", check, mode).CombinedOutput()
		cancel()
		if err != nil {
			t.Errorf("check.py %s failed: %v\n%s", mode, err, out)
		}
	}
}

// The watcher-creator skill's deterministic evals (ASK-175): the same checker as the
// agent-deck skill, pointed at the embedded skill and its evals under
// tests/skill-evals/watcher-creator. The evals live outside the skill directory
// because go:embed assets/skills/watcher-creator/* would ship them to the skill pool.
func TestWatcherCreatorSkillEvalsDeterministic(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH; run skills/agent-deck/evals/check.py by hand")
	}
	check := filepath.Join("..", "..", "skills", "agent-deck", "evals", "check.py")
	args := []string{
		"--skill-dir", filepath.Join("assets", "skills", "watcher-creator"),
		"--evals-dir", filepath.Join("..", "..", "tests", "skill-evals", "watcher-creator"),
	}
	for _, mode := range []string{"static", "mutate"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		out, err := exec.CommandContext(ctx, python, append([]string{"-I", check, mode}, args...)...).CombinedOutput()
		cancel()
		if err != nil {
			t.Errorf("check.py %s (watcher-creator) failed: %v\n%s", mode, err, out)
		}
	}
}

// Only the skill's own files are embedded and installed: an evals/ or tests/
// directory inside assets/skills/watcher-creator would be flattened into the
// user's skill pool by install-skill.
func TestWatcherCreatorSkillAssetsHoldOnlySkillFiles(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(filepath.Join("assets", "skills", "watcher-creator"))
	if err != nil {
		t.Fatalf("read watcher-creator assets: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			t.Errorf("assets/skills/watcher-creator/%s would be installed into the skill pool; keep evals in tests/skill-evals/watcher-creator", e.Name())
		}
	}
}
