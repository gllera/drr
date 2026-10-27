//go:build race

package doctor

// raceEnabled is true under -race (race_test.go / norace_test.go): timing
// bounds skip there.
const raceEnabled = true
