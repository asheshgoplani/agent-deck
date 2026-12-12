package session

import (
	"runtime"
	"sync"
	"sync/atomic"
)

const (
	// statusPassWorkersMax bounds the goroutines of one CLI status pass.
	statusPassWorkersMax = 8
	// statusPassParallelMin is the smallest pass worth a pool; a handful of
	// sessions is faster inline.
	statusPassParallelMin = 16
)

// statusPassWorkers is how many workers ForEachInstanceParallel uses for n
// instances (1 means inline). A var so tests can pin it.
var statusPassWorkers = func(n int) int {
	if n < statusPassParallelMin {
		return 1
	}
	return min(n, statusPassWorkersMax, runtime.GOMAXPROCS(0))
}

// ForEachInstanceParallel calls fn(i, instances[i]) once for every index,
// on up to statusPassWorkersMax goroutines. One-shot CLI listings run their
// per-session status checks through it: at 500 sessions the checks are about
// 40% of `list --json`, all CPU in one goroutine, and the web menu sweep
// already runs them on a pool (StatusUpdatePass is safe for concurrent
// workers). Each index is visited by exactly one worker, so fn may write to
// slot i of a slice without a lock but must not touch another slot. Small
// passes run inline in order.
func ForEachInstanceParallel(instances []*Instance, fn func(i int, inst *Instance)) {
	workers := statusPassWorkers(len(instances))
	if workers <= 1 {
		for i, inst := range instances {
			fn(i, inst)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(instances) {
					return
				}
				fn(i, instances[i])
			}
		}()
	}
	wg.Wait()
}
