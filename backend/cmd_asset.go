package main

import (
	"context"
	"fmt"
	"log/slog"
	"mime"
	"os"
	"path"

	"drr/engine"
	"drr/store"
)

// AssetGroup hosts operator tooling for the self-hosted assets/ store prefix.
type AssetGroup struct {
	Heal AssetHealCmd `cmd:"" help:"Overwrite an existing assets/ object's bytes in place (repair a published-broken asset)."`
}

// assetKeyRe is engine.AssetKeyRe, the strict assets/ key grammar (until
// step 2's final sweep, 2d.5): contentHashKey's assets/<2-hex>/<16-hex><ext>
// shape (extension optional). Anything else — packs/, drr.db, traversal
// attempts — is refused outright.
var assetKeyRe = engine.AssetKeyRe

// AssetHealCmd replaces a published asset's bytes under its existing key.
// Articles are immutable and reference the content-hash key forever, so
// repairing a broken published asset (e.g. a truncated video that slipped
// through) means overwriting that key in place — a deliberate, operator-driven
// break of the hash==bytes invariant. Readers that already cached the broken
// bytes (immutable Cache-Control + the service worker's assets bucket) keep
// them; new readers get the repaired object.
type AssetHealCmd struct {
	Key         string `arg:"" help:"Store key to overwrite (assets/<2-hex>/<16-hex><ext>)."`
	File        string `arg:"" type:"existingfile" help:"File whose bytes replace the object."`
	ContentType string `help:"Content-Type to store (default: derived from the key extension)."`
	Create      bool   `help:"Also allow writing a key that does not exist — for re-creating a referenced-but-deleted object. Off by default so a typo'd key can't create an orphan."`
	DryRun      bool   `short:"n" name:"dry-run" help:"Report what would be written (key, whether it exists, old/new size, content-type) and exit without touching the store."`
}

func (o *AssetHealCmd) Run() error {
	ctx := context.Background()
	be, err := store.Open(ctx, globals.Store)
	if err != nil {
		return err
	}
	defer be.Close()
	size, err := healAsset(ctx, be, o.Key, o.File, o.ContentType, o.Create, o.DryRun)
	if err != nil || o.DryRun {
		return err
	}
	return bookHealedSize(ctx, o.Key, size)
}

// bookHealedSize records a healed asset's new size (spec §3.4): one write
// transaction sets asset_refs.size, moves the owning feed's ab by the
// difference when articles still reference the key, and bumps gen (D43: ab is
// in /api/state and nothing else changes), so ab stays the owner sum that
// `drr store check` compares it with. A key no article references has no row,
// and nothing is booked. The bytes are already on disk when this runs. If the
// booking fails, asset_refs.size and ab both still hold the old size and
// agree with each other, so the store check (which never stats an asset file)
// cannot see the drift and --repair cannot fix it: the error names the re-run
// instead, which rewrites the same bytes and books the size.
func bookHealedSize(ctx context.Context, key string, size int64) error {
	var found bool
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var err error
		if found, err = db.Tx().SetAssetSize(ctx, key, size); err != nil {
			return err
		}
		return db.Commit(ctx)
	})
	if err != nil {
		return fmt.Errorf("asset %q is healed on disk, but booking its new size failed, so the owning feed's ab still counts the old one; re-run the same drr asset heal command to book it (rewriting the same bytes is harmless): %w", key, err)
	}
	if !found {
		slog.Info("healed asset is not referenced by any article; no size to book", "key", key)
	}
	return nil
}

// healAsset validates the key, requires the object to already exist unless
// create is set (a missing key is usually a typo, and creating it would orphan
// an object nothing references — but a referenced-but-deleted key is
// legitimately re-created), and overwrites it with the file's bytes and the
// given or derived Content-Type. It returns the file's size, which the caller
// books (bookHealedSize) unless this was a dry run.
func healAsset(ctx context.Context, be store.Backend, key, file, contentType string, create, dryRun bool) (int64, error) {
	if !assetKeyRe.MatchString(key) {
		return 0, fmt.Errorf("key %q is not an assets/<2-hex>/<16-hex><ext> key", key)
	}
	// One Stat answers both questions. Existence, because a nil error proves
	// presence and fs.ErrNotExist proves absence — anything else is "could not
	// tell", which must NOT read as "does not exist" here: --create would then
	// happily publish a brand-new object over a transient outage. And oldSize,
	// because a heal that CHANGES the size moves the owning feed's ab (booked
	// by the caller), so both numbers belong in the log line and in the
	// preview. (This used to be a body-carrying Get plus a Stat — two
	// round-trips, the first pulling bytes only to drop them.)
	oldSize, exists, err := store.StatOptional(ctx, be, key)
	switch {
	case err != nil:
		return 0, fmt.Errorf("check %q: %w", key, err)
	case exists:
	case !create:
		return 0, fmt.Errorf("key %q does not exist — pass --create if an article really references it", key)
	default:
		oldSize = 0
	}

	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(key))
	}
	f, err := os.Open(file)
	if err != nil {
		return 0, fmt.Errorf("open %q: %w", file, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat %q: %w", file, err)
	}
	if fi.Size() == 0 {
		return 0, fmt.Errorf("%q is empty — refusing to publish a zero-byte asset", file)
	}
	if dryRun {
		fmt.Fprintf(stdout, "key: %s\n", key)
		fmt.Fprintf(stdout, "  exists: %t%s\n", exists, map[bool]string{true: "", false: " (would be CREATED)"}[exists])
		fmt.Fprintf(stdout, "  bytes: %d -> %d (delta %+d)\n", oldSize, fi.Size(), fi.Size()-oldSize)
		fmt.Fprintf(stdout, "  content-type: %s\n", contentType)
		fmt.Fprintf(stdout, "  after writing you MUST purge this exact URL on the CDN edge, or the old bytes keep serving\n")
		fmt.Fprintln(stdout, "(dry run — nothing was written)")
		return fi.Size(), nil
	}
	if err := be.AtomicPut(ctx, key, f, store.ObjectMeta{ContentType: contentType}); err != nil {
		return 0, fmt.Errorf("store %q: %w", key, err)
	}
	// old_bytes/new_bytes keep the change auditable; the owning feed's ab
	// moves by the same delta when the caller books the new size.
	slog.Info("asset healed", "key", key, "old_bytes", oldSize, "new_bytes", fi.Size(),
		"delta_bytes", fi.Size()-oldSize, "content_type", contentType)
	// The heal overwrites an existing content-hash key in place — the one
	// asset write that reuses a name. A CDN edge fronting the store caches
	// asset keys under a year-long immutable TTL, so the heal stays invisible
	// there (HEAD and GET cached separately) until that exact URL is purged.
	slog.Warn("healed key overwrote published bytes: purge this URL on the CDN edge or the old bytes keep serving", "key", key)
	return fi.Size(), nil
}
