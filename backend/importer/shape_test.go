package importer

import (
	gobuild "go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importAllowed is the importer's import rule (design §1.3): the standard
// library — decided by go/build's Goroot, since drr's module path has no dot
// and a "first element has no dot" heuristic would wave drr/engine through —
// plus exactly five non-stdlib packages, drr/internal/jsonx among them as
// the stand-in for encoding/json (D96). Notably never drr/ingest: the
// importer runs no ingest, pipe or asset command.
func importAllowed(p string) bool {
	switch p {
	case "drr/engine", "drr/internal/jsonx", "drr/internal/srrimport", "drr/mod", "golang.org/x/sys/unix":
		return true
	}
	if p == "drr" || strings.HasPrefix(p, "drr/") {
		return false
	}
	pkg, err := gobuild.Default.Import(p, "", gobuild.FindOnly)
	return err == nil && pkg.Goroot
}

func TestImporterImportAllowlist(t *testing.T) {
	for p, want := range map[string]bool{
		"fmt": true, "golang.org/x/sys/unix": true, "drr/engine": true, "drr/internal/jsonx": true,
		"drr/ingest": false, "drr": false, "github.com/alecthomas/kong": false, "golang.org/x/net/html": false,
	} {
		if got := importAllowed(p); got != want {
			t.Fatalf("importAllowed(%q) = %v, want %v (the rule itself is broken)", p, got, want)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if !importAllowed(p) {
				t.Errorf("%s imports %s: the importer imports only the standard library, drr/engine, drr/internal/jsonx, drr/internal/srrimport, drr/mod and golang.org/x/sys/unix", f, p)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no import was checked")
	}
}
