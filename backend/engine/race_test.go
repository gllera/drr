//go:build race

package engine

// raceEnabled is true under -race (race_test.go / norace_test.go): the
// oracle walks shorter there.
const raceEnabled = true
