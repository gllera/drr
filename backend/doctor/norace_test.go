//go:build !race

package doctor

// raceEnabled is false without -race (see race_test.go).
const raceEnabled = false
