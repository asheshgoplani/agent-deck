package testutil

import (
	"sync"
	"testing"
)

// Rows are subtests that mostly wait for a program or for a time to pass. Run
// lets n of them wait side by side however few cores there are, where t.Parallel
// runs one per core.
type Rows []struct {
	name string
	run  func(*testing.T)
}

// Add takes a row, which starts with Run.
func (r *Rows) Add(name string, run func(*testing.T)) {
	*r = append(*r, struct {
		name string
		run  func(*testing.T)
	}{name, run})
}

// Run runs all rows as subtests of t, at most n at a time, and returns when they are done.
func (r Rows) Run(t *testing.T, n int) {
	t.Helper()
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, n)
	for _, row := range r {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			t.Run(row.name, row.run)
		}()
	}
}
