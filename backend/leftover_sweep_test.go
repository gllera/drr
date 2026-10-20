package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func plantLeftover(t *testing.T, dir, shard, name string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, "assets", shard, name)
	writeAged(t, p, age)
	return p
}

func gone(p string) bool { _, err := os.Stat(p); return os.IsNotExist(err) }

// One FetchCmd sweeps leftovers at the first cycle end of each UTC day of the
// cycle's stamp, not at every cycle end (D89): a leftover is removed only once
// older than 24 h, so a sweep per cycle buys nothing over one per day.
func TestCloseCycleSweepsLeftoversOncePerUTCDay(t *testing.T) {
	_, dir := setupTestDB(t)
	day1 := time.Now().UTC().Unix() + 86400 // a floor ahead of the clock pins the stamp
	o := &FetchCmd{}

	first := plantLeftover(t, dir, "df", "df1fc9a9e3edc324.mp4.tmp.780692.247", 30*time.Hour)
	if err := o.closeCycle(ctx, newCycle(day1)); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if !gone(first) {
		t.Errorf("stale leftover %s survived the day's first cycle end", first)
	}

	second := plantLeftover(t, dir, "aa", "aa00000000000000.mp4.tmp.1.2", 30*time.Hour)
	if err := o.closeCycle(ctx, newCycle(day1)); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if gone(second) {
		t.Errorf("a second cycle end of the same day swept %s again", second)
	}

	if err := o.closeCycle(ctx, newCycle(day1+86400)); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if !gone(second) {
		t.Errorf("stale leftover %s survived the next day's first cycle end", second)
	}
}

// The cycle end sweeps every shard's stale staging leftovers (D78), and
// leaves a young one alone.
func TestCloseCycleSweepsStrandedLeftovers(t *testing.T) {
	_, dir := setupTestDB(t)
	old := plantLeftover(t, dir, "df", "df1fc9a9e3edc324.mp4.tmp.780692.247", 30*time.Hour)
	young := plantLeftover(t, dir, "aa", "aa00000000000000.mp4.tmp.1.2", time.Hour)
	commitIn(t, newCycle(time.Now().Unix()))
	if !gone(old) {
		t.Errorf("stale leftover %s survived the cycle end", old)
	}
	if gone(young) {
		t.Errorf("young leftover %s was removed", young)
	}
}
