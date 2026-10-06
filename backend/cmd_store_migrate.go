package main

import (
	"context"
	"fmt"
	"strings"

	"drr/sqlstore"
)

// StoreMigrateCmd creates or migrates drr.db in the data dir (spec §3.4):
// one of the three moments migrations run, beside `drr serve` startup and
// creating a fresh database.
type StoreMigrateCmd struct{}

func (o *StoreMigrateCmd) Run() error {
	if strings.Contains(globals.Store, "://") {
		return fmt.Errorf("store migrate needs a local data dir, got %q", globals.Store)
	}
	ctx := context.Background()
	db, err := sqlstore.Open(ctx, globals.Store, sqlstore.Migrate)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	inst, err := db.Instance(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "drr.db %s: schema version %d, instance %s\n", db.Path(), sqlstore.SchemaVersion, inst)
	return err
}
