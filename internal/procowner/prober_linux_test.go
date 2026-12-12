//go:build linux

package procowner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseProcStat is where a whole class of silent misidentification lives: get
// the comm split wrong and every later field shifts, so the number compared as
// a "start time" is somebody else's field entirely.
func TestParseProcStat_CommWithSpacesAndParens(t *testing.T) {
	fields := make([]string, 0, 52)
	fields = append(fields, "S", "4242", "777", "777", "0", "-1", "4194304")
	for len(fields) < 19 {
		fields = append(fields, "0")
	}
	fields = append(fields, "987654321") // field 22: starttime
	line := "1234 (weird (name) with spaces) "
	for _, f := range fields {
		line += f + " "
	}

	info, err := parseProcStat([]byte(line))
	require.NoError(t, err)
	assert.Equal(t, 1234, info.PID)
	assert.Equal(t, "weird (name) with spaces", info.Comm)
	assert.Equal(t, 4242, info.PPID)
	assert.Equal(t, 777, info.PGID)
	assert.Equal(t, "987654321", info.StartID)
}

func TestParseProcStat_RejectsTruncatedAndMalformed(t *testing.T) {
	for name, line := range map[string]string{
		"empty":               "",
		"no parens":           "1234 sh S 1 1 1",
		"truncated":           "1234 (sh) S 1 1",
		"bad pid":             statLine("nope", "5000"),
		"non numeric start":   statLine("1234", "not-a-number"),
		"negative field slot": statLine("1234", ""),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseProcStat([]byte(line))
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrUnreadable))
		})
	}
}

// An unreadable /proc entry must be "unknown", never "gone": the difference
// decides whether a receipt is cleared or a restart is refused.
func TestLinuxProber_UnreadableEntryIsNotDeath(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "4242"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "4242", "stat"), []byte("garbage"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sys", "kernel", "random"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "sys", "kernel", "random", "boot_id"),
		[]byte("fixture-boot\n"), 0o600))

	restore := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = restore })

	p := LinuxProber{}
	_, err := p.Inspect(4242)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnreadable))
	assert.False(t, errors.Is(err, ErrNoProcess))

	// An absent entry, by contrast, is proof of death.
	_, err = p.Inspect(4243)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNoProcess))

	boot, err := p.BootID()
	require.NoError(t, err)
	assert.Equal(t, "fixture-boot", boot)
}

func TestLinuxProber_MissingBootIDIsUnreadable(t *testing.T) {
	restore := procRoot
	procRoot = t.TempDir()
	t.Cleanup(func() { procRoot = restore })

	_, err := LinuxProber{}.BootID()
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnreadable))
}

// The end-to-end reality check: claim a receipt for a real process, verify it,
// reap it by identity, and confirm the receipt clears. Every pid this test
// creates is its own, and it kills only those.
func TestLinuxProber_RealProcessLifecycle(t *testing.T) {
	p := LinuxProber{}
	cmd := exec.Command("sleep", "30")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})

	receipt, err := Claim(p, ClaimInput{InstanceID: "inst-real", Generation: 1, PanePID: pid})
	require.NoError(t, err)
	assert.Equal(t, os.Getuid(), receipt.Leader.UID)
	assert.NotEmpty(t, receipt.Leader.StartID)

	report := Verify(p, receipt)
	require.Equal(t, VerdictOwned, report.Verdict, report.Describe())

	// A receipt with the right pid but a wrong start identity is a stranger:
	// this is the recycled-pid case against a genuinely live process.
	impostor := liveReceipt("inst-real", Member{
		PID:     pid,
		StartID: bumpStart(t, receipt.Leader.StartID),
		UID:     receipt.Leader.UID,
		Role:    RoleLeader,
	})
	impostor.BootID = receipt.BootID
	sig := newRecordingSignaler()
	impostorReport := Reap(p, sig, impostor, ReapOptions{TermGrace: 100 * time.Millisecond, KillGrace: 100 * time.Millisecond})
	assert.Empty(t, sig.calls(), "a live process with a different start identity is never signalled")
	assert.Equal(t, VerdictClear, impostorReport.Verdict)
	require.NoError(t, syscall.Kill(pid, 0), "the impostor check must not have killed the real process")

	// Now reap the real receipt.
	realReport := Reap(p, OSSignaler{}, receipt, ReapOptions{TermGrace: 3 * time.Second, KillGrace: 3 * time.Second})
	require.Equal(t, VerdictClear, realReport.Verdict, realReport.Describe())
	reaped = true
	_ = cmd.Wait()

	after := Verify(p, receipt)
	assert.Equal(t, VerdictClear, after.Verdict)
}

// A real parent/child tree: attribution must record the child while it is a
// live descendant, and the child must remain identifiable after its parent has
// gone — which is the whole point of recording it at spawn.
func TestLinuxProber_AttributesRealDescendants(t *testing.T) {
	p := LinuxProber{}
	// A shell that forks a grandchild and stays alive.
	cmd := exec.Command("/bin/sh", "-c", "sleep 30 & wait")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	receipt, err := Claim(p, ClaimInput{InstanceID: "inst-tree", Generation: 1, PanePID: pid})
	require.NoError(t, err)

	var added []Member
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		batch, attrErr := Attribute(p, receipt, nil)
		require.NoError(t, attrErr)
		added = append(added, batch...)
		if len(receipt.Members) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	require.NotEmpty(t, receipt.Members, "the forked child must be attributable while its parent lives")
	assert.Equal(t, receipt.Members, added, "every recorded member must be reported as added exactly once")

	for _, m := range receipt.Members {
		assert.NotEmpty(t, m.StartID, "every member carries its own start identity")
		start, cmpErr := CompareStart(p, m.StartID, receipt.Leader.StartID)
		require.NoError(t, cmpErr)
		assert.GreaterOrEqual(t, start, 0, "a descendant cannot predate its leader")
	}

	// Reap the whole recorded tree by identity, then confirm nothing is left.
	report := Reap(p, OSSignaler{}, receipt, ReapOptions{TermGrace: 3 * time.Second, KillGrace: 3 * time.Second})
	require.Equal(t, VerdictClear, report.Verdict, report.Describe())
	_ = cmd.Wait()
	for _, m := range receipt.All() {
		assert.NotEqual(t, StateOwned, VerifyMember(p, m).State, "member %s survived the reap", m)
	}
}

func bumpStart(t *testing.T, start string) string {
	t.Helper()
	v, err := strconv.ParseUint(start, 10, 64)
	require.NoError(t, err)
	return fmt.Sprint(v + 1)
}

// statLine builds a /proc/<pid>/stat line with `start` in field 22, so a test
// fixture cannot silently drift out of alignment by miscounting spaces.
func statLine(pid, start string) string {
	fields := make([]string, 20) // fields 3..22
	for i := range fields {
		fields[i] = "1"
	}
	fields[0] = "S"
	fields[19] = start
	return pid + " (sh) " + strings.Join(fields, " ")
}

func TestLinuxProber_CommandsReadsArgvAndParent(t *testing.T) {
	root := t.TempDir()
	write := func(pid, name, content string) {
		require.NoError(t, os.MkdirAll(filepath.Join(root, pid), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, pid, name), []byte(content), 0o600))
	}
	write("4242", "stat", statLine("4242", "900"))
	write("4242", "cmdline", "/usr/local/bin/opencode\x00serve\x00--service\x00")
	write("4243", "stat", "garbage")
	write("4243", "cmdline", "skipped\x00")
	write("4244", "stat", statLine("4244", "901")) // no cmdline: vanished mid-scan

	restore := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = restore })

	table, err := LinuxProber{}.Commands()
	require.NoError(t, err)
	require.Len(t, table, 1)
	assert.Equal(t, ProcCommand{PPID: 1, Args: []string{"/usr/local/bin/opencode", "serve", "--service"}}, table[4242])
	assert.True(t, isOpenCodeSharedService(table[4242].Args))
}

// statLineWithState is statLine with an explicit state character, so a fixture
// can describe an uninterruptible task without hand-counting fields.
func statLineWithState(pid, state, start string) string {
	return strings.Replace(statLine(pid, start), " (sh) S ", " (sh) "+state+" ", 1)
}

// A task in uninterruptible sleep must stay in the table (its PPID is still
// part of the parent walk) but its cmdline must not be read: /proc/<pid>/cmdline
// goes through access_process_vm and can block indefinitely behind a
// page-in/swapoff stream. Measured 2026-11-30: `agent-deck session remove` hung
// here while the host was in D state.
func TestLinuxProber_CommandsSkipsCmdlineForUninterruptible(t *testing.T) {
	root := t.TempDir()
	write := func(pid, name, content string) {
		require.NoError(t, os.MkdirAll(filepath.Join(root, pid), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, pid, name), []byte(content), 0o600))
	}
	write("4242", "stat", statLineWithState("4242", "D", "900"))
	write("4242", "cmdline", "/usr/local/bin/opencode\x00serve\x00--service\x00")
	write("4243", "stat", statLineWithState("4243", "S", "901"))
	write("4243", "cmdline", "bash\x00")

	restore := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = restore })

	table, err := LinuxProber{}.Commands()
	require.NoError(t, err)
	require.Contains(t, table, 4242, "a D-state entry must remain for the parent walk")
	assert.Empty(t, table[4242].Args, "cmdline must not be read for a D-state task")
	assert.Equal(t, []string{"bash"}, table[4243].Args)
}

// Issue #2921: reading /proc/<pid>/stat of a process that exits between the
// open and the read fails with ESRCH, not ENOENT. That is the kernel saying the
// task behind the entry is gone, so it is death, not an unreadable identity:
// classifying it as unknown made a restart racing its own old process's exit
// refuse with "identity unreadable ... read /proc/<pid>/stat: no such process".
// A real permission error stays unknown.
func TestLinuxProber_StatReadESRCHIsDeath(t *testing.T) {
	restore := readProcFile
	t.Cleanup(func() { readProcFile = restore })

	readProcFile = func(name string) ([]byte, error) {
		return nil, &os.PathError{Op: "read", Path: name, Err: syscall.ESRCH}
	}
	_, err := LinuxProber{}.Inspect(4242)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNoProcess), "ESRCH on read must be ErrNoProcess, got %v", err)
	assert.False(t, errors.Is(err, ErrUnreadable))
	assert.Equal(t, StateGone, VerifyMember(LinuxProber{}, Member{PID: 4242, StartID: "1"}).State)

	readProcFile = func(name string) ([]byte, error) {
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EACCES}
	}
	_, err = LinuxProber{}.Inspect(4242)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnreadable))
	assert.False(t, errors.Is(err, ErrNoProcess))
}

// unblockFIFOReader opens a FIFO for writing with O_NONBLOCK until a reader is
// attached or timeout expires, then closes it so the reader sees EOF. Unlike a
// blocking O_WRONLY open, this can never hang the test binary for the full
// package timeout if no reader ever opened the FIFO.
func unblockFIFOReader(fifo string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			return writer.Close()
		}
		if !errors.Is(err, syscall.ENXIO) {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("no reader opened FIFO %s within %s: %w", fifo, timeout, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitForCommandsScanSlot waits up to timeout for the single-scan slot to be
// free, returning false if an abandoned scan still holds it.
func waitForCommandsScanSlot(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		select {
		case commandsScanSlot <- struct{}{}:
			<-commandsScanSlot
			return true
		default:
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Issue #3542: a completed Commands() call must release commandsScanSlot BEFORE
// returning its result. Releasing it in a defer after sending on the result
// channel let a sequential caller (or the next test in the package) race the
// exiting goroutine and fail with "a /proc command scan is already in flight".
func TestLinuxProber_CommandsReleasesSlotBeforeReturning(t *testing.T) {
	root := t.TempDir()
	restore := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = restore })

	if prev := runtime.GOMAXPROCS(0); prev < 4 {
		runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
	}

	// Keep the scheduler busy so a goroutine that releases commandsScanSlot
	// only in a defer AFTER sending on done reliably loses the race to the
	// returning caller. Once the slot is released before sending on done, the
	// Go memory model guarantees the slot is free on return regardless of load.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					runtime.Gosched()
				}
			}
		}()
	}
	t.Cleanup(func() {
		close(stop)
		wg.Wait()
	})

	for i := 0; i < 5000; i++ {
		_, err := LinuxProber{}.Commands()
		require.NoError(t, err, "sequential Commands() call %d failed", i)
		select {
		case commandsScanSlot <- struct{}{}:
			<-commandsScanSlot
		default:
			t.Fatalf("commandsScanSlot still occupied immediately after Commands() call %d returned", i)
		}
	}
}

// A cmdline read can block even when the state says "S": one thread can hold
// the mmap lock while another shows the process as sleeping, and argv pages can
// be swapped out. A FIFO with no writer reproduces the block deterministically.
func TestLinuxProber_CommandsTimesOutOnBlockedCmdline(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "4242")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stat"),
		[]byte(statLineWithState("4242", "S", "900")), 0o600))
	fifo := filepath.Join(dir, "cmdline")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))

	restoreRoot := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = restoreRoot })
	previousTimeout := commandsScanTimeout
	commandsScanTimeout = 150 * time.Millisecond
	t.Cleanup(func() { commandsScanTimeout = previousTimeout })

	cleaned := false
	t.Cleanup(func() {
		if cleaned {
			return
		}
		select {
		case commandsScanSlot <- struct{}{}:
			<-commandsScanSlot
			return
		default:
		}
		// Best-effort bounded cleanup so an early failure cannot leave a
		// blocked reader holding commandsScanSlot for the rest of the package.
		_ = unblockFIFOReader(fifo, 2*time.Second)
		_ = waitForCommandsScanSlot(2 * time.Second)
	})

	start := time.Now()
	_, err := LinuxProber{}.Commands()
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnreadable))
	require.ErrorContains(t, err, "did not finish within")
	assert.Less(t, time.Since(start), 3*time.Second, "the scan must be bounded, not hang on the FIFO")

	// The abandoned scan still owns the single slot. A second call must fail
	// fast instead of starting another blocked goroutine.
	start = time.Now()
	_, busyErr := LinuxProber{}.Commands()
	require.Error(t, busyErr)
	assert.True(t, errors.Is(busyErr, ErrUnreadable))
	require.ErrorContains(t, busyErr, "already in flight")
	assert.Less(t, time.Since(start), time.Second)

	// Unblock the abandoned reader with a bounded deadline: a writer turns the
	// open() into EOF without risking a 20-minute hang if no reader attached.
	require.NoError(t, unblockFIFOReader(fifo, 5*time.Second))

	// Wait for the goroutine to finish and release the slot, so this test does
	// not poison the next one in the package.
	if !waitForCommandsScanSlot(5 * time.Second) {
		t.Fatal("abandoned scan never released the single-scan slot")
	}
	cleaned = true
}
