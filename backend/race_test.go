//go:build race

package main

// raceEnabled is true under -race (race_test.go / norace_test.go): the race
// detector's own allocations void the allocation bounds, which skip there.
const raceEnabled = true
