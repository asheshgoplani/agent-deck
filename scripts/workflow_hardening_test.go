package scripts

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Workflow hardening rules for everything under .github/workflows:
//   - every action is pinned to a full commit SHA (tags can be moved), with
//     the tag it came from as a trailing comment so Dependabot and reviewers
//     can read it;
//   - every workflow states its token permissions instead of relying on the
//     repository default;
//   - release.yml publishes only commits that are already on main.

func workflowFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, pat := range []string{"*.yml", "*.yaml"} {
		m, err := filepath.Glob(filepath.Join("..", ".github", "workflows", pat))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Fatal("no workflow files found under .github/workflows")
	}
	return files
}

func parseWorkflowNode(t *testing.T, path string) *yaml.Node {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		t.Fatalf("%s: top level is not a mapping", path)
	}
	return doc.Content[0]
}

// mapGet returns the value node for key in a mapping node, or nil.
func mapGet(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// walkUses calls fn for every `uses:` key anywhere in the document.
func walkUses(n *yaml.Node, fn func(key, val *yaml.Node)) {
	if n == nil {
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "uses" && n.Content[i+1].Kind == yaml.ScalarNode {
				fn(n.Content[i], n.Content[i+1])
			}
		}
	}
	for _, c := range n.Content {
		walkUses(c, fn)
	}
}

var (
	pinnedUses = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(/[A-Za-z0-9_./-]+)?@[0-9a-f]{40}$`)
	tagComment = regexp.MustCompile(`^#\s*v\d`)
	localRef   = regexp.MustCompile(`^\./`)
)

func TestWorkflowActionsArePinnedToCommitSHA(t *testing.T) {
	checked := 0
	for _, f := range workflowFiles(t) {
		root := parseWorkflowNode(t, f)
		walkUses(root, func(key, val *yaml.Node) {
			ref := val.Value
			where := filepath.Base(f) + ":" + strconv.Itoa(val.Line)
			if localRef.MatchString(ref) {
				return // a workflow or action in this repository
			}
			checked++
			if !pinnedUses.MatchString(ref) {
				t.Errorf("%s: uses %q is not pinned to a 40-character commit SHA", where, ref)
				return
			}
			comment := strings.TrimSpace(val.LineComment)
			if comment == "" {
				comment = strings.TrimSpace(key.LineComment)
			}
			if !tagComment.MatchString(comment) {
				t.Errorf("%s: uses %q has no trailing '# vX' tag comment (got %q)", where, ref, comment)
			}
		})
	}
	if checked == 0 {
		t.Fatal("found no external uses: lines; the walker is broken")
	}
}

func TestWorkflowsDeclarePermissions(t *testing.T) {
	for _, f := range workflowFiles(t) {
		root := parseWorkflowNode(t, f)
		if mapGet(root, "permissions") != nil {
			continue
		}
		jobs := mapGet(root, "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode || len(jobs.Content) == 0 {
			t.Errorf("%s: no top-level permissions and no jobs", filepath.Base(f))
			continue
		}
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			if mapGet(jobs.Content[i+1], "permissions") == nil {
				t.Errorf("%s: no top-level permissions block and job %s has none either", filepath.Base(f), jobs.Content[i].Value)
			}
		}
	}
}

// refCheckOnMainStep returns the ref-check step that refuses tags whose
// commit is not on main, with its env and run script.
func refCheckOnMainStep(t *testing.T) (env map[string]string, script string, after string) {
	t.Helper()
	root := parseWorkflowNode(t, filepath.Join("..", ".github", "workflows", "release.yml"))
	job := mapGet(mapGet(root, "jobs"), "ref-check")
	if job == nil {
		t.Fatal("release.yml has no ref-check job")
	}
	steps := mapGet(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatal("release.yml ref-check has no steps")
	}
	prevID := ""
	for _, s := range steps.Content {
		run := mapGet(s, "run")
		if run != nil && strings.Contains(run.Value, "merge-base --is-ancestor") {
			env = map[string]string{}
			if e := mapGet(s, "env"); e != nil {
				for i := 0; i+1 < len(e.Content); i += 2 {
					env[e.Content[i].Value] = e.Content[i+1].Value
				}
			}
			return env, run.Value, prevID
		}
		if id := mapGet(s, "id"); id != nil {
			prevID = id.Value
		}
	}
	t.Fatal("release.yml ref-check has no step that checks the tag commit is an ancestor of main (git merge-base --is-ancestor)")
	return nil, "", ""
}

// tagFixture is a small origin: main has two commits, the second tagged
// v9.9.1; a side branch off the first carries a tagged commit (v9.9.2) that
// never reached main.
type tagFixture struct {
	dir, origin     string
	onMain, offMain string
}

func newTagFixture(t *testing.T) tagFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	origin := filepath.Join(dir, "origin")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(origin, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "one")
	base := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "release: v9.9.1")
	onMain := git("rev-parse", "HEAD")
	git("tag", "-a", "-m", "v9.9.1", "v9.9.1")
	git("checkout", "-q", "-b", "side", base)
	git("commit", "-q", "--allow-empty", "-m", "side")
	offMain := git("rev-parse", "HEAD")
	git("tag", "-a", "-m", "v9.9.2", "v9.9.2")
	git("checkout", "-q", "main")
	return tagFixture{dir: dir, origin: origin, onMain: onMain, offMain: offMain}
}

// runStep runs the on-main step script the way the runner does (bash -e).
func (fx tagFixture) runStep(t *testing.T, script, sha, tag, token string, extraEnv ...string) (string, error) {
	t.Helper()
	tmp := t.TempDir()
	cmd := exec.Command("bash", "-e", "-c", script)
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+filepath.Join(fx.dir, "gitconfig"),
		"RUNNER_TEMP="+tmp,
		"REMOTE="+fx.origin,
		"SHA="+sha,
		"TAG="+tag,
		"GH_TOKEN="+token,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestReleaseRefCheckRequiresTagCommitOnMain(t *testing.T) {
	env, script, after := refCheckOnMainStep(t)
	if after != "resolve" {
		t.Errorf("the on-main step must run after the resolve step, it follows %q", after)
	}
	if got := env["SHA"]; got != "${{ steps.resolve.outputs.sha }}" {
		t.Errorf("on-main step env SHA = %q, want the resolved tag commit ${{ steps.resolve.outputs.sha }}", got)
	}
	if _, ok := env["REMOTE"]; !ok {
		t.Error("on-main step has no REMOTE env")
	}
	fx := newTagFixture(t)

	if out, err := fx.runStep(t, script, fx.onMain, "v9.9.1", ""); err != nil {
		t.Errorf("tag on main was refused: %v\n%s", err, out)
	}
	out, err := fx.runStep(t, script, fx.offMain, "v9.9.2", "")
	if err == nil {
		t.Errorf("tag on a commit that is not on main was accepted:\n%s", out)
	} else if !strings.Contains(out, "::error::") {
		t.Errorf("refusal did not print a ::error:: annotation:\n%s", out)
	}
}

// The on-main step authenticates its fetch with the job token. The token
// (raw or base64) must not appear in any git command line, where other
// processes on the runner could read it; it goes in through git's
// GIT_CONFIG_COUNT/KEY/VALUE environment instead.
func TestReleaseRefCheckKeepsTokenOutOfArgv(t *testing.T) {
	_, script, _ := refCheckOnMainStep(t)
	fx := newTagFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	bin := filepath.Join(fx.dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(fx.dir, "git-argv.log")
	wrapper := "#!/bin/sh\n" +
		"printf 'ARGV %s\\n' \"$*\" >> \"$GIT_ARGV_LOG\"\n" +
		"i=0\n" +
		"while [ \"$i\" -lt \"${GIT_CONFIG_COUNT:-0}\" ]; do\n" +
		"  eval \"k=\\${GIT_CONFIG_KEY_$i:-}\"\n" +
		"  [ \"$k\" = http.extraheader ] && echo HEADER-VIA-ENV >> \"$GIT_ARGV_LOG\"\n" +
		"  i=$((i+1))\n" +
		"done\n" +
		"exec " + strconv.Quote(realGit) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	const token = "ghs_hardeningTestToken0123456789"
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	out, err := fx.runStep(t, script, fx.onMain, "v9.9.1", token,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_ARGV_LOG="+logPath,
	)
	if err != nil {
		t.Fatalf("tag on main was refused with a token set: %v\n%s", err, out)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("git wrapper never ran: %v", err)
	}
	log := string(data)
	if !strings.Contains(log, "ARGV fetch") && !strings.Contains(log, " fetch ") {
		t.Errorf("no git fetch recorded; the wrapper did not see the step's git calls:\n%s", log)
	}
	for _, secret := range []string{token, encoded} {
		if strings.Contains(log, secret) {
			t.Errorf("the token appears in a git command line:\n%s", log)
		}
	}
	if !strings.Contains(log, "HEADER-VIA-ENV") {
		t.Errorf("the fetch did not get the auth header through GIT_CONFIG_* env:\n%s", log)
	}
}

// Each tag comment names one commit: the same action and tag must not be
// pinned to two different SHAs, which would mean one of the comments is
// stale (a moving major tag like v7 relabelled on an old v7.0.0 pin).
func TestWorkflowPinTagCommentsAreConsistent(t *testing.T) {
	type pin struct{ sha, where string }
	seen := map[string]pin{} // "owner/repo@tag" -> first pin
	for _, f := range workflowFiles(t) {
		root := parseWorkflowNode(t, f)
		walkUses(root, func(key, val *yaml.Node) {
			ref := val.Value
			if localRef.MatchString(ref) || !pinnedUses.MatchString(ref) {
				return // reported by TestWorkflowActionsArePinnedToCommitSHA
			}
			comment := strings.TrimSpace(val.LineComment)
			if comment == "" {
				comment = strings.TrimSpace(key.LineComment)
			}
			fields := strings.Fields(strings.TrimPrefix(comment, "#"))
			if len(fields) == 0 {
				return
			}
			at := strings.LastIndex(ref, "@")
			parts := strings.SplitN(ref[:at], "/", 3)
			k := parts[0] + "/" + parts[1] + "@" + fields[0]
			p := pin{sha: ref[at+1:], where: filepath.Base(f) + ":" + strconv.Itoa(val.Line)}
			if prev, ok := seen[k]; !ok {
				seen[k] = p
			} else if prev.sha != p.sha {
				t.Errorf("%s is pinned to %s at %s but to %s at %s; one tag comment is stale", k, prev.sha, prev.where, p.sha, p.where)
			}
		})
	}
	if len(seen) == 0 {
		t.Fatal("found no tagged pins; the walker is broken")
	}
}

// The four workflows that only read the repository must run with exactly
// contents: read: no broader top-level grant and no job widening it.
func TestReadOnlyWorkflowsHaveContentsReadOnly(t *testing.T) {
	for _, name := range []string{"homebrew-verify.yml", "python-compat.yml", "runtime-health-acceptance.yml", "telegram-reliability.yml"} {
		root := parseWorkflowNode(t, filepath.Join("..", ".github", "workflows", name))
		perms := mapGet(root, "permissions")
		if perms == nil || perms.Kind != yaml.MappingNode {
			t.Errorf("%s: top-level permissions must be the mapping {contents: read}", name)
		} else {
			got := map[string]string{}
			for i := 0; i+1 < len(perms.Content); i += 2 {
				got[perms.Content[i].Value] = perms.Content[i+1].Value
			}
			if len(got) != 1 || got["contents"] != "read" {
				t.Errorf("%s: top-level permissions = %v, want exactly map[contents:read]", name, got)
			}
		}
		jobs := mapGet(root, "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode {
			t.Errorf("%s: no jobs", name)
			continue
		}
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			if mapGet(jobs.Content[i+1], "permissions") != nil {
				t.Errorf("%s: job %s overrides permissions; it must inherit contents: read", name, jobs.Content[i].Value)
			}
		}
	}
}

// No workflow may use the blanket write-all / read-all shorthands at any level.
func TestWorkflowsAvoidBlanketPermissions(t *testing.T) {
	for _, f := range workflowFiles(t) {
		root := parseWorkflowNode(t, f)
		check := func(where string, p *yaml.Node) {
			if p != nil && p.Kind == yaml.ScalarNode && (p.Value == "write-all" || p.Value == "read-all") {
				t.Errorf("%s: %s permissions: %s; list the scopes it needs instead", filepath.Base(f), where, p.Value)
			}
		}
		check("top-level", mapGet(root, "permissions"))
		jobs := mapGet(root, "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			check("job "+jobs.Content[i].Value, mapGet(jobs.Content[i+1], "permissions"))
		}
	}
}
