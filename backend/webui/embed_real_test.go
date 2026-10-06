//go:build webui

package webui

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// TestEmbeddedShell is run by `make build-be` right after the -tags webui
// build: the binary must carry the real bundle (spec §2.2), never the stub.
func TestEmbeddedShell(t *testing.T) {
	if Stub {
		t.Fatal("-tags webui build embeds the stub")
	}
	index, err := fs.ReadFile(FS, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(index), StubMarker) {
		t.Fatal("embedded index.html is the stub")
	}
	if !regexp.MustCompile(`frontend\.[0-9a-f]{8,}\.js`).Match(index) {
		t.Fatal("embedded index.html references no hashed frontend.*.js")
	}
	for _, name := range []string{"admin.html", "manifest.webmanifest"} {
		if _, err := fs.Stat(FS, name); err != nil {
			t.Errorf("embedded bundle lacks %s: %v", name, err)
		}
	}
	err = fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".map") {
			t.Errorf("source map embedded: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
