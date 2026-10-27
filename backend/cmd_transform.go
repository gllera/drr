package main

import (
	"context"
	"fmt"
	"io"
	"slices"

	"drr/engine"
)

// `drr transform` — the AI transforms (D140): named specs (prompt,
// fields, template; title, use and dedup optional) that a `#ai name=<transform>` pipe step runs. Shaped like
// `drr watch`: ls / show / set / rm, every mutation one write scope.
type TransformGroup struct {
	Ls   TransformLsCmd   `cmd:"" help:"List the transform names, one per line."`
	Show TransformShowCmd `cmd:"" help:"Print one transform's spec as stored."`
	Set  TransformSetCmd  `cmd:"" help:"Add or replace a transform from a YAML spec file (-f -: stdin)."`
	Rm   TransformRmCmd   `cmd:"" help:"Remove a transform (refused while a feed's or recipe's pipe names it)."`
}

// TransformLsCmd prints the names.
type TransformLsCmd struct{}

func (o *TransformLsCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		ts, err := db.Transforms(ctx)
		if err != nil {
			return err
		}
		for _, t := range ts {
			fmt.Fprintln(stdout, t.Name)
		}
		return nil
	})
}

// TransformShowCmd prints one spec verbatim.
type TransformShowCmd struct {
	Name string `arg:"" help:"Transform name."`
}

func (o *TransformShowCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		ts, err := db.Transforms(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(ts, func(t engine.Transform) bool { return t.Name == o.Name })
		if i < 0 {
			return fmt.Errorf("transform %q not found", o.Name)
		}
		_, err = io.WriteString(stdout, ts[i].Spec)
		return err
	})
}

// TransformSetCmd upserts a transform from a spec file.
type TransformSetCmd struct {
	Name string `arg:"" help:"Transform name: a-z, 0-9, _ and -, up to 64, starting with a letter or digit."`
	File string `short:"f" required:"" type:"path" help:"Read the YAML spec from PATH (- for stdin)."`

	in io.Reader // test seam; defaults to os.Stdin
}

func (o *TransformSetCmd) Run() error {
	data, err := readInput(o.in, o.File)
	if err != nil {
		return err
	}
	return withDB(true, func(ctx context.Context, db *DB) error {
		return setTransform(ctx, db, o.Name, data)
	})
}

// TransformRmCmd removes a transform.
type TransformRmCmd struct {
	Name string `arg:"" help:"Transform name to remove."`
}

func (o *TransformRmCmd) Run() error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		return removeTransform(ctx, db, o.Name)
	})
}
