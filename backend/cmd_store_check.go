package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"drr/engine"
	"drr/sqlstore"
)

// StoreCheckCmd is `drr store check [--repair]` (spec §2.4): drr.db's
// integrity_check, every article row against its pack member, rows past a
// pack's end, the FTS rowid set, every feed and watch-rule counter, asset
// references and ab, and the watch-hit read mirror, all in one read
// transaction, plus the two crash-residue probes (warnings, never failures).
// The report goes to stdout. A report with errors exits 4 (errValidation), so
// a cron health check can tell "the store is inconsistent" from "the store is
// busy" (3) and "the store could not be read" (5). A data dir with no drr.db
// is the last of those: this command never creates a store (PROPOSED D72).
type StoreCheckCmd struct {
	Repair bool `help:"Also repair what a recount can fix, in one write transaction: every feed and watch-rule counter, every existing asset reference count, ab, the watch-hit read flags, orphan hits and the title index. Then sweep unreferenced assets and check again. Refuses, writing nothing, when drr.db fails its integrity check or a live article's member is unreadable."`
}

// Run prints the report and exits by it. It runs under signal.NotifyContext,
// as fetch, serve and mcp do: a ^C before a repair's COMMIT rolls the repair
// back, and a ^C after it lets the sweep and the re-check finish (Store.Repair
// runs them on an uncancellable context), so the report still prints. A
// report that comes back beside an error (a committed repair whose re-check
// could not run) is printed too: it is the only record of what was repaired.
func (o *StoreCheckCmd) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := storeCheck(ctx, o.Repair)
	if rep != nil {
		if _, werr := rep.WriteTo(stdout); werr != nil {
			return errors.Join(err, werr)
		}
	}
	if err != nil {
		return err
	}
	return checkFailure(rep)
}

// storeCheck runs the engine's check on the process's store or, with repair,
// its repair (D44). A repair's report is the post-repair check, preceded by
// one "repaired:" line per rewrite, so it states both what was wrong and what
// is left; a refused repair's report is the failures that refused it; a
// committed repair whose re-check could not run returns its list beside the
// error. It never creates a store (PROPOSED D72): unlike every other
// command's open (D10), it first requires drr.db in the data dir, so a
// mistyped -o or DRR_STORE fails as store I/O instead of checking the empty
// store an open would create.
func storeCheck(ctx context.Context, repair bool) (*engine.Report, error) {
	if _, err := os.Stat(filepath.Join(globals.Store, sqlstore.FileName)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no drr store in %s (check -o or DRR_STORE; store check never creates one): %w", globals.Store, err)
		}
		return nil, err
	}
	s, err := openStore(ctx)
	if err != nil {
		return nil, err
	}
	if repair {
		return s.Repair(ctx)
	}
	return s.Check(ctx)
}

// checkFailure is the verdict on a report: nil when it holds no errors
// (warnings are crash residue and unreferenced keys), else errValidation with
// the count.
func checkFailure(rep *engine.Report) error {
	if rep.OK() {
		return nil
	}
	return fmt.Errorf("%w: %d errors", errValidation, len(rep.Errors))
}
