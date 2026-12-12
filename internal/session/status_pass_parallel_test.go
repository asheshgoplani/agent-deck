package session

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func parallelTestInstances(n int) []*Instance {
	out := make([]*Instance, n)
	for i := range out {
		out[i] = &Instance{ID: fmt.Sprintf("par-%03d", i)}
	}
	return out
}

// TestForEachInstanceParallelOverlapsAndVisitsOnce: a large listing's
// per-session checks run together (every worker holds its first session until
// a second one is inside fn, bounded so a serial loop fails instead of hanging),
// each index is visited exactly once, and no more than statusPassWorkersMax
// run at a time.
func TestForEachInstanceParallelOverlapsAndVisitsOnce(t *testing.T) {
	// Pin the pool size: the production cap also follows GOMAXPROCS, which is
	// 1 on a single-CPU runner and would make the pass inline.
	prev := statusPassWorkers
	statusPassWorkers = func(n int) int {
		if n < statusPassParallelMin {
			return 1
		}
		return min(n, statusPassWorkersMax)
	}
	t.Cleanup(func() { statusPassWorkers = prev })
	instances := parallelTestInstances(100)
	visits := make([]int32, len(instances))
	var inflight, peak atomic.Int32
	deadline := time.Now().Add(2 * time.Second) // shared, so a serial loop fails fast
	ForEachInstanceParallel(instances, func(i int, inst *Instance) {
		if inst != instances[i] {
			t.Errorf("index %d got instance %s", i, inst.ID)
		}
		atomic.AddInt32(&visits[i], 1)
		n := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		for peak.Load() < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	})
	for i, v := range visits {
		if v != 1 {
			t.Fatalf("index %d visited %d times, want 1", i, v)
		}
	}
	if got := peak.Load(); got < 2 || got > statusPassWorkersMax {
		t.Fatalf("peak concurrent checks = %d, want 2..%d", got, statusPassWorkersMax)
	}
}

// TestForEachInstanceParallelSmallPassRunsInOrder: a handful of sessions is
// checked inline, one after another, in list order, as before.
func TestForEachInstanceParallelSmallPassRunsInOrder(t *testing.T) {
	instances := parallelTestInstances(statusPassParallelMin - 1)
	var mu sync.Mutex
	var order []int
	ForEachInstanceParallel(instances, func(i int, _ *Instance) {
		mu.Lock()
		order = append(order, i)
		mu.Unlock()
	})
	for k, i := range order {
		if k != i {
			t.Fatalf("visit order = %v, want 0..%d in order", order, len(instances)-1)
		}
	}
	if len(order) != len(instances) {
		t.Fatalf("visited %d of %d", len(order), len(instances))
	}
}

func TestForEachInstanceParallelEmpty(t *testing.T) {
	ForEachInstanceParallel(nil, func(int, *Instance) { t.Fatal("called for an empty pass") })
}
