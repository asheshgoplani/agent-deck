package scripts

import (
	"encoding/base64"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Workflow hardening rules for everything under .github/workflows (and,
// for the pin rule, every action.yml / action.yaml anywhere in the repository):
//   - every action is pinned to a full commit SHA (tags can be moved), with
//     the tag it came from as a trailing comment so Dependabot and reviewers
//     can read it; a docker:// image is pinned by @sha256 digest;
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

// parseYAMLDocs returns the top-level mapping of every YAML document in
// path. GitHub reads a workflow or action file as one document; callers
// treat a second one as an error, and the pin check still walks it.
func parseYAMLDocs(t *testing.T, path string) []*yaml.Node {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			t.Fatalf("%s: top level is not a mapping", path)
		}
		docs = append(docs, doc.Content[0])
	}
	if len(docs) == 0 {
		t.Fatalf("%s: no YAML document", path)
	}
	return docs
}

func parseWorkflowNode(t *testing.T, path string) *yaml.Node {
	t.Helper()
	docs := parseYAMLDocs(t, path)
	if len(docs) > 1 {
		t.Fatalf("%s:%d: more than one YAML document; GitHub reads only one", path, docs[1].Line)
	}
	return docs[0]
}

// resolveAlias follows a YAML alias (*name) to the node its anchor names.
func resolveAlias(n *yaml.Node) *yaml.Node {
	for depth := 0; n != nil && n.Kind == yaml.AliasNode; depth++ {
		if depth > 64 {
			return nil
		}
		n = n.Alias
	}
	return n
}

// mapGet returns the value node for key in a mapping node, or nil. Aliases
// on the mapping, the key and the value are resolved.
func mapGet(m *yaml.Node, key string) *yaml.Node {
	m = resolveAlias(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := resolveAlias(m.Content[i]); k != nil && k.Kind == yaml.ScalarNode && k.Value == key {
			return resolveAlias(m.Content[i+1])
		}
	}
	return nil
}

// mapEntriesFold returns every key/value pair of mapping m whose key matches
// key in any case: duplicate keys each count, and pairs brought in through
// a <<: merge key (a mapping or a list of mappings) are included. The nodes
// are returned as written (either may be an alias).
func mapEntriesFold(m *yaml.Node, key string) [][2]*yaml.Node {
	var pairs [][2]*yaml.Node
	seen := map[*yaml.Node]bool{}
	var walk func(m *yaml.Node)
	walk = func(m *yaml.Node) {
		m = resolveAlias(m)
		if m == nil || seen[m] {
			return
		}
		seen[m] = true
		if m.Kind == yaml.SequenceNode {
			for _, c := range m.Content {
				walk(c)
			}
			return
		}
		if m.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			k := resolveAlias(m.Content[i])
			if k == nil || k.Kind != yaml.ScalarNode {
				continue
			}
			if k.ShortTag() == "!!merge" {
				walk(m.Content[i+1])
			} else if strings.EqualFold(k.Value, key) {
				pairs = append(pairs, [2]*yaml.Node{m.Content[i], m.Content[i+1]})
			}
		}
	}
	walk(m)
	return pairs
}

// walkMappings calls fn once for every mapping node in the document,
// following aliases (so a mapping reached through *name or a <<: merge key
// is visited too) and visiting each node once.
func walkMappings(n *yaml.Node, fn func(m *yaml.Node)) {
	seen := map[*yaml.Node]bool{}
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		n = resolveAlias(n)
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		if n.Kind == yaml.MappingNode {
			fn(n)
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
}

// walkUses calls fn for every uses: key anywhere in the document, matching
// the key in any case and through aliases. key and val are the nodes as
// written: val may be an alias or a non-scalar, which callers must handle.
func walkUses(n *yaml.Node, fn func(key, val *yaml.Node)) {
	walkMappings(n, func(m *yaml.Node) {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if k := resolveAlias(m.Content[i]); k != nil && k.Kind == yaml.ScalarNode && strings.EqualFold(k.Value, "uses") {
				fn(m.Content[i], m.Content[i+1])
			}
		}
	})
}

// hasDockerScheme reports whether ref names a docker:// image, with the
// scheme in any case: a mixed-case scheme is checked (and fails), not
// skipped.
func hasDockerScheme(ref string) bool {
	return len(ref) >= len("docker://") && strings.EqualFold(ref[:len("docker://")], "docker://")
}

var (
	pinnedUses = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(/[A-Za-z0-9_./-]+)?@[0-9a-f]{40}$`)
	tagComment = regexp.MustCompile(`^#\s*v\d`)
	localRef   = regexp.MustCompile(`^\./`)
	// docker://<image>[:tag]@sha256:<64 hex>; the digest fixes the bytes
	// that run, a tag alone can be repushed.
	dockerDigest = regexp.MustCompile(`^docker://[^@\s]+@sha256:[0-9a-f]{64}$`)
)

// actionFiles returns every action definition (action.yml or action.yaml)
// anywhere under root: composite and docker actions run with the caller's
// token just like workflow steps, wherever in the repository they live.
// .git, node_modules and testdata directories (fixtures, such as the ones
// these tests use) are skipped; a workflow that points uses: at a skipped
// path is reported, because only scanned definitions count as local actions.
func actionFiles(t *testing.T, root string) []string {
	t.Helper()
	dir := root
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != dir {
			switch d.Name() {
			case ".git", "node_modules", "testdata":
				return filepath.SkipDir
			}
		}
		if !d.IsDir() && (d.Name() == "action.yml" || d.Name() == "action.yaml") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", dir, err)
	}
	sort.Strings(files)
	return files
}

// usesProblem reports why an action or image reference fails the pin rule,
// or "" if it passes. key/val (as written) carry the trailing tag comment,
// if any; for an alias, the anchored value's own comment also counts.
func usesProblem(ref string, key, val *yaml.Node) string {
	if localRef.MatchString(ref) {
		return ""
	}
	if hasDockerScheme(ref) {
		if !dockerDigest.MatchString(ref) {
			return "is a docker:// image not pinned by @sha256 digest"
		}
		return ""
	}
	if !pinnedUses.MatchString(ref) {
		return "is not pinned to a 40-character commit SHA"
	}
	comment := strings.TrimSpace(val.LineComment)
	if comment == "" && key != nil {
		comment = strings.TrimSpace(key.LineComment)
	}
	if comment == "" {
		if r := resolveAlias(val); r != nil {
			comment = strings.TrimSpace(r.LineComment)
		}
	}
	if !tagComment.MatchString(comment) {
		return "has no trailing '# vX' tag comment (got " + strconv.Quote(comment) + ")"
	}
	return ""
}

// localRefProblem reports why a local uses: reference (./path) is not
// covered by the pin check, or "" if it names a scanned file: a workflow in
// files, or a directory holding a scanned action.yml / action.yaml. A path
// that does not exist in the repository (filled in at run time, for example
// by a checkout of another repository) would run code nobody checked.
func localRefProblem(ref string, scanned map[string]bool) string {
	p := path.Clean(strings.TrimPrefix(ref, "./"))
	if p == ".." || strings.HasPrefix(p, "../") {
		return "points outside the repository"
	}
	dir := p + "/"
	if p == "." {
		dir = ""
	}
	if scanned[p] || scanned[dir+"action.yml"] || scanned[dir+"action.yaml"] {
		return ""
	}
	return "is a local action or workflow the pin check did not scan (no action.yml / action.yaml or workflow file at that path in the repository)"
}

// pinProblems checks every uses: reference in files, plus runs.image in
// action definitions, and returns one "path:line: ..." line per violation,
// with path relative to root, and how many external references it checked.
// Aliases are resolved, keys are matched in any case (and a key the rule
// reads that is not written in lowercase is itself a violation), and local
// references must name one of files.
func pinProblems(t *testing.T, root string, files []string) (problems []string, checked int) {
	t.Helper()
	relOf := func(f string) string {
		rel, err := filepath.Rel(root, f)
		if err != nil {
			rel = f
		}
		return filepath.ToSlash(rel)
	}
	scanned := map[string]bool{}
	for _, f := range files {
		scanned[relOf(f)] = true
	}
	for _, f := range files {
		rel := relOf(f)
		add := func(line int, msg string) {
			problems = append(problems, rel+":"+strconv.Itoa(line)+": "+msg)
		}
		check := func(key, val *yaml.Node) {
			v := resolveAlias(val)
			if v == nil || v.Kind != yaml.ScalarNode {
				checked++
				add(val.Line, "the "+strconv.Quote(resolveAlias(key).Value)+" value is not a plain string")
				return
			}
			ref := v.Value
			if localRef.MatchString(ref) {
				// A workflow or action in this repository.
				if p := localRefProblem(ref, scanned); p != "" {
					add(val.Line, strconv.Quote(ref)+" "+p)
				}
				return
			}
			checked++
			if p := usesProblem(ref, key, val); p != "" {
				add(val.Line, strconv.Quote(ref)+" "+p)
			}
		}
		// A key the rule reads, written in another case, is a violation.
		keyCase := func(key *yaml.Node, want string) {
			if k := resolveAlias(key); k != nil && k.Value != want {
				add(key.Line, "key "+strconv.Quote(k.Value)+" must be written "+strconv.Quote(want))
			}
		}
		docs := parseYAMLDocs(t, f)
		if len(docs) > 1 {
			add(docs[1].Line, "more than one YAML document; GitHub reads only one")
		}
		for _, doc := range docs {
			// uses: is read in any mapping (walkUses), so its case is too.
			walkUses(doc, func(key, val *yaml.Node) {
				keyCase(key, "uses")
				check(key, val)
			})
			// A docker action's image: docker://... is pulled like uses:
			// docker://. Every runs and image key counts: duplicates and
			// ones brought in through <<: merge keys too.
			for _, runs := range mapEntriesFold(doc, "runs") {
				keyCase(runs[0], "runs")
				for _, img := range mapEntriesFold(runs[1], "image") {
					keyCase(img[0], "image")
					if r := resolveAlias(img[1]); r == nil || r.Kind != yaml.ScalarNode || hasDockerScheme(r.Value) {
						check(img[0], img[1])
					}
				}
			}
		}
	}
	return problems, checked
}

// repoPinnedFiles is every file the pin rule covers in this repository.
func repoPinnedFiles(t *testing.T) []string {
	return append(workflowFiles(t), actionFiles(t, "..")...)
}

func TestWorkflowActionsArePinnedToCommitSHA(t *testing.T) {
	problems, checked := pinProblems(t, "..", repoPinnedFiles(t))
	for _, p := range problems {
		t.Error(p)
	}
	if checked == 0 {
		t.Fatal("found no external uses: lines; the walker is broken")
	}
}

const hardeningFixtures = "testdata/workflow-hardening"

func fixtureFiles(t *testing.T, name string) (root string, workflows, actions []string) {
	t.Helper()
	root = filepath.Join(hardeningFixtures, name)
	workflows, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("fixture %s has no workflows (%v)", name, err)
	}
	return root, workflows, actionFiles(t, root)
}

// In the bad fixture, where every action definition lives under .github,
// each one is found at any depth, outside .github/actions too.
func TestActionDefinitionsAreFound(t *testing.T) {
	root, _, got := fixtureFiles(t, "bad")
	var rel []string
	for _, f := range got {
		r, _ := filepath.Rel(root, f)
		rel = append(rel, filepath.ToSlash(r))
	}
	want := []string{
		".github/actions/composite-yml/action.yml",
		".github/actions/docker-image/action.yml",
		".github/actions/nested/deep/action.yaml",
		".github/other/action.yml",
	}
	if strings.Join(rel, "\n") != strings.Join(want, "\n") {
		t.Errorf("action definitions found:\n%s\nwant:\n%s", strings.Join(rel, "\n"), strings.Join(want, "\n"))
	}
}

// assertProblems checks that problems has exactly one line per want entry
// ("path:line" prefix plus a fragment of the message).
func assertProblems(t *testing.T, problems []string, want [][2]string) {
	t.Helper()
	used := make([]bool, len(problems))
	for _, w := range want {
		found := false
		for i, p := range problems {
			if !used[i] && strings.HasPrefix(p, w[0]+": ") && strings.Contains(p, w[1]) {
				used[i], found = true, true
				break
			}
		}
		if !found {
			t.Errorf("no problem reported for %s (%s); got:\n%s", w[0], w[1], strings.Join(problems, "\n"))
		}
	}
	for i, p := range problems {
		if !used[i] {
			t.Errorf("unexpected problem: %s", p)
		}
	}
}

// Composite actions are held to the same pin rule as workflows.
func TestCompositeActionPinsAreChecked(t *testing.T) {
	root, _, actions := fixtureFiles(t, "bad")
	problems, _ := pinProblems(t, root, actions)
	assertProblems(t, problems, [][2]string{
		{".github/actions/composite-yml/action.yml:6", "actions/setup-go@v7\" is not pinned"},
		{".github/actions/nested/deep/action.yaml:6", "actions/upload-artifact@main\" is not pinned"},
		{".github/actions/nested/deep/action.yaml:7", "tag comment"},
		{".github/actions/docker-image/action.yml:5", "docker://alpine:3.20\" is a docker:// image not pinned"},
		{".github/other/action.yml:6", "docker://ghcr.io/example/tool:latest\" is a docker:// image not pinned"},
		{".github/other/action.yml:7", "some-org/some-action@v1\" is not pinned"},
	})

	goodRoot, _, goodActions := fixtureFiles(t, "good")
	if len(goodActions) != 2 {
		t.Fatalf("good fixture: found %d action definitions, want 2: %v", len(goodActions), goodActions)
	}
	if problems, checked := pinProblems(t, goodRoot, goodActions); len(problems) != 0 || checked != 4 {
		t.Errorf("good fixture actions: checked %d refs (want 4), problems:\n%s", checked, strings.Join(problems, "\n"))
	}
}

// docker:// references (uses: and a docker action's runs.image) must name
// an image by @sha256 digest; a tag or a bare name can be repushed.
func TestDockerReferencesRequireDigest(t *testing.T) {
	root, workflows, _ := fixtureFiles(t, "bad")
	problems, _ := pinProblems(t, root, workflows)
	const msg = "is a docker:// image not pinned by @sha256 digest"
	assertProblems(t, problems, [][2]string{
		{".github/workflows/ci.yml:9", "docker://alpine\" " + msg},
		{".github/workflows/ci.yml:10", "docker://alpine:3.20\" " + msg},
		{".github/workflows/ci.yml:11", "docker://alpine@sha256:abc123\" " + msg},
		{".github/workflows/ci.yml:12", "@sha512:"},
	})

	goodRoot, goodWorkflows, goodActions := fixtureFiles(t, "good")
	problems, checked := pinProblems(t, goodRoot, append(goodWorkflows, goodActions...))
	if len(problems) != 0 {
		t.Errorf("digest-pinned docker:// references were rejected:\n%s", strings.Join(problems, "\n"))
	}
	if checked != 6 {
		t.Errorf("good fixture: checked %d external refs, want 6 (3 docker:// digests, 1 runs.image, 2 SHA pins)", checked)
	}
}

// topLevelPermissionsProblem reports why a workflow fails the permissions
// rule, or "" if it passes. Every workflow states its token permissions at
// the top level, so a job added later inherits a stated grant instead of the
// repository default; job-level blocks alone do not satisfy the rule.
func topLevelPermissionsProblem(root *yaml.Node) string {
	if mapGet(root, "permissions") == nil {
		return "no top-level permissions block"
	}
	return ""
}

func TestWorkflowsDeclarePermissions(t *testing.T) {
	for _, f := range workflowFiles(t) {
		if p := topLevelPermissionsProblem(parseWorkflowNode(t, f)); p != "" {
			t.Errorf("%s: %s", filepath.Base(f), p)
		}
	}
}

// The rule must reject a workflow that sets permissions only per job.
func TestWorkflowPermissionsRuleRequiresTopLevelBlock(t *testing.T) {
	parse := func(src string) *yaml.Node {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Content[0]
	}
	jobsOnly := parse("on: push\njobs:\n  a:\n    runs-on: ubuntu-latest\n    permissions:\n      contents: read\n    steps:\n      - run: true\n")
	if topLevelPermissionsProblem(jobsOnly) == "" {
		t.Error("a workflow with job-level permissions only was accepted; it must declare a top-level block")
	}
	topLevel := parse("on: push\npermissions:\n  contents: read\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - run: true\n")
	if p := topLevelPermissionsProblem(topLevel); p != "" {
		t.Errorf("a workflow with top-level permissions was rejected: %s", p)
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

// pinUse is one SHA-pinned external uses: reference.
type pinUse struct {
	repo, sha, tag, comment, where string
}

// actionRepoKey is the key two uses: references share when they name the
// same action repository, in any case.
func actionRepoKey(owner, repo string) string {
	// GitHub resolves owner/repo in any case.
	return strings.ToLower(owner + "/" + repo)
}

// pinnedUsesIn returns every SHA-pinned external uses: reference in files.
// Local and unpinned references are left to
// TestWorkflowActionsArePinnedToCommitSHA, which reports them.
func pinnedUsesIn(t *testing.T, files []string) []pinUse {
	t.Helper()
	var uses []pinUse
	for _, f := range files {
		walkUses(parseWorkflowNode(t, f), func(key, val *yaml.Node) {
			v := resolveAlias(val)
			if v == nil || v.Kind != yaml.ScalarNode || localRef.MatchString(v.Value) || !pinnedUses.MatchString(v.Value) {
				return
			}
			ref := v.Value
			at := strings.LastIndex(ref, "@")
			parts := strings.SplitN(ref[:at], "/", 3)
			comment := strings.TrimSpace(val.LineComment)
			if comment == "" {
				comment = strings.TrimSpace(key.LineComment)
			}
			tag := ""
			if fields := strings.Fields(strings.TrimPrefix(comment, "#")); len(fields) > 0 {
				tag = fields[0]
			}
			uses = append(uses, pinUse{
				repo:    actionRepoKey(parts[0], parts[1]),
				sha:     ref[at+1:],
				tag:     tag,
				comment: comment,
				where:   filepath.Base(f) + ":" + strconv.Itoa(val.Line),
			})
		})
	}
	return uses
}

// tagPinProblems reports an action and tag comment pinned to two different
// SHAs, which means one of the comments is stale.
func tagPinProblems(uses []pinUse) []string {
	var problems []string
	seen := map[string]pinUse{} // "owner/repo@tag" -> first pin
	for _, p := range uses {
		if p.tag == "" {
			continue
		}
		k := p.repo + "@" + p.tag
		if prev, ok := seen[k]; !ok {
			seen[k] = p
		} else if prev.sha != p.sha {
			problems = append(problems, k+" is pinned to "+prev.sha+" at "+prev.where+" but to "+p.sha+" at "+p.where+"; one tag comment is stale")
		}
	}
	return problems
}

// onePinProblems reports an action pinned to two different SHAs anywhere,
// whatever tag comments they carry.
func onePinProblems(uses []pinUse) []string {
	var problems []string
	seen := map[string]pinUse{} // "owner/repo" -> first pin
	for _, p := range uses {
		if prev, ok := seen[p.repo]; !ok {
			seen[p.repo] = p
		} else if prev.sha != p.sha {
			problems = append(problems, p.repo+" is pinned to "+prev.sha+" ("+prev.comment+") at "+prev.where+" but to "+p.sha+" ("+p.comment+") at "+p.where+"; pin every use to one commit")
		}
	}
	return problems
}

// Each tag comment names one commit: the same action and tag must not be
// pinned to two different SHAs, which would mean one of the comments is
// stale (a moving major tag like v7 relabelled on an old v7.0.0 pin).
func TestWorkflowPinTagCommentsAreConsistent(t *testing.T) {
	uses := pinnedUsesIn(t, repoPinnedFiles(t))
	for _, p := range tagPinProblems(uses) {
		t.Error(p)
	}
	tagged := 0
	for _, u := range uses {
		if u.tag != "" {
			tagged++
		}
	}
	if tagged == 0 {
		t.Fatal("found no tagged pins; the walker is broken")
	}
}

// GitHub resolves owner/repo in uses: in any case, so Actions/Checkout is
// the same action as actions/checkout and a second pin of it must be seen.
func TestOnePinChecksIgnoreOwnerRepoCase(t *testing.T) {
	_, workflows, _ := fixtureFiles(t, "pins")
	uses := pinnedUsesIn(t, workflows)
	if len(uses) != 4 {
		t.Fatalf("pins fixture: found %d pinned uses, want 4", len(uses))
	}
	for name, got := range map[string][]string{
		"one pin per action": onePinProblems(uses),
		"one pin per tag":    tagPinProblems(uses),
	} {
		if len(got) != 1 || !strings.Contains(got[0], "ci.yml:8") || !strings.Contains(got[0], "ci.yml:9") {
			t.Errorf("%s: want one problem naming ci.yml:8 and ci.yml:9 (actions/checkout vs Actions/Checkout), got:\n%s", name, strings.Join(got, "\n"))
		}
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

// goChangesStep returns the run script of the go-test.yml step that decides
// whether a PR runs the Go suite (the required check).
func goChangesStep(t *testing.T) string {
	t.Helper()
	root := parseWorkflowNode(t, filepath.Join("..", ".github", "workflows", "go-test.yml"))
	steps := mapGet(mapGet(mapGet(root, "jobs"), "changes"), "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		t.Fatal("go-test.yml has no changes job with steps")
	}
	for _, s := range steps.Content {
		if id := mapGet(s, "id"); id != nil && id.Value == "gochanges" {
			if run := mapGet(s, "run"); run != nil {
				return run.Value
			}
		}
	}
	t.Fatal("go-test.yml changes job has no gochanges step")
	return ""
}

// runGoChanges runs the gochanges step as a PR run would, in a git repo
// whose PR commit touches changed, and returns its go= output.
func runGoChanges(t *testing.T, script, changed string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	full := filepath.Join(repo, filepath.FromSlash(changed))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "change")

	script = strings.ReplaceAll(script, "${{ github.event_name }}", "pull_request")
	script = strings.ReplaceAll(script, "${{ github.event.pull_request.base.sha }}", base)
	if strings.Contains(script, "${{") {
		t.Fatalf("gochanges step uses an expression this test does not substitute:\n%s", script)
	}
	outFile := filepath.Join(dir, "output")
	cmd := exec.Command("bash", "-e", "-c", script)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"), "GITHUB_OUTPUT="+outFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gochanges step failed: %v\n%s", err, out)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "go="); ok {
			return v
		}
	}
	t.Fatalf("gochanges step wrote no go= output: %q", data)
	return ""
}

// A PR that changes only a workflow or dependabot.yml must still run the Go
// suite, because the workflow hardening tests above live in it.
func TestGoTestGateRunsForWorkflowOnlyChanges(t *testing.T) {
	script := goChangesStep(t)
	changed := []string{".github/dependabot.yml"}
	for _, f := range workflowFiles(t) {
		changed = append(changed, ".github/workflows/"+filepath.Base(f))
	}
	// Names git quotes in plain --name-only output (non-ASCII, a double
	// quote, a backslash) must match too.
	changed = append(changed, ".github/workflows/new-workflow.yml",
		".github/workflows/\u00e9.yml", `.github/workflows/q"x.yml`, `.github/workflows/back\slash.yml`)
	for _, c := range changed {
		if got := runGoChanges(t, script, c); got != "true" {
			t.Errorf("a PR changing only %s gets go=%s; the workflow hardening tests would not run", c, got)
		}
	}
	if got := runGoChanges(t, script, "docs/README.md"); got != "false" {
		t.Errorf("a docs-only PR gets go=%s, want false (control)", got)
	}

	// The push trigger's paths filter must cover the same files.
	root := parseWorkflowNode(t, filepath.Join("..", ".github", "workflows", "go-test.yml"))
	paths := mapGet(mapGet(mapGet(root, "on"), "push"), "paths")
	if paths == nil || paths.Kind != yaml.SequenceNode {
		t.Fatal("go-test.yml push trigger has no paths list")
	}
	covered := func(file string) bool {
		for _, p := range paths.Content {
			if p.Value == file {
				return true
			}
			if prefix, ok := strings.CutSuffix(p.Value, "/**"); ok && strings.HasPrefix(file, prefix+"/") {
				return true
			}
		}
		return false
	}
	for _, c := range changed {
		if !covered(c) {
			t.Errorf("go-test.yml push paths do not cover %s", c)
		}
	}
}

// The pin check must not be sidestepped by how the YAML is written: a uses:
// value given through an alias, a uses/runs/image key in another case, a
// local action that lives outside .github, or a local reference to a path
// the check never scanned (for example a directory filled in at run time).
func TestPinWalkerCannotBeBypassed(t *testing.T) {
	root, workflows, actions := fixtureFiles(t, "bypass")
	problems, _ := pinProblems(t, root, append(workflows, actions...))
	assertProblems(t, problems, [][2]string{
		{".github/workflows/ci.yml:12", "actions/checkout@v7\" is not pinned"},
		{".github/workflows/ci.yml:13", "key \"Uses\""},
		{".github/workflows/ci.yml:14", "key \"USES\""},
		{".github/workflows/ci.yml:14", "actions/cache@main\" is not pinned"},
		{".github/workflows/ci.yml:15", "actions/upload-artifact@v7\" is not pinned"},
		{".github/workflows/ci.yml:17", "./ext/fetched\" is a local action or workflow the pin check did not scan"},
		{".github/workflows/ci.yml:19", "tag comment"},
		{"tools/local-action/action.yml:6", "some-org/some-action@v2\" is not pinned"},
		{"tools/docker-action/action.yaml:3", "key \"Runs\""},
		{"tools/docker-action/action.yaml:5", "key \"Image\""},
		{"tools/docker-action/action.yaml:5", "docker://alpine:3.20\" is a docker:// image not pinned"},
		// A second YAML document is an error, and its uses: are still checked.
		{".github/workflows/two-docs.yml:6", "more than one YAML document"},
		{".github/workflows/two-docs.yml:10", "actions/checkout@v7\" is not pinned"},
		// runs and runs.image through <<: merge keys, a duplicate image key,
		// and a docker scheme not written in lowercase.
		{"tools/merged-runs/action.yml:6", "docker://alpine:3.20\" is a docker:// image not pinned"},
		{"tools/merged-image/action.yml:4", "docker://alpine:3.21\" is a docker:// image not pinned"},
		{"tools/duplicate-image/action.yml:6", "docker://alpine:3.22\" is a docker:// image not pinned"},
		{"tools/mixed-scheme/action.yml:5", "Docker://alpine:latest\" is a docker:// image not pinned"},
	})
}

// Action definitions are found anywhere in the repository, not only under
// .github: a workflow can run ./tools/<x> as a local action.
func TestActionDefinitionsAreFoundOutsideGithub(t *testing.T) {
	root, _, got := fixtureFiles(t, "bypass")
	var rel []string
	for _, f := range got {
		r, _ := filepath.Rel(root, f)
		rel = append(rel, filepath.ToSlash(r))
	}
	want := []string{
		"tools/docker-action/action.yaml",
		"tools/duplicate-image/action.yml",
		"tools/local-action/action.yml",
		"tools/merged-image/action.yml",
		"tools/merged-runs/action.yml",
		"tools/mixed-scheme/action.yml",
	}
	if strings.Join(rel, "\n") != strings.Join(want, "\n") {
		t.Errorf("action definitions found:\n%s\nwant:\n%s", strings.Join(rel, "\n"), strings.Join(want, "\n"))
	}
}

// Every use of an action is pinned to the same commit across the repository,
// whatever tag comment it carries, so one workflow cannot lag behind on an
// older release of an action the others have moved off.
func TestWorkflowActionsUseOnePinPerAction(t *testing.T) {
	uses := pinnedUsesIn(t, repoPinnedFiles(t))
	for _, p := range onePinProblems(uses) {
		t.Error(p)
	}
	if len(uses) == 0 {
		t.Fatal("found no pinned actions; the walker is broken")
	}
}

// globCovers reports whether a GitHub paths filter entry matches file, for
// the pattern shapes go-test.yml uses: an exact path, "dir/**" and "**/name".
func globCovers(pattern, file string) bool {
	if pattern == file {
		return true
	}
	if prefix, ok := strings.CutSuffix(pattern, "/**"); ok && strings.HasPrefix(file, prefix+"/") {
		return true
	}
	if name, ok := strings.CutPrefix(pattern, "**/"); ok && !strings.ContainsAny(name, "*?[") {
		return file == name || strings.HasSuffix(file, "/"+name)
	}
	return false
}

// A PR or push that changes only an action definition (composite or docker
// action under .github/actions, or an action.yml / action.yaml elsewhere)
// must run the Go suite, where the pin check for those files lives.
func TestGoTestGateRunsForActionOnlyChanges(t *testing.T) {
	script := goChangesStep(t)
	changed := []string{
		".github/actions/setup/action.yml",
		".github/actions/setup/action.yaml",
		".github/actions/setup/entrypoint.sh",
		".github/actions/nested/deep/action.yaml",
		"tools/local-action/action.yml",
		"action.yaml",
		// Names git quotes in plain --name-only output.
		"tools/\u00e9/action.yml",
		".github/actions/\u00e9/action.yml",
		".github/actions/\u00e9/entrypoint.sh",
		`tools/q"x/action.yml`,
		`tools/back\slash/action.yaml`,
	}
	for _, c := range changed {
		if got := runGoChanges(t, script, c); got != "true" {
			t.Errorf("a PR changing only %s gets go=%s; the action pin check would not run", c, got)
		}
	}
	for _, c := range []string{"docs/action.yml.md", "docs/README.md", "docs/\u00e9.md", `docs/q"x.md`} {
		if got := runGoChanges(t, script, c); got != "false" {
			t.Errorf("a PR changing only %s gets go=%s, want false (control)", c, got)
		}
	}

	root := parseWorkflowNode(t, filepath.Join("..", ".github", "workflows", "go-test.yml"))
	paths := mapGet(mapGet(mapGet(root, "on"), "push"), "paths")
	if paths == nil || paths.Kind != yaml.SequenceNode {
		t.Fatal("go-test.yml push trigger has no paths list")
	}
	for _, c := range changed {
		covered := false
		for _, p := range paths.Content {
			if globCovers(p.Value, c) {
				covered = true
				break
			}
		}
		if !covered {
			t.Errorf("go-test.yml push paths do not cover %s", c)
		}
	}
}

// The release job builds, signs and publishes. It must run in the 'release'
// environment, which the repository limits to v* tags and holds for the
// owner's approval; without the key the job runs with no approval at all.
func TestReleaseJobRunsInReleaseEnvironment(t *testing.T) {
	root := parseWorkflowNode(t, filepath.Join("..", ".github", "workflows", "release.yml"))
	job := mapGet(mapGet(root, "jobs"), "release")
	if job == nil {
		t.Fatal("release.yml has no release job")
	}
	env := mapGet(job, "environment")
	if env != nil && env.Kind == yaml.MappingNode {
		env = mapGet(env, "name")
	}
	if env == nil || env.Kind != yaml.ScalarNode || env.Value != "release" {
		t.Fatal("release.yml release job must declare `environment: release` so a publish waits for the owner's approval")
	}
}
