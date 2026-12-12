package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The real ps reader, not the stub every other devin test uses: the test
// process itself must come back with its executable name and command line,
// and a PID that has exited must be absent.
func TestDevinProcesses_RealPS(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps on this host")
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Skipf("cannot run true: %v", err)
	}
	self := os.Getpid()
	procs := devinProcesses([]int{self, gone.Process.Pid})

	p, ok := procs[self]
	if !ok {
		t.Fatalf("devinProcesses did not report the test process %d: %+v", self, procs)
	}
	exe := filepath.Base(os.Args[0])
	// ucomm is the executable name, which Linux truncates to 15 bytes.
	if p.comm == "" || !strings.HasPrefix(exe, p.comm) {
		t.Errorf("comm = %q, want a prefix of the test binary name %q", p.comm, exe)
	}
	if !strings.Contains(p.args, exe) {
		t.Errorf("args = %q, want it to contain the test binary name %q", p.args, exe)
	}
	if isDevinProcess(p) {
		t.Errorf("the test process %+v reads as a devin process", p)
	}
	if dead, ok := procs[gone.Process.Pid]; ok {
		t.Errorf("an exited PID came back as %+v", dead)
	}
}

// One line in the shape ps printed for a real Devin CLI 3000.15.14 agent.
func TestParseDevinProcesses(t *testing.T) {
	raw := "2968400 devin           /home/u/.local/share/devin/cli/_versions/3000.15.14/bin/devin acp --process-model=in-process\n" +
		"      1 systemd         /usr/lib/systemd/systemd --system\n" +
		"garbage\n"
	procs := parseDevinProcesses(raw)
	want := devinProcess{comm: "devin", args: "/home/u/.local/share/devin/cli/_versions/3000.15.14/bin/devin acp --process-model=in-process"}
	if got := procs[2968400]; got != want {
		t.Errorf("procs[2968400] = %+v, want %+v", got, want)
	}
	if got := procs[1]; got.comm != "systemd" {
		t.Errorf("procs[1] = %+v, want comm systemd", got)
	}
	if len(procs) != 2 {
		t.Errorf("parsed %d processes, want 2: %+v", len(procs), procs)
	}
	if !isDevinInProcessAgent(procs[2968400]) {
		t.Errorf("the real agent line does not read as an in-process agent")
	}
}
