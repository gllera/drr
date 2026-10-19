package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"drr/engine"
)

// StoreCheckCmd is `drr store check [--repair]` (spec §2.4; D74): drr.db's
// integrity_check, every body's gzip framing against its isize, the FTS rowid
// set, every feed and watch-rule counter, asset references and ab, and the
// watch-hit read mirror, all SQL in one read transaction (no body is inflated),
// then a listing of assets/ for stranded atomic-write leftovers, which are
// warnings only.
// The report goes to stdout. A report with errors exits 4 (errValidation), so
// a cron health check can tell "the store is inconsistent" from "the store is
// busy" (3) and "the store could not be read" (5). A data dir with no drr.db
// is the last of those: this command never creates a store (PROPOSED D72).
type StoreCheckCmd struct {
	Repair bool `help:"Also repair what a recount can fix, in one write transaction: every feed and watch-rule counter, every existing asset reference count, ab, the watch-hit read flags, orphan hits, orphan article asset rows, orphan body rows and the title index. Then sweep unreferenced assets and stale atomic-write leftovers (older than 24h) and check again. Refuses, writing nothing, when drr.db fails its integrity check, an article's body is damaged or an article has no body row."`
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
// error. It never creates a store (requireExistingStore), so a mistyped -o
// or DRR_STORE fails as store I/O instead of checking the empty store an open
// would create.
//
// A committed repair is followed by the FTS5 merge rounds (mergeFTSRounds,
// D78), after its COMMIT and outside its transaction: its rebuild of
// articles_fts leaves every old segment fully tombstoned and the new titles
// in fresh segments, which the next cycle end would otherwise be the first
// to merge. Only a committed repair has a Repaired list (Store.Repair), and
// every one rebuilds the index.
func storeCheck(ctx context.Context, repair bool) (*engine.Report, error) {
	if err := requireExistingStore("store check"); err != nil {
		return nil, err
	}
	s, err := openStore(ctx)
	if err != nil {
		return nil, err
	}
	if !repair {
		return s.Check(ctx)
	}
	rep, err := s.Repair(ctx)
	if rep != nil && len(rep.Repaired) > 0 {
		mergeFTSRounds(ctx, s)
	}
	return rep, err
}

// checkFailure is the verdict on a report: nil when it holds no errors
// (warnings are referenced keys with no row and a failed sweep), else
// errValidation with the count.
func checkFailure(rep *engine.Report) error {
	if rep.OK() {
		return nil
	}
	return fmt.Errorf("%w: %d errors", errValidation, len(rep.Errors))
}
