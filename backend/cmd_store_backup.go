package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"drr/engine"
)

// StoreBackupCmd is `drr store backup DIR [--assets]` (D78): an online,
// consistent backup of the data dir, taken while drr serves and fetches.
// DIR/drr.db is one snapshot of the database (engine BackupTo, VACUUM INTO),
// compact, fsynced, and published only once complete. With
// --assets, every asset key that snapshot references is hard-linked (or,
// across filesystems, copied) into DIR/assets/ from the live tree: the
// snapshot is taken first and its own asset_refs name the files, so the pair
// is the snapshot's, whatever the fetch loop adds or sweeps meanwhile. A key whose file is gone by the time
// it is linked (a sweep after the snapshot, or a store inconsistency) is a
// warning, not a failure: the command exits 0. That warning is the only
// report of the absent file: `drr store check` on the copy judges its
// database and never stats an asset file. It never creates a store
// (requireExistingStore).
type StoreBackupCmd struct {
	Dir    string `arg:"" help:"Directory to write the backup into (DIR/drr.db, with --assets DIR/assets/): created when missing, refused when it already holds a drr.db."`
	Assets bool   `help:"Also link (or copy) every referenced asset into DIR/assets/."`
}

// Run takes the snapshot, then the assets. It runs under
// signal.NotifyContext, as store check does: a ^C during the copy interrupts
// VACUUM INTO and BackupTo removes the partial file; one during the linking
// stops it with the error.
func (o *StoreBackupCmd) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := requireExistingStore("store backup"); err != nil {
		return err
	}
	// A backup dir is a data dir to restore and to check (`drr -o DIR store
	// check`), and openDB refuses these in one.
	if strings.ContainsAny(o.Dir, "?#%") {
		return fmt.Errorf("backup dir %q: '?', '#' and '%%' are not allowed in the path", o.Dir)
	}
	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.Dir, 0o750); err != nil {
		return fmt.Errorf("backup dir: %w", err)
	}
	snapshot := filepath.Join(o.Dir, engine.FileName)
	n, err := st.BackupTo(ctx, snapshot)
	if err != nil {
		return notBusy(err)
	}
	if !o.Assets {
		_, err = fmt.Fprintf(stdout, "backup %s: drr.db %d bytes, assets not linked (no --assets)\n", o.Dir, n)
		return err
	}
	files, missing, err := backupAssets(ctx, st.Dir(), o.Dir, snapshot)
	if err != nil {
		return notBusy(err)
	}
	_, err = fmt.Fprintf(stdout, "backup %s: drr.db %d bytes, assets %d files (%d missing)\n", o.Dir, n, files, missing)
	return err
}

// notBusy keeps a refused target from exiting 3: os.ErrExist is the store's
// lock alone (engine.ErrBusy, exit 3), and a backup target that already
// exists is an operator's choice of DIR, so it is reported as a plain error
// (exit 1) with the same message.
func notBusy(err error) error {
	if errors.Is(err, fs.ErrExist) && !errors.Is(err, engine.ErrBusy) {
		return errors.New(err.Error() + " (a backup never overwrites a file; choose a new DIR)")
	}
	return err
}

// backupAssets links every key the snapshot references from storeDir's
// assets/ into backupDir's, then fsyncs every directory it linked into, so
// the backup's entries are durable when the command reports them. It returns
// the files linked and the keys it could not link: a missing file, or an
// asset_refs key outside the key grammar (store check reports that row), each
// warned on stderr. Any other failure stops it.
func backupAssets(ctx context.Context, storeDir, backupDir, snapshot string) (files, missing int, err error) {
	keys, err := engine.ReferencedAssetKeys(ctx, snapshot)
	if err != nil {
		return 0, 0, err
	}
	dirs := map[string]bool{}
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return files, missing, err
		}
		src, err := engine.AssetPath(storeDir, key)
		if err != nil {
			slog.Warn(fmt.Sprintf("backup: asset %s is referenced but not an asset key; not linked", key))
			missing++
			continue
		}
		dst, err := engine.AssetPath(backupDir, key)
		if err != nil {
			return files, missing, err
		}
		switch err := linkOrCopy(src, dst); {
		case errors.Is(err, fs.ErrNotExist):
			slog.Warn(fmt.Sprintf("backup: asset %s is referenced but missing", key))
			missing++
		case err != nil:
			return files, missing, fmt.Errorf("backup: asset %s: %w", key, err)
		default:
			files++
			dirs[filepath.Dir(dst)] = true
		}
	}
	if files > 0 {
		dirs[filepath.Join(backupDir, "assets")] = true
		dirs[backupDir] = true
	}
	for d := range dirs {
		if err := engine.SyncDir(d); err != nil {
			return files, missing, err
		}
	}
	return files, missing, nil
}

// hardLink is os.Link; TestLinkOrCopyFallsBack makes it fail to reach the
// copy, since no portable real condition refuses a link a copy would not.
var hardLink = os.Link

// linkOrCopy puts src's bytes at dst (D78): a hard link where the filesystem
// allows one, else a copy, created exclusive, written and fsynced (a failed
// copy removes what it wrote). dst's directory is created 0o750 when missing,
// once src is known to exist, so a missing key leaves no empty shard behind.
// A dst that exists is never written, only refused: a re-run's link shares
// the live file's inode, so writing through it would change the live store's
// asset. A link is a snapshot: drr never changes an asset file in place (temp
// file and rename, `drr asset heal` included), and the sweep's unlink leaves
// the backup's name. A missing src is an error wrapping fs.ErrNotExist.
func linkOrCopy(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	lerr := hardLink(src, dst)
	if lerr == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return fmt.Errorf("%w (the link failed: %s)", err, lerr.Error())
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("copy to %s: %w", dst, err)
	}
	return nil
}
