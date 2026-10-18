package main

import (
	"context"
	"fmt"
	"path/filepath"

	"drr/engine"
)

// StoreMigrateCmd creates or migrates drr.db in the data dir (spec §3.4):
// one of the three moments migrations run, beside `drr serve` startup and
// creating a fresh database.
type StoreMigrateCmd struct{}

func (o *StoreMigrateCmd) Run() error {
	if err := validateLocalStore(globals.Store); err != nil {
		return err
	}
	ctx := context.Background()
	st, err := engine.Open(ctx, globals.Store, engine.Options{Mode: engine.Migrate})
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	_, err = fmt.Fprintf(stdout, "drr.db %s: schema version %d, instance %s\n", filepath.Join(st.Dir(), engine.FileName), engine.SchemaVersion, st.Instance())
	return err
}
