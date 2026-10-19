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
