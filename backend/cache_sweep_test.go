package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeAged creates a file with the given content and mtime age.
func writeAged(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
}

// The cache sweep (once a day, at a cycle end, D89): files unused for longer than
// max-age are deleted (a consumed download's mtime never refreshes once its
// asset is in the store), fresh ones — possibly mid-warming for a retrying
// feed — are kept.
func TestSweepAssetCacheRemovesOnlyOldFiles(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "tg", "1", "old.mp4")
	oldPart := filepath.Join(dir, "tg", "1", "gone.mp4.part")
	fresh := filepath.Join(dir, "tg", "1", "fresh.mp4")
	writeAged(t, old, 48*time.Hour)
	writeAged(t, oldPart, 48*time.Hour)
	writeAged(t, fresh, time.Minute)

	if got := sweepAssetCache(dir, 24*time.Hour); got != 2 {
		t.Errorf("removed = %d, want 2", got)
	}
	for _, p := range []string{old, oldPart} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still present", p)
		}
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh file removed: %v", err)
	}
}

// The cycle end's cache sweep runs once per UTC day of the cycle's stamp,
// like the leftover sweep (D89).
func TestCloseCycleSweepsTheCacheOncePerUTCDay(t *testing.T) {
	testGlobals(t, Globals{CacheMaxAge: 24 * time.Hour})
	openDB(t)
	day1 := time.Now().UTC().Unix() + 86400 // a floor ahead of the clock pins the stamp
	o := &FetchCmd{}

	first := filepath.Join(globals.CacheDir, "tg", "first.mp4")
	writeAged(t, first, 48*time.Hour)
	if err := o.closeCycle(ctx, newCycle(day1)); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if !gone(first) {
		t.Errorf("%s survived the day's first cycle end", first)
	}

	second := filepath.Join(globals.CacheDir, "tg", "second.mp4")
	writeAged(t, second, 48*time.Hour)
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
		t.Errorf("%s survived the next day's first cycle end", second)
	}
}

// D90 beside D89: the age sweep runs once per UTC day, but the registry's
// removal of consumed sources is no tree walk and is not behind that gate.
// One FetchCmd, as the --interval loop runs it: its second cycle end of the
// day, past the spent sweep day, still removes what its records consumed.
func TestCloseCycleRemovesConsumedSourcesAtEveryCycleEnd(t *testing.T) {
	testGlobals(t, Globals{CacheMaxAge: 24 * time.Hour})
	openDB(t)
	day1 := time.Now().UTC().Unix() + 86400 // a floor ahead of the clock pins the stamp
	o := &FetchCmd{}
	for i, name := range []string{"first.jpg", "second.jpg"} {
		if i > 0 && o.sweptDay != day1/86400 {
			t.Fatalf("sweptDay = %d after the day's first cycle end, want %d", o.sweptDay, day1/86400)
		}
		writeCacheFile(t, globals.CacheDir, name, name)
		src := filepath.Join(globals.CacheDir, name)
		res := newCycle(day1)
		res.enterCycle()
		res.consume([]string{src})
		if err := o.closeCycle(ctx, res); err != nil {
			t.Fatalf("closeCycle %d: %v", i+1, err)
		}
		if !gone(src) {
			t.Fatalf("cycle end %d of the day left the consumed source %s", i+1, src)
		}
	}
}

// max-age 0 disables the sweep entirely.
func TestSweepAssetCacheDisabled(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.bin")
	writeAged(t, old, 1000*time.Hour)

	if got := sweepAssetCache(dir, 0); got != 0 {
		t.Errorf("removed = %d, want 0 (disabled)", got)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("file removed despite disabled sweep: %v", err)
	}
}

// A missing cache dir is a quiet no-op (nothing downloaded yet).
func TestSweepAssetCacheMissingDir(t *testing.T) {
	if got := sweepAssetCache(filepath.Join(t.TempDir(), "nope"), time.Hour); got != 0 {
		t.Errorf("removed = %d, want 0", got)
	}
}

// UploadCacheRef must refresh the source file's mtime when it consumes it, so
// relevance-tracking is central — the age sweep can't delete a file the
// pipeline still references even if the ingest script never touches on reuse.
func TestUploadCacheRefTouchesSourceFile(t *testing.T) {
	dir := t.TempDir()
	full := filepath.Join(dir, "pic.jpg")
	writeAged(t, full, 100*time.Hour)

	af := newAssetFetcher(tempStore(t), 0, "")
	if _, err := af.UploadCacheRef(t.Context(), dir, "pic.jpg"); err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	fi, err := os.Stat(full)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if time.Since(fi.ModTime()) > time.Minute {
		t.Errorf("consume did not refresh mtime: %v", fi.ModTime())
	}
}

// D90: a consumed source removed by another path is not an error.
func TestRemoveConsumedSourcesToleratesMissing(t *testing.T) {
	dir := t.TempDir()
	writeCacheFile(t, dir, "a.jpg", "AAAA")
	logs := captureLogs(t)
	if n := removeConsumedSources([]string{filepath.Join(dir, "a.jpg"), filepath.Join(dir, "gone.jpg")}); n != 1 {
		t.Fatalf("removed = %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.jpg")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a.jpg after removal: %v", err)
	}
	if strings.Contains(logs.String(), "remove consumed cache source") {
		t.Fatalf("a missing source warned:\n%s", logs)
	}
}

// D90: the registry removes only at the leave of the last active cycle, and
// never a source a record of the window kept; a window's kept set ends with
// it, so a later window's commit removes the file.
func TestSourceRegistryDrainsAtTheLastLeaveAndKeptWins(t *testing.T) {
	dir := t.TempDir()
	path := map[string]string{}
	for _, n := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		writeCacheFile(t, dir, n, n)
		path[n] = filepath.Join(dir, n)
	}
	exists := func(n string) bool {
		t.Helper()
		_, err := os.Stat(path[n])
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	}
	var g sourceRegistry
	g.enter()
	g.enter()
	// One cycle committed a and b; another record of it, sharing b, failed.
	if n := g.leave([]string{path["a.jpg"], path["b.jpg"]}, []string{path["b.jpg"]}); n != 0 || !exists("a.jpg") {
		t.Fatalf("a leave with another cycle active removed %d, a.jpg present %v; want nothing removed", n, exists("a.jpg"))
	}
	if n := g.leave([]string{path["c.jpg"], path["a.jpg"]}, nil); n != 2 {
		t.Fatalf("the last leave removed %d, want a.jpg and c.jpg", n)
	}
	if exists("a.jpg") || exists("c.jpg") || !exists("b.jpg") {
		t.Fatalf("after the last leave: a %v, b %v, c %v; want only b.jpg, which a record kept", exists("a.jpg"), exists("b.jpg"), exists("c.jpg"))
	}
	g.enter()
	if n := g.leave([]string{path["b.jpg"]}, nil); n != 1 || exists("b.jpg") {
		t.Fatalf("the retry's window removed %d, b.jpg present %v; want it removed", n, exists("b.jpg"))
	}
}
