package session

import (
	"os"
	"testing"
	"time"
)

// Issue #3264 hot-path timing: Instance.updateStatus asks, for every hook
// record, whether a "dead" one is the live process's own exit. Before #3264
// that was HookDeadFromEarlierSpawn alone; now it is HookDeadNotOwnProcess.
// The extra work (one small file read, a kill(pid, 0) and a start-time read)
// only runs for a "dead" record; any other status returns at the first
// comparison.
func benchIssue3264Setup(b *testing.B) (id string, at time.Time) {
	b.Helper()
	b.Setenv("HOME", b.TempDir())
	b.Setenv("XDG_DATA_HOME", "")
	id = "bench-3264"
	began := time.Now().Add(-30 * time.Second)
	MarkInstanceSpawnedForTest(id, began)
	writeRestartFile(id, ".swap.json", restartSwap{OldPID: 1 << 22, NewPID: os.Getpid(), NewStart: restartProcessStart(os.Getpid()), At: began})
	return id, began.Add(5 * time.Second)
}

func BenchmarkIssue3264_DeadHook_Before(b *testing.B) {
	id, at := benchIssue3264Setup(b)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = HookDeadFromEarlierSpawn(id, "dead", at)
	}
}

func BenchmarkIssue3264_DeadHook_After(b *testing.B) {
	id, at := benchIssue3264Setup(b)
	if !HookDeadNotOwnProcess(id, "dead", at) {
		b.Fatal("setup: the swap record must explain the dead hook")
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = HookDeadNotOwnProcess(id, "dead", at)
	}
}

func BenchmarkIssue3264_WaitingHook_Before(b *testing.B) {
	id, at := benchIssue3264Setup(b)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = HookDeadFromEarlierSpawn(id, "waiting", at)
	}
}

func BenchmarkIssue3264_WaitingHook_After(b *testing.B) {
	id, at := benchIssue3264Setup(b)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = HookDeadNotOwnProcess(id, "waiting", at)
	}
}
