//go:build !race

package main

// raceEnabled is false without -race (see race_test.go).
const raceEnabled = false
