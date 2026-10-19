package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"drr/engine"
	"drr/importer"
)

// ImportGroup is `drr import` (spec §6): one-shot imports from another store
// format. Its only child is `srr`. srr's own top-level `import` (a
// configuration restore) is `drr store import` here, and TestCommandTree keeps
// it from coming back at the top level.
type ImportGroup struct {
	Srr ImportSrrCmd `cmd:"" name:"srr" help:"Import an srr store (format v3, read-only on the source) into a new data dir (-o): it must exist and hold no drr store; a failed import's leftovers there are cleared. Linux only."`
}

// ImportSrrCmd is `drr import srr --from <srr dir> [-o <dir>] [--sample N]`
// (step-4 design §6). The data dir is the global -o, and the command never
// opens it through the store session (IMP-l): openStore would create a drr.db
// there (D10), which the importer refuses.
//
// --from is a plain string, not kong's existingdir (PROPOSED 4c-a):
// existingdir resolves an empty --from to the working directory and turns a
// missing one into a usage error (exit 80). The importer refuses both itself,
// by name, with exit 1.
type ImportSrrCmd struct {
	From   string `name:"from" required:"" help:"The srr store root (db.gz, manifest/, data/, …). Read-only: nothing under it is written."`
	Sample int    `name:"sample" default:"${importSample}" help:"Members decoded back and compared with their srr lines; 0 = every article."`
}

// Run imports and prints the report on success; a failure's details travel
// in its error, which main() logs. SIGINT or SIGTERM cancels the import
// between batches (importContext), and the build directory <dir>/.import
// stays for the re-run, which clears it.
func (o *ImportSrrCmd) Run() error {
	if o.Sample < 0 {
		return fmt.Errorf("--sample %d: want 0 (every article) or a positive count", o.Sample)
	}
	ctx, stop := importContext()
	defer stop()
	_, err := importer.Run(ctx, importer.Options{
		From:    o.From,
		Dir:     globals.Store,
		Sample:  o.Sample,
		Workers: globals.Workers,
		Out:     stdout,
	})
	if err != nil {
		return importErr(err)
	}
	mergeImported(ctx, globals.Store)
	return nil
}

// mergeImported runs the FTS5 merge rounds (mergeFTSRounds, D78) on the store
// an import has just published in dir: its batches flushed segment after
// segment with automerge off, which the first cycle end would otherwise be
// the first to merge. It opens the store on its own and closes it again,
// never through openStore (IMP-l: the import leaves the process's store memo
// empty). The import stands whatever happens here: a store that does not
// open is a warning, and ^C stops the rounds after the one in flight.
func mergeImported(ctx context.Context, dir string) {
	s, err := engine.Open(ctx, dir, engine.Options{})
	if err != nil {
		slog.Warn("fts merge after the import skipped; the first cycle end merges", "error", err)
		return
	}
	mergeFTSRounds(ctx, s)
	if err := s.Close(); err != nil {
		slog.Warn("close the imported store", "error", err)
	}
}

// importContext is the import's context, cancelled by SIGINT or SIGTERM
// (design §6.1): a stopped import exits 1 and leaves .import for the re-run
// (PROPOSED 4c-c). TestImportSrrCancelsOnSIGINT sends the signal.
func importContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// importErr maps importer.Run's error classes onto drr's exit codes (step-4
// design §6.2, exitCodeFor). A failed verification (importer.ErrVerify)
// becomes errValidation, exit 4. Every other class already carries its code:
// another import holding <dir>'s lock wraps os.ErrExist (exit 3), and it is
// the only importer error that does; an unreadable source or an IO failure
// wraps fs.ErrNotExist or fs.ErrPermission (exit 5); a refusal, a publish
// conflict (its EEXIST flattened into the text), off Linux and a cancellation
// exit 1 (PROPOSED 4c-c).
func importErr(err error) error {
	if errors.Is(err, importer.ErrVerify) {
		return fmt.Errorf("%w: %w", errValidation, err)
	}
	return err
}
