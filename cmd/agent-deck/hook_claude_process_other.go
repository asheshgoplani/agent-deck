//go:build !darwin && !linux

package main

// procParent cannot walk the process tree here: nothing is proven, and every
// hook is left unknown (no synchronous drain, no turn-origin change).
func procParent(int) (int, string, bool) { return 0, "", false }

// procEnviron cannot read another process's environment here.
func procEnviron(int) ([]byte, bool) { return nil, false }
