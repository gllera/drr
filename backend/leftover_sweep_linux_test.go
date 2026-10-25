package main

import (
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// `drr serve` sweeps once after the store opens (D78). The guard channel keeps
// a missing SIGTERM handler from letting the signal kill the test binary.
func TestServeStartupSweepsStrandedLeftovers(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	dir := testGlobals(t, Globals{})
	old := plantLeftover(t, dir, "93", "93f7057b795e9c70.mp4.tmp.780692.248", 48*time.Hour)
	young := plantLeftover(t, dir, "aa", "aa00000000000000.mp4.tmp.1.2", time.Hour)
	done := make(chan error, 1)
	go func() { done <- (&ServeCmd{Addr: "127.0.0.1:0", Summary: testSummaryFlags("")}).Run() }()
	deadline := time.Now().Add(10 * time.Second)
	for !gone(old) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !gone(old) {
		t.Error("stale leftover survived serve startup")
	}
	if gone(young) {
		t.Error("young leftover removed at serve startup")
	}
	select {
	case err := <-done:
		t.Fatalf("serve stopped before the signal: %v", err)
	default:
	}
	// Run's signal context turns SIGTERM into a graceful stop.
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop")
	}
}
