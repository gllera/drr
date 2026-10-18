package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"drr/engine"
)

// AssetGroup hosts operator tooling for the self-hosted assets/ tree.
type AssetGroup struct {
	Heal AssetHealCmd `cmd:"" help:"Overwrite an existing assets/ object's bytes in place (repair a broken asset)."`
}

// AssetHealCmd replaces an asset's bytes under its existing key. Articles are
// immutable and reference the content-hash key forever, so repairing a broken
// asset (e.g. a truncated video that slipped through) means overwriting that
// key in place — a deliberate, operator-driven break of the hash==bytes
// invariant. /assets/ serves the key with the Content-Type its extension
// names (spec §3.6), so the heal has no type to set. Readers that already
// cached the broken bytes (immutable Cache-Control + the service worker's
// asset bucket) keep them; new readers get the repaired object.
type AssetHealCmd struct {
	Key    string `arg:"" help:"Key to overwrite (assets/<2-hex>/<16-hex><ext>)."`
	File   string `arg:"" type:"existingfile" help:"File whose bytes replace the object."`
	Create bool   `help:"Also allow writing a key that does not exist — for re-creating a referenced-but-deleted object. Off by default so a typo'd key can't create an orphan."`
	DryRun bool   `short:"n" name:"dry-run" help:"Report what would be written (key, whether it exists, old/new size, the type /assets/ serves it as) and exit without touching the store."`
}

func (o *AssetHealCmd) Run() error {
	ctx := context.Background()
	// Like storeCheck, never create a store: openStore would MkdirAll the dir
	// and build drr.db, so a mistyped -o (or --dry-run) would leave a fresh
	// store behind. The old asset-store open stat-checked the dir the same way.
	if _, err := os.Stat(filepath.Join(globals.Store, engine.FileName)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("no drr store in %s (check -o or DRR_STORE; asset heal never creates one): %w", globals.Store, err)
		}
		return err
	}
	// The process store (db.go's memo owns it; no Close here).
	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	size, err := healAsset(ctx, st, o.Key, o.File, o.Create, o.DryRun)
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
// legitimately re-created), and overwrites it with the file's bytes. It
// returns the file's size, which the caller books (bookHealedSize) unless this
// was a dry run.
func healAsset(ctx context.Context, st *engine.Store, key, file string, create, dryRun bool) (int64, error) {
	if !engine.AssetKeyRe.MatchString(key) {
		return 0, fmt.Errorf("key %q is not an assets/<2-hex>/<16-hex><ext> key", key)
	}
	// One Stat answers both questions. Existence, because a nil error proves
	// presence and fs.ErrNotExist proves absence — anything else is "could not
	// tell", which must NOT read as "does not exist" here: --create would then
	// write a brand-new object over a transient error. And oldSize, because a
	// heal that CHANGES the size moves the owning feed's ab (booked by the
	// caller), so both numbers belong in the log line and in the preview.
	oldSize, exists, err := st.AssetStatOptional(ctx, key)
	switch {
	case err != nil:
		return 0, fmt.Errorf("check %q: %w", key, err)
	case exists:
	case !create:
		return 0, fmt.Errorf("key %q does not exist — pass --create if an article really references it", key)
	default:
		oldSize = 0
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
		return 0, fmt.Errorf("%q is empty — refusing to write a zero-byte asset", file)
	}
	served := assetContentType(key)
	if dryRun {
		fmt.Fprintf(stdout, "key: %s\n", key)
		fmt.Fprintf(stdout, "  exists: %t%s\n", exists, map[bool]string{true: "", false: " (would be CREATED)"}[exists])
		fmt.Fprintf(stdout, "  bytes: %d -> %d (delta %+d)\n", oldSize, fi.Size(), fi.Size()-oldSize)
		fmt.Fprintf(stdout, "  served as: %s (from the key's extension)\n", served)
		fmt.Fprintln(stdout, "(dry run — nothing was written)")
		return fi.Size(), nil
	}
	if err := st.AssetPut(ctx, key, f); err != nil {
		return 0, fmt.Errorf("store %q: %w", key, err)
	}
	// old_bytes/new_bytes keep the change auditable; the owning feed's ab
	// moves by the same delta when the caller books the new size.
	slog.Info("asset healed", "key", key, "old_bytes", oldSize, "new_bytes", fi.Size(),
		"delta_bytes", fi.Size()-oldSize, "served_as", served)
	// The heal overwrites an existing content-hash key in place — the one
	// asset write that reuses a name. /assets/ serves keys as immutable, so a
	// browser or the reader's service worker that already holds the old bytes
	// keeps them until its cache drops the entry.
	slog.Warn("healed key overwrote existing bytes: readers that already cached this key keep the old bytes until their cache drops it", "key", key)
	return fi.Size(), nil
}
