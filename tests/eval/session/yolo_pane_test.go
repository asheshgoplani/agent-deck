//go:build eval_smoke

package session_test

// TestEval_YoloPane_NamespaceContainment is the behavioral guard for
// WO-DECK-SEPARATE-USER-PLAN-01: the "yolo" pane must run its payload as a
// SEPARATE OS user, inside a private PID namespace, under an init (dumb-init)
// as pid 1, so that an in-namespace `kill(-1)` cleanly contains the payload's
// own children, and so that `session stop` tears the whole sandbox down with
// nothing left owned by the yolo user.
//
// Pure Go unit tests cannot express any of this — it is kernel namespace state,
// real tmux panes, and real processes owned by another uid. So this is an
// integration-style eval: it drives the real agent-deck binary through
// `add` + `session start` on a CUSTOM [tools.yolo-canary] tool whose command is
// a sandbox wrapper, exactly as lifecycle_test.go drives real tmux. The payload
// is a hermetic STUB (a tiny Python guard the test writes), not real codex/zeus,
// so the case needs no network.
//
// The guard proves containment, not a refusal (the lab design):
//
//	import os,signal,sys,time
//	c=open("/proc/1/comm").read().strip(); n=sum(p.isdigit() for p in os.listdir("/proc"))
//	if not (c=="dumb-init" and n<30): REFUSED
//	pid=os.fork(); child execs `sleep 300`
//	os.kill(-1, SIGKILL); waitpid(pid, WNOHANG)
//	child_result = killed iff WIFSIGNALED(st) and WTERMSIG(st)==SIGKILL
//
// Why the fork + waitpid (kept verbatim from the WO): a bare os.kill(-1) with no
// sibling raises ESRCH, because kill(-1) excludes pid 1 AND the caller — so with
// only pid 1 (dumb-init) and the guard itself present there is nothing to kill.
// And kill(pid,0) reads a SIGKILLed-but-unreaped child as "alive" (it is a
// zombie). So the guard MUST fork a sacrificial in-namespace sibling and confirm
// its death via waitpid + WIFSIGNALED==SIGKILL, not via a liveness probe.
//
// pid 1 is a COPY of the real bash binary renamed to "dumb-init": /proc/1/comm
// is the basename of the executed binary, so a hard copy named dumb-init reads
// "dumb-init" there. A bash *script* named dumb-init would read the interpreter
// ("bash"), and `exec -a dumb-init` only rewrites argv[0], not comm — hence the
// copy. This stub pid 1 does NOT forward signals or call setsid the way real
// dumb-init does; assertion (d) therefore exercises bwrap's --die-with-parent
// pdeathsig path, not dumb-init's own signal forwarding.

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

// yoloGuardSource is the in-sandbox payload. It is written verbatim (no
// fmt.Sprintf), so its Python %-format specifiers survive. It prints one
// key=value line per fact the host asserts on, then the containment verdict.
const yoloGuardSource = `import os,signal,sys,time
c=open("/proc/1/comm").read().strip(); n=sum(p.isdigit() for p in os.listdir("/proc"))
print("pid1comm=%s"%c,flush=True)
print("procs=%d"%n,flush=True)
print("nspid=%s"%os.readlink("/proc/self/ns/pid"),flush=True)
if not (c=="dumb-init" and n<30): sys.stderr.write("REFUSED\n"); sys.exit(1)
pid=os.fork()
if pid==0: os.execvp("sleep",["sleep","300"])
time.sleep(0.3); print("FIRED child=%d"%pid,flush=True)
os.kill(-1, signal.SIGKILL); time.sleep(0.3)
wpid,st=os.waitpid(pid, os.WNOHANG)
res="killed" if (wpid==pid and os.WIFSIGNALED(st) and os.WTERMSIG(st)==signal.SIGKILL) else ("alive" if wpid==0 else "other")
print("child_result=%s"%res,flush=True); sys.exit(0 if res=="killed" else 2)
`

// yoloInitTemplate runs as pid 1 (the dumb-init bash copy reads it as a script).
// After the guard proves containment, pid 1 becomes a long-lived marker carrying
// the canary in argv[0], so the pane stays up with a yolo-owned process to prove
// (d) against. The marker is pid 1 of the namespace; it ignores SIGHUP/SIGTERM
// by default, which is exactly why teardown must come from --die-with-parent.
// %q=guard.py path, %q=canary.
const yoloInitTemplate = `#!/usr/bin/env bash
python3 %q
echo "GUARD_EXIT=$?"
exec -a %q sleep 120
`

// yoloWrapperTemplate is the custom tool's command. agent-deck runs it in a tmux
// pane as the test user; the redirect (done before sudo) keeps the result fd
// open across the uid switch, so the sandbox's stdout lands in a host file the
// test reads. --die-with-parent makes bwrap (and the collapsing pid namespace)
// die when its parent dies — the teardown path for a pid-1 marker that ignores
// tty-hangup signals. %q=result path, %s=yolo user, %q=dumb-init copy, %q=init.sh.
const yoloWrapperTemplate = `#!/usr/bin/env bash
set -u
exec > %q 2>&1
exec sudo -n -u %s -- bwrap --die-with-parent --unshare-pid --as-pid-1 --ro-bind / / --dev /dev --proc /proc -- %q %q
`

func TestEval_YoloPane_NamespaceContainment(t *testing.T) {
	yoloUser := os.Getenv("DECK_YOLO_USER")
	if yoloUser == "" {
		t.Skip("DECK_YOLO_USER not set; this eval runs only on a box provisioned with a separate yolo user (Layer A/B)")
	}
	// Skip where the kernel/tools simply are not present. sudo is deliberately
	// NOT a skip: a box that opted in (DECK_YOLO_USER set) but cannot drop to
	// the yolo user is a FAILURE below, not a green-without-testing skip.
	for _, bin := range []string{"bwrap", "tmux", "python3"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH; yolo-pane eval needs bwrap + tmux + python3", bin)
		}
	}

	yu, err := user.Lookup(yoloUser)
	if err != nil {
		t.Fatalf("DECK_YOLO_USER=%q does not resolve to a user: %v", yoloUser, err)
	}

	// Probe the real privilege path with the real command shape — sudoers may
	// whitelist only bwrap. A failure here is fatal with remediation text, so the
	// one box that enabled this can never go green without exercising the sandbox.
	if out, perr := exec.Command("sudo", "-n", "-u", yoloUser, "bwrap", "--version").CombinedOutput(); perr != nil {
		t.Fatalf("`sudo -n -u %s bwrap --version` failed: %v\n%s\n"+
			"DECK_YOLO_USER is set but the controller (%s) cannot launch bwrap as that user.\n"+
			"Provision passwordless sudo, e.g.:\n"+
			"  %s ALL=(%s) NOPASSWD: /usr/bin/bwrap, /usr/bin/pkill",
			yoloUser, perr, string(out), yoloCurrentUser(), yoloCurrentUser(), yoloUser)
	}

	sb := harness.NewSandbox(t)
	sb.InstallTmuxShim(t)

	// The yolo user must exec/read dumb-init, init.sh and guard.py. They CANNOT
	// live under sb.Home: t.TempDir() (and its testing parent) are 0700, closed
	// to another uid, so bwrap would hit EACCES there even with --ro-bind / /.
	// A 0755 MkdirTemp dir is reachable cross-uid.
	toolDir, err := os.MkdirTemp("", "yolo-eval-")
	if err != nil {
		t.Fatalf("mkdir tool dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(toolDir) })
	if err := os.Chmod(toolDir, 0o755); err != nil {
		t.Fatalf("chmod tool dir 0755: %v", err)
	}

	canary := "yolocanary-" + randHex(t, 6)

	dumbInit := filepath.Join(toolDir, "dumb-init")
	yoloCopyExecutable(t, yoloMustLookPath(t, "bash"), dumbInit)

	guardPy := filepath.Join(toolDir, "guard.py")
	yoloWriteFile(t, guardPy, yoloGuardSource, 0o644)

	initSh := filepath.Join(toolDir, "init.sh")
	yoloWriteFile(t, initSh, fmt.Sprintf(yoloInitTemplate, guardPy, canary), 0o755)

	// The result file is opened by the wrapper as the test user before sudo, so
	// it may stay under sb.Home.
	resultPath := filepath.Join(sb.Home, "yolo-result.txt")

	wrapper := filepath.Join(toolDir, "wrapper.sh")
	yoloWriteFile(t, wrapper, fmt.Sprintf(yoloWrapperTemplate, resultPath, yoloUser, dumbInit, initSh), 0o755)

	// Custom [tools.yolo-canary] whose command is the wrapper. `add -c yolo-canary`
	// resolves through MatchTool -> GetToolDef("yolo-canary").Command
	// (cmd/agent-deck resolveSessionCommand / internal/session toolregistry).
	configDir := filepath.Join(sb.Home, ".config", "agent-deck")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	config := fmt.Sprintf("[tools.yolo-canary]\ncommand = %q\n", wrapper)
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}

	workDir := filepath.Join(sb.Home, "project")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}

	// Best-effort leak reaping: a failed run can leave yolo-owned processes the
	// test user cannot signal. Registered before session stop so it runs after it.
	t.Cleanup(func() { _ = exec.Command("sudo", "-n", "-u", yoloUser, "pkill", "-f", canary).Run() })

	runBin(t, sb, "add", "-c", "yolo-canary", "-t", "yolopane", "-g", "evalgrp", workDir)
	runBin(t, sb, "session", "start", "yolopane")
	t.Cleanup(func() { _, _ = runBinTry(sb, "session", "stop", "yolopane") })

	// Wait for the guard to finish. It prints GUARD_EXIT= last. sudo >= 1.9.14
	// defaults to use_pty, which can turn line endings into CRLF — trim \r.
	var result string
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(resultPath)
		result = string(b)
		if strings.Contains(result, "GUARD_EXIT=") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	fields := yoloParseResult(result)
	if _, ok := fields["GUARD_EXIT"]; !ok {
		t.Fatalf("sandbox guard never completed within 20s (no GUARD_EXIT line).\n"+
			"--- %s ---\n%s", resultPath, result)
	}

	// (a) pid 1 inside the pane is the init.
	if got := fields["pid1comm"]; got != "dumb-init" {
		t.Fatalf("want pid 1 inside the pane to be the init: /proc/1/comm=dumb-init, got %q.\n"+
			"If this is empty the pane did not enter a namespace with the init as pid 1.\n--- result ---\n%s", got, result)
	}

	// (c) containment FIRED and the sibling was actually SIGKILLed — containment
	// proven effective, not a refusal (procs<30 and dumb-init both held).
	if !strings.Contains(result, "FIRED child=") {
		t.Fatalf("guard refused instead of firing (no FIRED line) — the pid-1/proc-count precondition failed.\n--- result ---\n%s", result)
	}
	if got := fields["child_result"]; got != "killed" {
		t.Fatalf("want child_result=killed (in-namespace kill(-1) contained the sacrificial child), got %q.\n"+
			"\"alive\" means the child survived kill(-1); \"other\" means waitpid saw a non-SIGKILL status.\n--- result ---\n%s", got, result)
	}

	// (b) the pane ran in its OWN pid namespace: the guard's self-reported ns
	// inode differs from this test process's.
	hostNS, _ := os.Readlink("/proc/self/ns/pid")
	if gns := fields["nspid"]; gns == "" || gns == hostNS {
		t.Fatalf("want the pane's pid namespace %q to differ from the test process's %q — the pane shared the host pid namespace (no --unshare-pid).\n--- result ---\n%s",
			gns, hostNS, result)
	}

	// Host-side proof the sandbox is real, owned by the yolo user, and nested —
	// taken BEFORE stop. This is what stops (d) passing vacuously: if sudo/bwrap
	// never launched anything, "no survivor after stop" would be trivially true.
	before := yoloScanCanary(canary)
	var live *yoloProcMatch
	for i := range before {
		if before[i].effUID == yu.Uid && before[i].nspidCols >= 2 {
			live = &before[i]
			break
		}
	}
	if live == nil {
		t.Fatalf("before stop: found no %q process owned by uid %s (%s) with a nested NSpid (>=2 fields).\n"+
			"That means the sandbox did not run as the yolo user in its own namespace, so (d) below would be vacuous.\nmatches=%+v\n--- result ---\n%s",
			canary, yu.Uid, yoloUser, before, result)
	}

	// (d) `session stop` tears the whole sandbox down. The marker is pid 1 of the
	// pane's pid namespace and ignores SIGHUP/SIGTERM by default, so teardown does
	// NOT arrive as a tty-hangup signal to it. It arrives because sudo/bwrap (plain
	// host processes on the pane tty) die, after which bwrap's --die-with-parent
	// SIGKILLs the sandbox and the namespace collapses. agent-deck's own
	// ensureProcessesDead cannot help here: it runs as the test user and hits
	// EPERM on yolo-owned pids. Let the result decide empirically.
	if out, err := runBinTry(sb, "session", "stop", "yolopane"); err != nil {
		t.Fatalf("session stop yolopane failed: %v\n%s", err, out)
	}
	stopDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(stopDeadline) {
		if len(yoloScanCanary(canary)) == 0 {
			return // (d) satisfied: no sandbox process of the yolo user survives
		}
		time.Sleep(100 * time.Millisecond)
	}
	survivors := yoloScanCanary(canary)
	t.Fatalf("after `session stop`: %d %q sandbox process(es) of %s survived teardown within 5s: %+v\n"+
		"Teardown relies on sudo/bwrap dying and bwrap's --die-with-parent SIGKILLing the namespace; a survivor means the pane kill did not reach them.",
		len(survivors), canary, yoloUser, survivors)
}

// yoloProcMatch is one /proc entry whose cmdline contains the canary token.
type yoloProcMatch struct {
	pid       string
	effUID    string
	nspidCols int // fields after "NSpid:"; >=2 means nested in a child pid namespace
}

// yoloScanCanary walks /proc for processes whose cmdline contains the canary
// token, reading the world-readable cmdline/status files directly (no pgrep
// dependency, and readable across uid). Returns nil off-Linux or on any error.
func yoloScanCanary(canary string) []yoloProcMatch {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []yoloProcMatch
	for _, e := range entries {
		pid := e.Name()
		if pid == "" || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + pid + "/cmdline")
		if err != nil {
			continue
		}
		joined := strings.ReplaceAll(string(cmdline), "\x00", " ")
		if !strings.Contains(joined, canary) {
			continue
		}
		m := yoloProcMatch{pid: pid}
		if status, err := os.ReadFile("/proc/" + pid + "/status"); err == nil {
			for _, line := range strings.Split(string(status), "\n") {
				switch {
				case strings.HasPrefix(line, "Uid:"):
					if f := strings.Fields(line); len(f) >= 3 {
						m.effUID = f[2] // real, EFFECTIVE, saved, fs
					}
				case strings.HasPrefix(line, "NSpid:"):
					m.nspidCols = len(strings.Fields(line)) - 1
				}
			}
		}
		out = append(out, m)
	}
	return out
}

// yoloParseResult turns the guard's key=value lines into a map, trimming the \r
// that sudo's use_pty may append.
func yoloParseResult(s string) map[string]string {
	m := make(map[string]string)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if i := strings.IndexByte(line, '='); i > 0 {
			m[line[:i]] = line[i+1:]
		}
	}
	return m
}

func yoloCurrentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "<controller>"
}

func yoloMustLookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("%s not on PATH: %v", name, err)
	}
	return p
}

// yoloCopyExecutable copies src to dst as a 0755 executable. A hard copy (not a
// symlink or script) is required so /proc/1/comm reads the dst basename.
func yoloCopyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func yoloWriteFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
