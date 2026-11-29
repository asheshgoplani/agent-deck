package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A release run that dies after GoReleaser uploaded some or all assets
// (attestation outage, publish hiccup, runner loss) leaves a draft that
// already carries assets. Re-running the workflow must finish that release,
// not fail on it, and a release someone then publishes by hand must still be
// checked against the Homebrew tap.

type rerunStep struct {
	Name string            `yaml:"name"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

func releaseJobStep(t *testing.T, name string) rerunStep {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []rerunStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parsing release.yml: %v", err)
	}
	for _, s := range wf.Jobs["release"].Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("release.yml job release has no step %q", name)
	return rerunStep{}
}

// GoReleaser in append mode uploads into the adopted draft; an asset that a
// previous attempt already uploaded answers 422 already_exists and fails the
// whole run unless replace_existing_artifacts is set. The draft is never
// public while this happens ("Force incomplete pre-existing release back to
// draft" runs first), so replacing is safe.
func TestGoreleaserRerunReplacesExistingArtifacts(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", ".goreleaser.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Release struct {
			Draft                    bool   `yaml:"draft"`
			UseExistingDraft         bool   `yaml:"use_existing_draft"`
			Mode                     string `yaml:"mode"`
			ReplaceExistingArtifacts bool   `yaml:"replace_existing_artifacts"`
		} `yaml:"release"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parsing .goreleaser.yml: %v", err)
	}
	r := cfg.Release
	if !r.Draft || !r.UseExistingDraft {
		t.Fatalf("release.draft=%v use_existing_draft=%v, want both true (a re-run must adopt the draft)", r.Draft, r.UseExistingDraft)
	}
	if !r.ReplaceExistingArtifacts {
		t.Errorf("release.replace_existing_artifacts is not true: a re-run against a draft that already has assets fails with 422 already_exists instead of finishing the release")
	}
}

// fakeReleaseGH stands in for gh in the "Publish release" step. `release
// edit` fails with gh's "release not found" for the first FAKE_NOT_FOUND
// calls (a draft created seconds ago is not visible yet), or with another
// error when FAKE_EDIT_ERROR is set. `release view` reports the release as
// published.
const fakeReleaseGH = `#!/usr/bin/env bash
echo "$*" >> "$FAKE_DIR/calls"
if [ "$1 $2" = "release edit" ]; then
  n=$(( $(cat "$FAKE_DIR/edits" 2>/dev/null || echo 0) + 1 ))
  echo "$n" > "$FAKE_DIR/edits"
  if [ -n "${FAKE_EDIT_ERROR:-}" ]; then echo "$FAKE_EDIT_ERROR" >&2; exit 1; fi
  if [ "$n" -le "${FAKE_NOT_FOUND:-0}" ]; then echo "release not found" >&2; exit 1; fi
  exit 0
fi
if [ "$1 $2" = "release view" ]; then echo false; exit 0; fi
echo "fake gh: unexpected call: $*" >&2; exit 2
`

type publishResult struct {
	exit   int
	edits  int
	sleeps int
	log    string
}

func runPublishStep(t *testing.T, env ...string) publishResult {
	t.Helper()
	step := releaseJobStep(t, "Publish release")
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeReleaseGH), 0o755); err != nil {
		t.Fatal(err)
	}
	// Count sleeps instead of waiting them out.
	fakeSleep := "#!/usr/bin/env bash\necho \"$1\" >> \"$FAKE_DIR/sleeps\"\n"
	if err := os.WriteFile(filepath.Join(bin, "sleep"), []byte(fakeSleep), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-e", "-c", step.Run)
	cmd.Env = append([]string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + dir,
		"FAKE_DIR=" + dir,
		"REF_NAME=v9.9.9",
		"REPO=acme/agent-deck",
		"GH_TOKEN=fake",
	}, env...)
	out, err := cmd.CombinedOutput()
	res := publishResult{log: string(out)}
	if ee, ok := err.(*exec.ExitError); ok {
		res.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "edits")); err == nil {
		res.edits, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "sleeps")); err == nil {
		res.sleeps = len(strings.Fields(string(b)))
	}
	return res
}

func TestReleasePublishRetriesReleaseNotFound(t *testing.T) {
	t.Run("transient not found is retried until publish succeeds", func(t *testing.T) {
		r := runPublishStep(t, "FAKE_NOT_FOUND=2")
		if r.exit != 0 {
			t.Fatalf("publish exited %d after 2 transient 'release not found' answers, want 0\n%s", r.exit, r.log)
		}
		if r.edits != 3 || r.sleeps != 2 {
			t.Errorf("edits=%d sleeps=%d, want 3 edits with a sleep between each\n%s", r.edits, r.sleeps, r.log)
		}
	})
	t.Run("persistent not found gives up after bounded attempts", func(t *testing.T) {
		r := runPublishStep(t, "FAKE_NOT_FOUND=1000")
		if r.exit == 0 {
			t.Fatalf("publish succeeded although the release was never found\n%s", r.log)
		}
		if r.edits < 2 || r.edits > 10 {
			t.Errorf("edits=%d, want a small bounded number of retries\n%s", r.edits, r.log)
		}
	})
	t.Run("other errors are not retried", func(t *testing.T) {
		r := runPublishStep(t, "FAKE_EDIT_ERROR=HTTP 403: Resource not accessible by integration")
		if r.exit == 0 || r.edits != 1 || r.sleeps != 0 {
			t.Errorf("exit=%d edits=%d sleeps=%d, want a failure after exactly 1 edit and no sleep\n%s", r.exit, r.edits, r.sleeps, r.log)
		}
	})
}

// After a failed run the documented recovery is publishing the verified draft
// by hand. homebrew-verify only listened for a successful Release run, so a
// hand-published release was never checked against the tap. The release
// event closes that gap without a second run on the normal path: the
// workflow publishes with GITHUB_TOKEN, and events caused by GITHUB_TOKEN
// never start workflows.
func TestHomebrewVerifyRunsAfterManualPublish(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "homebrew-verify.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On   map[string]any `yaml:"on"`
		Jobs map[string]struct {
			If string `yaml:"if"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parsing homebrew-verify.yml: %v", err)
	}
	rel, ok := wf.On["release"].(map[string]any)
	if !ok {
		t.Fatalf("homebrew-verify.yml has no release trigger: a release published by hand is never verified")
	}
	types, _ := rel["types"].([]any)
	if len(types) != 1 || types[0] != "published" {
		t.Errorf("release trigger types = %v, want [published]", types)
	}
	cond := wf.Jobs["verify-formula"].If
	if cond != "" && !strings.Contains(cond, "'release'") {
		t.Errorf("verify-formula if: %q does not let the release event through", cond)
	}

	publish := releaseJobStep(t, "Publish release")
	if got := publish.Env["GH_TOKEN"]; got != "${{ secrets.GITHUB_TOKEN }}" {
		t.Errorf("Publish release uses GH_TOKEN=%q; it must be GITHUB_TOKEN so the normal path does not also fire the release event", got)
	}
}
