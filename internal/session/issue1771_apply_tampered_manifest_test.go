package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for #1771: manifest-derived TargetPath values reached filesystem
// sinks (Stat/Lstat/materialize/RemoveAll) unchecked. Every entry point that
// consumes a manifest must refuse a tampered TargetPath and leave anything
// outside the managed project-skills dir untouched.
func TestRegression_Issue1771_TamperedManifestTargetRefusedAcrossEntryPoints(t *testing.T) {
	_, cleanup := setupSkillTestEnv(t)
	defer cleanup()

	sourcePath := t.TempDir()
	writeSkillDir(t, sourcePath, "lint", "lint", "Linting best practices")
	if err := SaveSkillSources(map[string]SkillSourceDef{
		"local": {Path: sourcePath, Enabled: boolPtr(true)},
	}); err != nil {
		t.Fatalf("SaveSkillSources: %v", err)
	}

	type entry struct {
		name string
		run  func(project string) error
	}
	candidate := SkillCandidate{
		ID: buildSkillID("local", "lint"), Name: "lint", Source: "local",
		SourcePath: filepath.Join(sourcePath, "lint"), EntryName: "lint", Kind: "dir",
	}
	entries := []entry{
		{"AttachSkillToProject", func(project string) error {
			_, err := AttachSkillToProject(project, "claude", "lint", "local")
			return err
		}},
		{"ApplyProjectSkills-keep", func(project string) error {
			return ApplyProjectSkills(project, "claude", []SkillCandidate{candidate})
		}},
		{"ApplyProjectSkills-remove", func(project string) error {
			return ApplyProjectSkills(project, "claude", nil)
		}},
	}

	for _, e := range entries {
		for _, kind := range []string{"traversal", "absolute", "skills-dir-itself"} {
			t.Run(e.name+"/"+kind, func(t *testing.T) {
				project := t.TempDir()
				outside := t.TempDir()
				sentinel := filepath.Join(outside, "precious.txt")
				if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
					t.Fatal(err)
				}
				skillsDir, _ := GetProjectSkillsDir("claude")
				var target string
				switch kind {
				case "traversal":
					rel, err := filepath.Rel(project, outside)
					if err != nil {
						t.Fatal(err)
					}
					target = rel
				case "absolute":
					target = outside
				case "skills-dir-itself":
					target = skillsDir + "/."
					// A real sibling skill that RemoveAll on the dir would wipe.
					if err := os.MkdirAll(filepath.Join(project, skillsDir, "bystander"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(project, skillsDir, "bystander", "SKILL.md"), []byte("x"), 0o644); err != nil {
						t.Fatal(err)
					}
					sentinel = filepath.Join(project, skillsDir, "bystander", "SKILL.md")
				}
				tampered := ProjectSkillAttachment{
					ID: buildSkillID("local", "lint"), Name: "lint", Source: "local",
					SourcePath: filepath.Join(sourcePath, "lint"), EntryName: "lint",
					TargetPath: target, Mode: "copy",
				}
				if err := SaveProjectSkillsManifest(project, &ProjectSkillsManifest{Skills: []ProjectSkillAttachment{tampered}}); err != nil {
					t.Fatalf("SaveProjectSkillsManifest: %v", err)
				}

				if err := e.run(project); err == nil {
					t.Errorf("%s accepted tampered manifest TargetPath %q", e.name, target)
				}
				if _, err := os.Stat(sentinel); err != nil {
					t.Errorf("%s touched content outside the managed skill target: %v", e.name, err)
				}
			})
		}
	}
}
