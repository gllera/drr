//go:build !race

package mod

// raceEnabled is false without -race (see race_test.go).
const raceEnabled = false
