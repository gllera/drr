//go:build !webui

package webui

import (
	"io/fs"
	"strings"
	"testing"
)

// Untagged builds (vet, test, race, lint, gen-ts) compile the committed stub,
// so they need no Node toolchain (spec §2.2).
func TestStubShell(t *testing.T) {
	if !Stub {
		t.Fatal("untagged build must embed the stub")
	}
	for _, name := range []string{"index.html", "admin.html"} {
		b, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatalf("stub %s: %v", name, err)
		}
		if !strings.Contains(string(b), StubMarker) {
			t.Errorf("stub %s lacks the stub marker", name)
		}
	}
}
