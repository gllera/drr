package importer

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// The entries `drr import srr` creates in its target <dir> (design §2.1). A
// failed run can leave .import/, and — only beside it — packs/ and assets/;
// drr.db appears last, at the commit point.
const (
	importDirName = ".import"
	packsName     = "packs"
	assetsName    = "assets"
	// dbName is sqlstore.FileName, spelled out: the importer's import
	// allowlist has drr/engine but not drr/sqlstore.
	dbName = "drr.db"
)

// The labels publish passes to the publishHook test seam, each right after
// its action succeeded (design §2.1, steps 10–17).
const (
	hookClosed      = "closed"
	hookWALChecked  = "walChecked"
	hookSynced      = "synced"
	hookIdentity    = "identity"
	hookPacksMoved  = "packsMoved"
	hookAssetsMoved = "assetsMoved"
	hookDirSynced   = "dirSynced"
	hookDBMoved     = "dbMoved"
	hookDone        = "done"
)

// ErrNotLinux is every directory primitive's answer off Linux: syncfs and
// renameat2 are Linux-only (spec §6).
var ErrNotLinux = errors.New("drr import srr requires Linux")

// busyError is the one directory-protocol error that wraps os.ErrExist,
// which drr's exit-code mapping reads as "another process holds it" (D7,
// exit 3). (An engine ErrBusy on .import/drr.db passes through unchanged:
// another process — an operator's store check of .import — does hold it.)
func busyError(dir string) error {
	return fmt.Errorf("another drr import srr is running on %s: %w", dir, os.ErrExist)
}

// sysErr wraps a directory-protocol syscall error. EEXIST and ENOTEMPTY both
// satisfy os.ErrExist, which only the lock may claim (exit 3), so such a cause
// is flattened into the text (exit 1, a publish conflict); every other cause
// stays wrapped (ENOENT and EACCES keep exit 5).
func sysErr(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s: %s", op, err.Error())
	}
	return fmt.Errorf("%s: %w", op, err)
}

// existingDir resolves a flag's directory: absolute, symlinks evaluated. A
// missing or empty one is a refusal — the importer never creates its target
// (spec §6), and an empty path would otherwise resolve to the working
// directory. missing is the refusal's remedy.
func existingDir(flag, p, missing string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("%s is empty: name a directory", flag)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", sysErr(flag+" "+p, err)
	}
	fi, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s %s does not exist: %s", flag, p, missing)
	}
	if err != nil {
		return "", sysErr(flag+" "+p, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s %s is not a directory", flag, p)
	}
	r, err := filepath.EvalSymlinks(abs)
	return r, sysErr(flag+" "+p, err)
}

// within reports whether path a is b or lies inside it (both resolved).
func within(a, b string) bool {
	rel, err := filepath.Rel(b, a)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolveDirs is design §2.1 steps 1–2: <dir> exists and is a writable
// directory; --from exists and is a directory; the two are disjoint after
// EvalSymlinks (D66-imp-c). It returns the resolved <dir>.
func resolveDirs(dir, from string) (string, error) {
	rdir, err := existingDir("-o", dir, "create it first (drr import srr never creates it)")
	if err != nil {
		return "", err
	}
	if err := checkWritable(rdir); err != nil {
		return "", sysErr("-o "+dir+" is not writable by this user", err)
	}
	rfrom, err := existingDir("--from", from, "it is not an srr store directory")
	if err != nil {
		return "", err
	}
	if within(rdir, rfrom) || within(rfrom, rdir) {
		return "", fmt.Errorf("-o %s and --from %s overlap (%s, %s): the drr data dir and the srr store must be disjoint", dir, from, rdir, rfrom)
	}
	return rdir, nil
}

// leftovers is what a failed run left in <dir> (design §2.2).
type leftovers struct{ importDir, packs, assets bool }

// checkContents is design §2.1 step 4 (D66-imp-c): <dir> may hold only real
// directories named .import, packs and assets, and packs/assets only beside
// .import; drr.db refuses outright. It reads only.
func checkContents(dir string) (leftovers, error) {
	var lo leftovers
	entries, err := os.ReadDir(dir)
	if err != nil {
		return lo, sysErr("read "+dir, err)
	}
	var (
		hasDB            bool
		foreign, notDirs []string
	)
	for _, e := range entries {
		name := e.Name()
		switch name {
		case dbName:
			hasDB = true
			continue
		case importDirName, packsName, assetsName:
		default:
			foreign = append(foreign, name)
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return lo, sysErr("stat "+filepath.Join(dir, name), err)
		}
		if !fi.IsDir() {
			notDirs = append(notDirs, name)
			continue
		}
		switch name {
		case importDirName:
			lo.importDir = true
		case packsName:
			lo.packs = true
		case assetsName:
			lo.assets = true
		}
	}
	if hasDB {
		msg := fmt.Sprintf("%s already holds a drr store (drr.db): drr import srr builds only into a directory without one", dir)
		if lo.importDir && emptyDir(filepath.Join(dir, importDirName)) {
			msg += fmt.Sprintf("; drr.db beside an empty .import/ is a completed import: rmdir %s, then drr -o %s store check",
				filepath.Join(dir, importDirName), dir)
		}
		return lo, errors.New(msg)
	}
	var problems []string
	if len(foreign) > 0 {
		problems = append(problems, "entries drr import srr did not create: "+strings.Join(foreign, ", "))
	}
	for _, n := range notDirs {
		problems = append(problems, n+" is not a directory (a file or a symlink): move it away")
	}
	if !lo.importDir {
		if lo.packs {
			problems = append(problems, "packs/ is not a leftover of drr import srr (no .import/ beside it): move it away")
		}
		if lo.assets {
			problems = append(problems, "assets/ is not a leftover of drr import srr (no .import/ beside it): move it away")
		}
	}
	if len(problems) > 0 {
		return lo, fmt.Errorf("%s must be empty apart from a failed import's leftovers (.import/, and packs/ and assets/ beside it): %s",
			dir, strings.Join(problems, "; "))
	}
	return lo, nil
}

func emptyDir(p string) bool {
	entries, err := os.ReadDir(p)
	return err == nil && len(entries) == 0
}

// removeAll is os.RemoveAll; a test swaps it to observe clearLeftovers' order
// and to stop it part-way, as a crash inside the deletion would.
var removeAll = os.RemoveAll

// clearLeftovers is design §2.1 step 6: packs, then assets, then .import
// LAST, so a crash inside the deletion still leaves a shape step 4 accepts.
// Its errors go through sysErr: an ENOTEMPTY from RemoveAll (something
// refilling the directory) must not read as the lock's os.ErrExist (IMP-o).
func clearLeftovers(dir string, lo leftovers) error {
	for _, e := range []struct {
		name    string
		present bool
	}{{packsName, lo.packs}, {assetsName, lo.assets}, {importDirName, lo.importDir}} {
		if !e.present {
			continue
		}
		p := filepath.Join(dir, e.name)
		if err := removeAll(p); err != nil {
			return sysErr("clear a failed import's "+p, err)
		}
		slog.Info("cleared a failed import's leftover", "path", p)
	}
	return nil
}

// dirSize is the bytes under p, for the "left for inspection" note.
func dirSize(p string) int64 {
	var n int64
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// leftForInspection decorates a failure that leaves .import/ behind (design
// §2.2: no automatic cleanup; the next run clears it).
func leftForInspection(err error, dir string) error {
	p := filepath.Join(dir, importDirName)
	return fmt.Errorf("%w (the failed import is left in %s, %d bytes: inspect it with drr -o %s store check; a re-run clears it)",
		err, p, dirSize(p), p)
}

// protocol is the caller's part of the directory protocol: preflight is step
// 5 (read-only on both sides), build is steps 8–9 — it fills the .import
// directory it is given and returns the closer that ends its store (step 10),
// which runProtocol also calls when build fails.
type protocol struct {
	preflight   func() error
	build       func(importDir string) (closer func() error, err error)
	publishHook func(after string) error
}

// runProtocol runs design §2.1 on <dir>: steps 0–4 refuse without writing,
// step 5 is preflight, 6 clears a failed run's leftovers, 7 creates .import,
// 8–9 are build, 10–17 publish. It returns the publish warnings (a failed
// rmdir of the empty .import/ after the commit point).
func runProtocol(dir, from string, p protocol) ([]string, error) {
	if err := platformCheck(); err != nil {
		return nil, err
	}
	rdir, err := resolveDirs(dir, from)
	if err != nil {
		return nil, err
	}
	w, err := openWorkdir(rdir)
	if err != nil {
		return nil, err
	}
	defer w.close()
	if err := w.lock(); err != nil {
		return nil, err
	}
	lo, err := checkContents(rdir)
	if err != nil {
		return nil, err
	}
	if p.preflight != nil {
		if err := p.preflight(); err != nil {
			return nil, err
		}
	}
	if err := clearLeftovers(rdir, lo); err != nil {
		return nil, err
	}
	if err := w.makeImport(); err != nil {
		return nil, leftForInspection(err, rdir)
	}
	closer, err := p.build(filepath.Join(rdir, importDirName))
	if err != nil {
		if closer != nil {
			if cerr := closer(); cerr != nil {
				err = errors.Join(err, fmt.Errorf("close the import's store: %w", cerr))
			}
		}
		return nil, leftForInspection(err, rdir)
	}
	warnings, committed, err := w.publish(closer, p.publishHook)
	if err != nil && !committed {
		return nil, leftForInspection(err, rdir)
	}
	return warnings, err
}
