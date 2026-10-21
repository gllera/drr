//go:build race

package engine

// raceEnabled is true under -race (race_test.go / norace_test.go): the
// sequential oracle and brute walks are skipped there (D112).
const raceEnabled = true
