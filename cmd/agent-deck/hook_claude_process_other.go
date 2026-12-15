//go:build !darwin && !linux

package main

// procParent cannot walk the process tree here: only the hook's direct
// parent is checked for a Claude record, and nothing is proven beyond it.
func procParent(int) (int, string, bool) { return 0, "", false }
