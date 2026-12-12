// Command check-flake-gate stress-runs every Go test function added or modified
// by a PR under `-race -count=N` with zero retries (Mode 1 defect prevention).
//
// In CI (.github/workflows/flake-gate.yml) it runs in two steps, both built from
// the BASE branch tip (never from the PR):
//
//	check-flake-gate --pr N --repo owner/name --exempt-label flake-gate-exempt --run-out f   (has a read-only token; runs no PR code)
//	check-flake-gate --range base..HEAD --assume-run --count 3 --timeout 10m                 (no token; runs PR's changed tests)
//
// Local use:
//
//	check-flake-gate --range origin/main..HEAD --count 3
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Runner executes an external command and returns its stdout.
type Runner func(name string, args ...string) ([]byte, error)

func execRunner(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}

func prLabels(run Runner, repo string, pr int) ([]string, error) {
	out, err := run("gh", "pr", "view", strconv.Itoa(pr), "-R", repo, "--json", "labels")
	if err != nil {
		return nil, err
	}
	var v struct {
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("gh pr view: %w", err)
	}
	labels := make([]string, 0, len(v.Labels))
	for _, l := range v.Labels {
		labels = append(labels, l.Name)
	}
	return labels, nil
}

// exemptBy reports whether label is on the PR and was added by a maintainer
// (admin or maintain permission).
func exemptBy(run Runner, repo string, pr int, label string, labels []string) (bool, string, error) {
	on := false
	for _, l := range labels {
		on = on || l == label
	}
	if !on {
		return false, "", nil
	}
	out, err := run("gh", "api", "--paginate", fmt.Sprintf("repos/%s/issues/%d/events", repo, pr),
		"--jq", fmt.Sprintf(`.[] | select(.event == "labeled" and .label.name == %q) | .actor.login`, label))
	if err != nil {
		return false, "", fmt.Errorf("reading who added %s: %w", label, err)
	}
	lines := strings.Fields(string(out))
	if len(lines) == 0 {
		return false, label + " ignored: no labeled event found", nil
	}
	actor := lines[len(lines)-1]
	out, err = run("gh", "api", fmt.Sprintf("repos/%s/collaborators/%s/permission", repo, actor), "--jq", ".permission")
	if err != nil {
		return false, "", fmt.Errorf("reading %s's permission: %w", actor, err)
	}
	perm := strings.TrimSpace(string(out))
	if perm == "admin" || perm == "maintain" {
		return true, fmt.Sprintf("exempt: %s added by %s (%s); flake stress skipped", label, actor, perm), nil
	}
	return false, fmt.Sprintf("%s ignored: added by %s (%s), not a maintainer", label, actor, perm), nil
}

func run(args []string, stdout io.Writer, runner Runner) int {
	fs := flag.NewFlagSet("check-flake-gate", flag.ContinueOnError)
	fs.SetOutput(stdout)
	pr := fs.Int("pr", 0, "PR number (read with gh for --exempt-label)")
	repo := fs.String("repo", "asheshgoplani/agent-deck", "owner/name")
	rng := fs.String("range", "", "base..head git range")
	exemptLabel := fs.String("exempt-label", "", "with --pr: a PR label that skips the gate when a maintainer added it")
	runOut := fs.String("run-out", "", "with --pr: write yes (run stress step) or no (exempt) to this file")
	assumeRun := fs.Bool("assume-run", false, "with --range base..HEAD: skip GitHub exemption check and never call gh")
	count := fs.Int("count", 3, "number of -race iterations per changed Go test")
	timeout := fs.String("timeout", "10m", "per-package go test -timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stdout, "check-flake-gate: %v\n", err)
		return 2
	}
	writeRun := func(v string) int {
		if *runOut == "" {
			return 0
		}
		if err := os.WriteFile(*runOut, []byte(v+"\n"), 0o600); err != nil {
			return fail(err)
		}
		return 0
	}

	if *assumeRun {
		if *rng == "" || *pr != 0 {
			return fail(errors.New("--assume-run needs --range base..HEAD and no --pr"))
		}
		base, _, ok := strings.Cut(strings.Replace(*rng, "...", "..", 1), "..")
		if !ok || base == "" {
			return fail(fmt.Errorf("--range wants base..head, got %q", *rng))
		}
		okRun, err := stressRangeMode(runner, base, *count, *timeout, stdout)
		if err != nil {
			return fail(err)
		}
		if !okRun {
			return 1
		}
		return 0
	}

	if *pr > 0 && *rng == "" {
		if *exemptLabel == "" {
			return fail(errors.New("--pr mode needs --exempt-label and --run-out"))
		}
		labels, err := prLabels(runner, *repo, *pr)
		if err != nil {
			return fail(err)
		}
		exempt, line, err := exemptBy(runner, *repo, *pr, *exemptLabel, labels)
		if err != nil {
			return fail(err)
		}
		if line != "" {
			fmt.Fprintln(stdout, line)
		}
		if exempt {
			return writeRun("no")
		}
		fmt.Fprintln(stdout, "ok: flake stress required for changed Go tests")
		return writeRun("yes")
	}

	if *rng != "" && *pr == 0 {
		base, _, ok := strings.Cut(strings.Replace(*rng, "...", "..", 1), "..")
		if !ok || base == "" {
			return fail(fmt.Errorf("--range wants base..head, got %q", *rng))
		}
		okRun, err := stressRangeMode(runner, base, *count, *timeout, stdout)
		if err != nil {
			return fail(err)
		}
		if !okRun {
			return 1
		}
		return 0
	}

	return fail(errors.New("give either --pr N --exempt-label L --run-out F or --range base..head"))
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, execRunner))
}
