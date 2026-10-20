package srrimport

import (
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// stdlib reports whether import path p is in the standard library, as go/build
// decides it (the package is found under GOROOT), or is drr/internal/jsonx,
// encoding/json/v2 set to encoding/json's reading and pinned to it by its own
// tests: the stand-in for the stdlib package it replaced (D96). Every other
// drr path is rejected by name first: drr's module path has no dot, so a
// "first element has no dot" heuristic would pass drr/engine as stdlib.
func stdlib(p string) bool {
	if p == "drr/internal/jsonx" {
		return true
	}
	if p == "drr" || strings.HasPrefix(p, "drr/") {
		return false
	}
	pkg, err := build.Default.Import(p, "", build.FindOnly)
	return err == nil && pkg.Goroot
}

// TestImportsOnlyTheStandardLibrary keeps the frozen decoders frozen: nothing
// of drr (engine, mod, ingest) and nothing third-party can change how an srr
// store decodes (spec §6, step-4 design §1.3).
func TestImportsOnlyTheStandardLibrary(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "srrimport" {
			t.Errorf("%s: package %s", name, f.Name.Name)
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			seen[p] = true
			if !stdlib(p) {
				t.Errorf("%s imports %q, which is not in the standard library", name, p)
			}
		}
	}
	// Not vacuous: the package's own imports were found and classified.
	for _, p := range []string{"drr/internal/jsonx", "encoding/binary", "compress/gzip"} {
		if !seen[p] {
			t.Errorf("no file imports %q; the scan read nothing", p)
		}
	}
}

// TestStdlibClassifier is the classifier's control: the paths it must reject.
func TestStdlibClassifier(t *testing.T) {
	for _, p := range []string{"fmt", "encoding/json", "io/fs"} {
		if !stdlib(p) {
			t.Errorf("stdlib(%q) = false", p)
		}
	}
	for _, p := range []string{"drr", "drr/engine", "drr/mod", "drr/ingest", "golang.org/x/sys/unix", "modernc.org/sqlite", "nosuchpkg"} {
		if stdlib(p) {
			t.Errorf("stdlib(%q) = true", p)
		}
	}
}
