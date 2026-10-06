package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"

	"drr/importer"

	"github.com/alecthomas/kong"
)

// parseCLI parses args into a fresh CLI with main()'s kong options (minus the
// config resolver), pointing the process globals at it for the test, as
// main() does before ctx.Run().
func parseCLI(t *testing.T, args ...string) (*CLI, *kong.Context, error) {
	t.Helper()
	saved := globals
	t.Cleanup(func() { globals = saved })
	var cli CLI
	globals = &cli.Globals
	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	kctx, err := parser.Parse(args)
	return &cli, kctx, err
}

// drr import srr --from <srr dir> [-o <dir>] [--sample N] (step-4 design
// §6.1): -o is the global data dir, --from is required, and --sample's
// default is the importer's own.
func TestImportSrrParses(t *testing.T) {
	cli, kctx, err := parseCLI(t, "import", "srr", "--from", "srr-copy", "-o", "drr.new")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := kctx.Command(); got != "import srr" {
		t.Errorf("command = %q, want %q", got, "import srr")
	}
	if cli.Import.Srr.From != "srr-copy" || cli.Store != "drr.new" || cli.Import.Srr.Sample != importer.DefaultSample {
		t.Errorf("parsed --from %q, -o %q, --sample %d; want srr-copy, drr.new, %d",
			cli.Import.Srr.From, cli.Store, cli.Import.Srr.Sample, importer.DefaultSample)
	}
	cli, _, err = parseCLI(t, "import", "srr", "--from", "srr-copy", "--sample", "0")
	if err != nil || cli.Import.Srr.Sample != 0 {
		t.Errorf("--sample 0: parsed %d, err %v; want 0 (every article)", cli.Import.Srr.Sample, err)
	}
	if _, _, err := parseCLI(t, "import", "srr", "-o", "drr.new"); err == nil || !strings.Contains(err.Error(), "--from") {
		t.Errorf("import srr without --from: err = %v, want a missing --from", err)
	}
}

// A negative --sample is refused before anything is read or created: the
// importer would otherwise read it as 0, every article (PROPOSED 4c-b).
func TestImportSrrRefusesANegativeSample(t *testing.T) {
	err := (&ImportSrrCmd{From: "srr-copy", Sample: -1}).Run()
	if err == nil || !strings.Contains(err.Error(), "--sample -1") {
		t.Fatalf("Run with --sample -1 = %v, want a refusal naming it", err)
	}
	if got := exitCodeFor(err); got != exitGeneric {
		t.Errorf("exit = %d, want %d", got, exitGeneric)
	}
}

// importErr maps every error class importer.Run returns (the 4b plan's table)
// onto drr's exit codes (step-4 design §6.2). The Linux test runs the real
// binary for the classes a real import can produce; this one pins the rows a
// test cannot provoke there (a publish conflict, off Linux, a cancellation).
func TestImportErrMapsTheImporterClasses(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"verification", fmt.Errorf("the walk yielded 8 lines: %w", importer.ErrVerify), exitValidation},
		{"the lock", fmt.Errorf("another drr import srr is running on d: %w", os.ErrExist), exitLocked},
		{"a publish conflict, flattened by the importer", fmt.Errorf("publish drr.db: %s", syscall.EEXIST.Error()), exitGeneric},
		{"an unreadable source", fmt.Errorf("srr store s: open db.gz: %w", fs.ErrNotExist), exitStoreIO},
		{"a permission failure", fmt.Errorf("copy assets/ab/x.png: %w", fs.ErrPermission), exitStoreIO},
		{"off Linux", importer.ErrNotLinux, exitGeneric},
		{"a cancellation", fmt.Errorf("the failed import is left in d/.import: %w", context.Canceled), exitGeneric},
		{"a refusal", errors.New("d already holds a drr store (drr.db)"), exitGeneric},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := importErr(c.err)
			if got := exitCodeFor(err); got != c.want {
				t.Errorf("exitCodeFor(importErr(%v)) = %d, want %d", c.err, got, c.want)
			}
			if !errors.Is(err, c.err) {
				t.Errorf("importErr(%v) = %v: it lost the cause", c.err, err)
			}
		})
	}
	if err := importErr(nil); err != nil {
		t.Errorf("importErr(nil) = %v, want nil", err)
	}
	// Why the importer flattens a publish EEXIST into its text: wrapped, it
	// satisfies os.ErrExist and would exit 3, the lock's code (D7).
	if got := exitCodeFor(fmt.Errorf("publish drr.db: %w", syscall.EEXIST)); got != exitLocked {
		t.Errorf("a wrapped EEXIST exits %d; this test's premise is that it reads as the lock (%d)", got, exitLocked)
	}
}
