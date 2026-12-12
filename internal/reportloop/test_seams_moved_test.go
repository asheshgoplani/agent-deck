package reportloop

// Moved from internal/reportloop/reportloop.go.
//
// FixedIn maps each number in nums to the OLDEST changelog version whose
// "### Fixes" (or "### Fixed") section cites it (#N as a whole number).
// Numbers not cited are absent. It has no bounds; FixedInBounded is what
// a report's state uses.
func FixedIn(changelog string, nums []int) map[int]string {
	after := make(map[int]string, len(nums))
	for _, n := range nums {
		after[n] = ""
	}
	return FixedInBounded(changelog, after, "")
}
