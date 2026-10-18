package main

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/engine"
)

func healSourceFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "new-bytes.mp4")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

// heal replaces an existing asset object's bytes in place — the operator
// repair path for a published-broken asset (immutable articles reference the
// key forever, so the key must keep its name).
func TestHealAssetOverwritesExisting(t *testing.T) {
	be := tempStore(t)
	const key = "assets/5a/5ab110f6bbe86ae8.mp4"
	if err := be.AssetPut(context.Background(), key, strings.NewReader("BROKEN")); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := healAsset(context.Background(), be, key, healSourceFile(t, "FIXED"), false, false); err != nil {
		t.Fatalf("healAsset: %v", err)
	}
	if got := string(readKey(t, be, key)); got != "FIXED" {
		t.Errorf("stored body = %q, want FIXED", got)
	}
}

// Healing a key that does not exist is a typo, not a repair — refuse rather
// than create an orphan object nothing references.
func TestHealAssetMissingKeyRefused(t *testing.T) {
	be := tempStore(t)
	_, err := healAsset(context.Background(), be, "assets/ab/0123456789abcdef.mp4", healSourceFile(t, "FIXED"), false, false)
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v, want missing-key refusal", err)
	}
}

// Only well-formed assets/ keys are heal-able — anything else risks
// clobbering packs or drr.db.
func TestHealAssetRejectsNonAssetKey(t *testing.T) {
	be := tempStore(t)
	for _, key := range []string{"drr.db", "packs/0.gz", "assets/../drr.db", "assets/zz/nothex.mp4"} {
		if _, err := healAsset(context.Background(), be, key, healSourceFile(t, "X"), true, false); err == nil {
			t.Errorf("key %q accepted, want rejection", key)
		}
	}
}

// A zero-byte source is refused: heal must never republish an empty object over
// a (possibly still-serviceable) existing one. The stored bytes stay untouched
// and AssetPut is never reached.
func TestHealAssetRejectsZeroByteSource(t *testing.T) {
	be := tempStore(t)
	const key = "assets/5a/5ab110f6bbe86ae8.mp4"
	if err := be.AssetPut(context.Background(), key, strings.NewReader("ORIGINAL")); err != nil {
		t.Fatalf("seed: %v", err)
	}

	_, err := healAsset(context.Background(), be, key, healSourceFile(t, ""), false, false)
	if err == nil || !strings.Contains(err.Error(), "zero-byte") {
		t.Fatalf("err = %v, want a zero-byte refusal", err)
	}
	if got := string(readKey(t, be, key)); got != "ORIGINAL" {
		t.Errorf("stored body = %q, want unchanged ORIGINAL", got)
	}
}

// --create re-creates a referenced-but-deleted key (e.g. an operator removed a
// broken object before the repair): the explicit flag keeps the default
// typo-guard while allowing the legitimate case.
func TestHealAssetCreateFlagAllowsMissingKey(t *testing.T) {
	be := tempStore(t)
	const key = "assets/ab/0123456789abcdef.mp4"
	if _, err := healAsset(context.Background(), be, key, healSourceFile(t, "FIXED"), true, false); err != nil {
		t.Fatalf("healAsset --create: %v", err)
	}
	if got := string(readKey(t, be, key)); got != "FIXED" {
		t.Errorf("stored body = %q, want FIXED", got)
	}
}

// --dry-run must report the write and touch nothing. The old/new sizes are the
// point: a size-changing heal moves the owning feed's ab, so an operator has
// to be able to see the delta before committing to it.
func TestAssetHealDryRunWritesNothing(t *testing.T) {
	be := tempStore(t)
	const key = "assets/5a/5ab110f6bbe86ae8.mp4"
	if err := be.AssetPut(context.Background(), key, strings.NewReader("BROKEN")); err != nil {
		t.Fatalf("seed: %v", err)
	}

	out := captureCmdStdout(t)
	if _, err := healAsset(context.Background(), be, key, healSourceFile(t, "FIXEDBYTES"), false, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	body := out.String()
	for _, want := range []string{key, "exists: true", "6 -> 10", "dry run"} {
		if !strings.Contains(body, want) {
			t.Errorf("dry-run report missing %q:\n%s", want, body)
		}
	}
	if got := string(readKey(t, be, key)); got != "BROKEN" {
		t.Errorf("dry run overwrote the object: %q, want the original BROKEN", got)
	}
}

// The --create dry run must say so, and still write nothing.
func TestAssetHealDryRunCreate(t *testing.T) {
	be := tempStore(t)
	out := captureCmdStdout(t)
	const key = "assets/cd/fedcba9876543210.webp"
	if _, err := healAsset(context.Background(), be, key, healSourceFile(t, "NEW"), true, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !strings.Contains(out.String(), "would be CREATED") {
		t.Errorf("missing the create notice:\n%s", out.String())
	}
	rc, err := getOptional(context.Background(), be, key)
	if err != nil {
		t.Fatal(err)
	}
	if rc != nil {
		rc.Close()
		t.Error("dry run created the object")
	}
}

// healedStore seeds feed 0 with one article whose content references key, an
// asset its own upload stored with body: the write phase measured the file
// and charged its size to the feed (D3).
func healedStore(t *testing.T, key, body string) {
	t.Helper()
	db, _, dir := setupTestDB(t)
	f := &Feed{Title: "Media", URL: "https://m.example/feed"}
	seedFeed(t, db, f)
	p := filepath.Join(dir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	err := withDB(true, func(ctx context.Context, db *DB) error {
		prep, err := engine.Prepare(engine.ArticleData{FeedID: f.id, FetchedAt: 1_700_000_000, Title: "pic",
			Content: `<p><img src="` + key + `"></p>`}, gzip.NewWriter(io.Discard))
		if err != nil {
			return err
		}
		if _, err := db.Tx().Append(ctx, 1_700_000_000, []*engine.Prepared{prep}, map[string]int64{key: int64(len(body))}); err != nil {
			return err
		}
		return db.Commit(ctx)
	})
	if err != nil {
		t.Fatalf("seed the article: %v", err)
	}
}

// feedAssetBytes is a feed's ab, read in its own session.
func feedAssetBytes(t *testing.T, id int) int64 {
	t.Helper()
	ch, err := reopenDB(t).FeedByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return ch.AssetBytes
}

// asset heal books the healed object's new size (spec §3.4, D43): the owning
// feed's ab moves by the delta, gen moves (ab is in /api/state and nothing
// else changes), and the store still checks clean.
func TestAssetHealBooksTheNewSizeToTheOwner(t *testing.T) {
	const key = "assets/5a/5ab110f6bbe86ae8.mp4"
	healedStore(t, key, "BROKEN")
	if ab := feedAssetBytes(t, 0); ab != 6 {
		t.Fatalf("premise: ab = %d, want the 6 bytes the upload stored", ab)
	}
	gen := storeGen(t)
	if err := (&AssetHealCmd{Key: key, File: healSourceFile(t, "FIXED-AND-LONGER")}).Run(); err != nil {
		t.Fatalf("asset heal: %v", err)
	}
	if ab := feedAssetBytes(t, 0); ab != 16 {
		t.Errorf("ab after the heal = %d, want 16 (the healed object's size)", ab)
	}
	if got := storeGen(t); got <= gen {
		t.Errorf("gen %d → %d, want it to move (D43)", gen, got)
	}
	assertStoreClean(t)
}

// A key no article references has no asset_refs row: the heal (here a
// --create) writes the file, says it booked nothing, and moves nothing.
func TestAssetHealOfAnUnreferencedKeyBooksNothing(t *testing.T) {
	_, _, dir := setupTestDB(t)
	const key = "assets/cd/fedcba9876543210.webp"
	gen := storeGen(t)
	logs := captureLogs(t)
	if err := (&AssetHealCmd{Key: key, File: healSourceFile(t, "NEW"), Create: true}).Run(); err != nil {
		t.Fatalf("asset heal --create: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(key))); err != nil || string(got) != "NEW" {
		t.Fatalf("healed file = %q, %v; want NEW", got, err)
	}
	if got := storeGen(t); got != gen {
		t.Errorf("gen %d → %d for a key nothing references, want it unchanged", gen, got)
	}
	if !strings.Contains(logs.String(), "not referenced") {
		t.Errorf("logs:\n%s\nwant the no-accounting note", logs)
	}
	assertStoreClean(t)
}

// --dry-run writes nothing, so it books nothing.
func TestAssetHealDryRunBooksNothing(t *testing.T) {
	const key = "assets/5a/5ab110f6bbe86ae8.mp4"
	healedStore(t, key, "BROKEN")
	gen := storeGen(t)
	captureCmdStdout(t)
	if err := (&AssetHealCmd{Key: key, File: healSourceFile(t, "FIXED-AND-LONGER"), DryRun: true}).Run(); err != nil {
		t.Fatalf("asset heal --dry-run: %v", err)
	}
	if ab := feedAssetBytes(t, 0); ab != 6 {
		t.Errorf("ab after a dry run = %d, want 6", ab)
	}
	if got := storeGen(t); got != gen {
		t.Errorf("gen %d → %d after a dry run", gen, got)
	}
}

// A booking that fails (here the store is busy) leaves the file healed but
// asset_refs.size and ab at the old size. They still agree with each other,
// so store check cannot see the drift and --repair would not fix it: the
// error must say the file is healed and name the re-run, which writes the
// same bytes and books the size. It wraps the cause, so a busy store exits 3.
func TestAssetHealBookingFailureNamesTheRerun(t *testing.T) {
	const key = "assets/5a/5ab110f6bbe86ae8.mp4"
	healedStore(t, key, "BROKEN")
	src := healSourceFile(t, "FIXED-AND-LONGER")
	release := holdStoreLock(t)
	err := (&AssetHealCmd{Key: key, File: src}).Run()
	if err == nil || exitCodeFor(err) != exitLocked {
		t.Fatalf("asset heal on a busy store = %v (exit %d), want the busy error (exit %d)", err, exitCodeFor(err), exitLocked)
	}
	for _, want := range []string{"is healed on disk", "re-run the same drr asset heal command"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "--repair") {
		t.Errorf("error %q points at --repair, which cannot see this drift", err)
	}
	if got, _ := os.ReadFile(filepath.Join(globals.Store, filepath.FromSlash(key))); string(got) != "FIXED-AND-LONGER" {
		t.Fatalf("file = %q, want the healed bytes", got)
	}
	release()
	if ab := feedAssetBytes(t, 0); ab != 6 {
		t.Fatalf("premise: ab = %d after the failed booking, want the old 6", ab)
	}
	if err := (&AssetHealCmd{Key: key, File: src}).Run(); err != nil {
		t.Fatalf("the re-run: %v", err)
	}
	if ab := feedAssetBytes(t, 0); ab != 16 {
		t.Errorf("ab after the re-run = %d, want 16", ab)
	}
	assertStoreClean(t)
}

// /assets/ serves a key as the type its extension names (spec §3.6), so the
// dry run reports that type, not the host's mime database's: `.es` is
// text/javascript in some /etc/mime.types and an opaque download here. Nor
// does it tell the operator to purge a CDN edge drr does not have.
func TestAssetHealDryRunReportsTheServedType(t *testing.T) {
	be := tempStore(t)
	for key, want := range map[string]string{
		"assets/cd/fedcba9876543210.webp": "served as: image/webp",
		"assets/cd/fedcba9876543210.es":   "served as: application/octet-stream",
	} {
		out := captureCmdStdout(t)
		if _, err := healAsset(context.Background(), be, key, healSourceFile(t, "NEW"), true, true); err != nil {
			t.Fatalf("dry run %s: %v", key, err)
		}
		if body := out.String(); !strings.Contains(body, want) || strings.Contains(body, "CDN") {
			t.Errorf("dry run for %s:\n%s\nwant %q and no CDN advice", key, body, want)
		}
	}
}

// The asset store keeps no Content-Type, so a flag that set one would be a
// lie: `drr asset heal --content-type` is refused at parse time.
func TestAssetHealHasNoContentTypeFlag(t *testing.T) {
	file := healSourceFile(t, "X")
	if _, _, err := parseCLI(t, "asset", "heal", "--content-type", "video/webm", "assets/ab/0123456789abcdef.mp4", file); err == nil {
		t.Fatal("asset heal accepted --content-type, want an unknown-flag error")
	}
	if _, _, err := parseCLI(t, "asset", "heal", "assets/ab/0123456789abcdef.mp4", file); err != nil {
		t.Fatalf("asset heal <key> <file>: %v", err)
	}
}

// heal never creates a store: a mistyped -o fails naming the dir and leaves
// nothing behind, with or without --create or --dry-run (openStore would have
// built drr.db, packs/ and assets/).
func TestAssetHealRefusesMissingStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "typo")
	testGlobals(t, Globals{Store: dir})
	for _, cmd := range []AssetHealCmd{
		{Key: "assets/ab/0123456789abcdef.mp4", File: healSourceFile(t, "X")},
		{Key: "assets/ab/0123456789abcdef.mp4", File: healSourceFile(t, "X"), Create: true},
		{Key: "assets/ab/0123456789abcdef.mp4", File: healSourceFile(t, "X"), DryRun: true},
	} {
		err := cmd.Run()
		if err == nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("Run(%+v) = %v, want an error naming %s", cmd, err, dir)
		}
		if _, serr := os.Stat(dir); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("Run(%+v) created %s (stat err %v)", cmd, dir, serr)
		}
	}
}
