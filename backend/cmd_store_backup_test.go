package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// writeStoreAsset writes key's file into the data dir, as an upload would.
func writeStoreAsset(t *testing.T, key, body string) string {
	t.Helper()
	p := filepath.Join(globals.Store, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

// D78: --assets links exactly the keys the snapshot references. A key two
// articles reference is linked once, sharing the live file's inode; a key
// whose row is at n = 0 (released, not yet swept) is left out though its file
// is on disk; a referenced key whose file is missing is a warning on stderr
// and a count in the summary, not a failure. The summary's drr.db size is the
// copy's. A second run into the same DIR is refused without touching it, and
// not as exit 3, which is the store's lock alone.
func TestBackupAssetsLinksReferencedKeysOnly(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "https://a.example/feed"}
	seedFeed(t, db, f)
	const (
		live = "assets/0a/0123456789abcdef.webp"
		gone = "assets/0b/0123456789abcdef.jpg"
		zero = "assets/0c/0123456789abcdef.png"
	)
	putArticles(t, &Item{Feed: f, Title: "one", Content: `<p><img src="` + live + `"></p>`},
		&Item{Feed: f, Title: "two", Content: `<p><img src="` + gone + `"><img src="` + live + `"></p>`})
	storeSQL(t, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 0, NULL, 4)`, zero)
	livePath := writeStoreAsset(t, live, "live")
	writeStoreAsset(t, zero, "zero")

	dir := filepath.Join(t.TempDir(), "backup") // missing: the command creates it
	out := captureCmdStdout(t)
	logs := captureLogs(t)
	if err := (&StoreBackupCmd{Dir: dir, Assets: true}).Run(); err != nil {
		t.Fatalf("store backup --assets: %v", err)
	}
	snap, err := os.Stat(filepath.Join(dir, "drr.db"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("backup %s: drr.db %d bytes, assets 1 (1 linked, 0 copied, 1 missing)\n", dir, snap.Size()); out.String() != want {
		t.Errorf("summary = %q, want %q", out, want)
	}
	if want := "backup: asset " + gone + " is referenced but missing"; !strings.Contains(logs.String(), want) {
		t.Errorf("stderr:\n%s\nwant %q", logs, want)
	}
	src, err := os.Stat(livePath)
	if err != nil {
		t.Fatal(err)
	}
	if dst, err := os.Stat(filepath.Join(dir, filepath.FromSlash(live))); err != nil || !os.SameFile(src, dst) {
		t.Errorf("backup's %s: %v; want a hard link to the live file", live, err)
	}
	for _, k := range []string{zero, gone} {
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(k))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("backup holds %s (%v); want it left out", k, err)
		}
	}
	// Only the linked key's shard exists: a missing or zero-ref key leaves
	// no empty shard, and the publish leaves no temporary copy.
	if ents, _ := os.ReadDir(filepath.Join(dir, "assets")); len(ents) != 1 || ents[0].Name() != "0a" {
		t.Errorf("backup's assets/ holds %v, want the shard 0a alone", ents)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Errorf("backup dir holds %v, want drr.db and assets/", ents)
	}

	before, err := os.ReadFile(filepath.Join(dir, "drr.db"))
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = (&StoreBackupCmd{Dir: dir, Assets: true}).Run()
	if err == nil || exitCodeFor(err) != exitGeneric || !strings.Contains(err.Error(), filepath.Join(dir, "drr.db")) {
		t.Fatalf("store backup into a DIR holding drr.db = %v (exit %d), want a refusal naming it (exit %d)", err, exitCodeFor(err), exitGeneric)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "drr.db")); !bytes.Equal(after, before) || out.Len() != 0 {
		t.Errorf("the refused run changed the backup's drr.db or printed %q", out)
	}
}

// Without --assets the command writes drr.db alone and says the assets were
// not linked; the copy checks clean as a data dir of its own.
func TestStoreBackupWithoutAssetsWritesTheDatabaseOnly(t *testing.T) {
	checkedStore(t)
	writeStoreAsset(t, "assets/0a/0123456789abcdef.webp", "x")
	dir := filepath.Join(t.TempDir(), "backup")
	out := captureCmdStdout(t)
	if err := (&StoreBackupCmd{Dir: dir}).Run(); err != nil {
		t.Fatal(err)
	}
	snap, err := os.Stat(filepath.Join(dir, "drr.db"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("backup %s: drr.db %d bytes, assets not linked (no --assets)\n", dir, snap.Size()); out.String() != want {
		t.Errorf("summary = %q, want %q", out, want)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("backup dir holds %d entries, want drr.db alone", len(ents))
	}
	testGlobals(t, Globals{Store: dir})
	out.Reset()
	if err := (&StoreCheckCmd{}).Run(); err != nil || !strings.Contains(out.String(), "store check: ok (0 warnings)") {
		t.Errorf("store check on the backup: %v\n%s", err, out)
	}
}

// linkOrCopy copies only across filesystems (D98): with a failing link
// and a different st_dev the bytes arrive in a file of their own, reported
// copied, under a directory created 0o750; on the same st_dev a failing link
// is an error naming the likely systemd cause and writes nothing. It never
// writes a dst that exists, and a missing src is fs.ErrNotExist, with a
// working link or without, and creates no directory.
func TestLinkOrCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.webp")
	if err := os.WriteFile(src, []byte("asset bytes"), 0o640); err != nil {
		t.Fatal(err)
	}
	failLink := func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	savedLink, savedDev := hardLink, sameDevice
	t.Cleanup(func() { hardLink, sameDevice = savedLink, savedDev })

	// Different device: copy.
	hardLink = failLink
	sameDevice = func(string, string) (bool, error) { return false, nil }
	dst := filepath.Join(dir, "backup", "assets", "ab", "copy.webp")
	copied, err := linkOrCopy(src, dst)
	if err != nil || !copied {
		t.Fatalf("linkOrCopy across devices = copied %v, %v; want a copy", copied, err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "asset bytes" {
		t.Errorf("copy = %q, %v", got, err)
	}
	si, _ := os.Stat(src)
	if di, _ := os.Stat(dst); os.SameFile(si, di) {
		t.Error("the fallback linked instead of copying")
	}
	if fi, err := os.Stat(filepath.Dir(dst)); err != nil || fi.Mode().Perm()&^0o750 != 0 {
		t.Errorf("dst's directory: %v, %v; want 0o750 at most", fi.Mode(), err)
	}

	// Same device: the link's failure is the error.
	sameDevice = savedDev
	same := filepath.Join(dir, "backup", "assets", "ef", "same.webp")
	copied, err = linkOrCopy(src, same)
	if err == nil || copied || !errors.Is(err, syscall.EXDEV) || !strings.Contains(err.Error(), "ReadWritePaths") {
		t.Fatalf("same-device link failure = copied %v, %v; want an error naming ReadWritePaths", copied, err)
	}
	if _, err := os.Lstat(same); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the failed same-device link left %s (%v)", same, err)
	}

	// A working link is reported linked and shares the inode.
	hardLink = savedLink
	lk := filepath.Join(dir, "backup", "assets", "12", "ok.webp")
	if copied, err := linkOrCopy(src, lk); err != nil || copied {
		t.Fatalf("working link = copied %v, %v", copied, err)
	}
	if di, _ := os.Stat(lk); !os.SameFile(si, di) {
		t.Error("a working link did not share the inode")
	}

	linked := filepath.Join(dir, "linked.webp")
	if err := os.Link(src, linked); err != nil {
		t.Fatal(err)
	}
	sameDevice = func(string, string) (bool, error) { return false, nil }
	for name, link := range map[string]func(string, string) error{"failing": failLink, "working": savedLink} {
		hardLink = link
		if _, err := linkOrCopy(src, linked); err == nil {
			t.Errorf("%s link: linkOrCopy over an existing dst succeeded", name)
		}
		if got, _ := os.ReadFile(src); string(got) != "asset bytes" {
			t.Fatalf("%s link: the live file now holds %q", name, got)
		}
		missing := filepath.Join(dir, "backup", "assets", "cd", name+".webp")
		if _, err := linkOrCopy(filepath.Join(dir, "absent.webp"), missing); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s link: missing src = %v, want fs.ErrNotExist", name, err)
		}
		if _, err := os.Lstat(filepath.Dir(missing)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s link: a missing src created %s (%v)", name, filepath.Dir(missing), err)
		}
	}
}

// A same-device link failure fails the whole command through the error path
// (exit 1), naming the asset.
func TestBackupAssetsSameDeviceLinkFailureFails(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "https://a.example/feed"}
	seedFeed(t, db, f)
	const live = "assets/0a/0123456789abcdef.webp"
	putArticles(t, &Item{Feed: f, Title: "one", Content: `<p><img src="` + live + `"></p>`})
	writeStoreAsset(t, live, "live")
	saved := hardLink
	t.Cleanup(func() { hardLink = saved })
	hardLink = func(o, n string) error { return &os.LinkError{Op: "link", Old: o, New: n, Err: syscall.EXDEV} }
	captureCmdStdout(t)
	err := (&StoreBackupCmd{Dir: filepath.Join(t.TempDir(), "backup"), Assets: true}).Run()
	if err == nil || exitCodeFor(err) != exitGeneric || !strings.Contains(err.Error(), live) || !strings.Contains(err.Error(), "ReadWritePaths") {
		t.Fatalf("backup = %v (exit %d), want exit %d naming the asset and ReadWritePaths", err, exitCodeFor(err), exitGeneric)
	}
}

// With the filesystems differing, the summary counts the copy.
func TestBackupAssetsCopiedAcrossDevices(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "https://a.example/feed"}
	seedFeed(t, db, f)
	const live = "assets/0a/0123456789abcdef.webp"
	putArticles(t, &Item{Feed: f, Title: "one", Content: `<p><img src="` + live + `"></p>`})
	writeStoreAsset(t, live, "live")
	savedL, savedD := hardLink, sameDevice
	t.Cleanup(func() { hardLink, sameDevice = savedL, savedD })
	hardLink = func(o, n string) error { return &os.LinkError{Op: "link", Old: o, New: n, Err: syscall.EXDEV} }
	sameDevice = func(string, string) (bool, error) { return false, nil }
	out := captureCmdStdout(t)
	dir := filepath.Join(t.TempDir(), "backup")
	if err := (&StoreBackupCmd{Dir: dir, Assets: true}).Run(); err != nil {
		t.Fatal(err)
	}
	if want := "assets 1 (0 linked, 1 copied, 0 missing)\n"; !strings.HasSuffix(out.String(), want) {
		t.Errorf("summary = %q, want suffix %q", out, want)
	}
}

// D101 (D72's two commands): neither creates a store. A data dir
// with no drr.db exits 5 (store I/O), prints nothing, and neither the data
// dir nor the backup's DIR is created.
func TestStoreCommandsRefuseAMissingStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "typo")
	testGlobals(t, Globals{Store: dir})
	refuseMissingStores(t)
	backup := filepath.Join(t.TempDir(), "backup")
	for name, run := range map[string]func() error{
		"store backup": (&StoreBackupCmd{Dir: backup, Assets: true}).Run,
		"store vacuum": (&StoreVacuumCmd{}).Run,
	} {
		out := captureCmdStdout(t)
		err := run()
		if !errors.Is(err, fs.ErrNotExist) || exitCodeFor(err) != exitStoreIO {
			t.Errorf("%s on %s = %v (exit %d), want store I/O (exit %d)", name, dir, err, exitCodeFor(err), exitStoreIO)
		} else if !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "drr store migrate") {
			t.Errorf("%s: error %q does not name the data dir and `drr store migrate`", name, err)
		}
		if out.Len() != 0 {
			t.Errorf("%s printed %q for a store that does not exist", name, out)
		}
	}
	for _, d := range []string{dir, backup} {
		if _, err := os.Stat(d); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a refused command created %s (stat: %v)", d, err)
		}
	}
}
