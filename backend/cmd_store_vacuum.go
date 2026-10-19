package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"drr/engine"
)

// StoreVacuumCmd is `drr store vacuum` (D78): SQLite's VACUUM on drr.db
// (engine Vacuum), the one way the file gives back the pages a large deletion
// freed; drr never runs it on its own. The sizes it prints are the
// filesystem's (os.Stat), before and after, not a page count. It never
// creates a store (requireExistingStore).
type StoreVacuumCmd struct{}

// Run runs under signal.NotifyContext: a ^C interrupts the VACUUM, which
// rolls back and leaves drr.db as it was.
func (o *StoreVacuumCmd) Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := requireExistingStore("store vacuum"); err != nil {
		return err
	}
	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	path := filepath.Join(st.Dir(), engine.FileName)
	before, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := st.Vacuum(ctx); err != nil {
		return err
	}
	after, err := os.Stat(path)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "drr.db: %d → %d bytes\n", before.Size(), after.Size())
	return err
}
