package srrimport

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tracked inputs the D40 rule covers besides the fixtures themselves: the
// generator (reached from this package's directory) and the importer's golden
// dump, which plan 4b.5 records.
const (
	generatorDir = "../../../scripts/srr-fixtures"
	importerData = "../../importer/testdata"
	goldenDump   = "small.dump"
)

var urlHostRe = regexp.MustCompile(`(?i)https?://([a-z0-9.-]+)`)

// allowedHost is the D40 allowlist: example.com, example.org and their
// subdomains. An allowlist on purpose: a denylist would have to name the
// production domains in a tracked file, which is what D40 forbids.
func allowedHost(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	for _, d := range []string{"example.com", "example.org"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// scanTree reads every file under dir, gunzipping *.gz, and returns what D40
// forbids there and how many files it read. Only directories and regular
// files may be in the tree: a symlink (whose target text could be a local
// path, and which the scan would never read), a FIFO or a device is a problem
// in itself, and so is a .gz that does not gunzip. It reads through an
// os.Root, so nothing in the tree can lead the scan outside it.
func scanTree(dir string, leasesForbidden bool) ([]string, int, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	fsys := root.FS()
	var probs []string
	n := 0
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := filepath.Join(dir, p)
		if leasesForbidden && (d.Name() == ".locked" || d.Name() == ".config.locked") {
			probs = append(probs, name+": an srr lease file (it records the generating host's name and pid)")
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			probs = append(probs, fmt.Sprintf("%s: not a regular file or a directory (%v)", name, d.Type()))
			return nil
		}
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".gz") {
			zr, err := gzip.NewReader(bytes.NewReader(body))
			if err == nil {
				body, err = io.ReadAll(zr)
			}
			if err != nil {
				probs = append(probs, fmt.Sprintf("%s: %v", name, err))
				return nil
			}
		}
		for _, l := range leaks(body) {
			probs = append(probs, name+": "+l)
		}
		n++
		return nil
	})
	return probs, n, err
}

// requireClean fails the test on every problem scanTree reports under dir and
// returns how many files it read.
func requireClean(t *testing.T, dir string, leasesForbidden bool) int {
	t.Helper()
	probs, n, err := scanTree(dir, leasesForbidden)
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	for _, p := range probs {
		t.Error(p)
	}
	return n
}

// leaks lists what D40 forbids in body: a URL host outside the allowlist, or
// a local path.
func leaks(body []byte) []string {
	var out []string
	for _, m := range urlHostRe.FindAllSubmatch(body, -1) {
		if !allowedHost(string(m[1])) {
			out = append(out, "URL host "+string(m[1])+" is not example.com/example.org (D40)")
		}
	}
	for _, p := range []string{"/home/", "/tmp/", "/srv/"} {
		if bytes.Contains(body, []byte(p)) {
			out = append(out, "contains a local path ("+p+")")
		}
	}
	return out
}

// TestFixturesCarryNoProductionIdentifiers is D40 over every tracked fixture
// input: the srr stores, the generator and its inputs, and the importer's
// golden dump once it exists.
func TestFixturesCarryNoProductionIdentifiers(t *testing.T) {
	if n := requireClean(t, fixtureRoot, true); n < 300 {
		t.Errorf("scanned %d fixture files, want the ~320 the generator writes", n)
	}
	if n := requireClean(t, generatorDir, false); n < 15 {
		t.Errorf("scanned %d generator files, want at least 15", n)
	}
	// The golden dump arrives with the importer's fixture suite (plan 4b.5).
	// Until then there is nothing to scan; from then on it must be there.
	switch _, err := os.Stat(importerData); {
	case errors.Is(err, fs.ErrNotExist):
		t.Logf("%s does not exist yet: no golden dump to scan", importerData)
	case err != nil:
		t.Fatal(err)
	default:
		if _, err := os.Stat(filepath.Join(importerData, goldenDump)); err != nil {
			t.Errorf("%s exists but %s is missing: %v", importerData, goldenDump, err)
		}
		requireClean(t, importerData, false)
	}
}

// TestIdentifierScanCatchesLeaks is the scanner's own positive control.
func TestIdentifierScanCatchesLeaks(t *testing.T) {
	for _, h := range []string{"example.com", "feeds.example.com", "EXAMPLE.ORG", "a.b.example.org."} {
		if !allowedHost(h) {
			t.Errorf("allowedHost(%q) = false", h)
		}
	}
	for _, h := range []string{"example.net", "notexample.com", "example.com.evil.io", "github.com", "localhost"} {
		if allowedHost(h) {
			t.Errorf("allowedHost(%q) = true", h)
		}
	}
	if got := leaks([]byte(`<a href="https://feeds.example.com/a">x</a> sh "$FIXTURE_DIR/ingest.sh"`)); len(got) != 0 {
		t.Errorf("clean input flagged: %v", got)
	}
	got := leaks([]byte(`<img src="HTTP://cdn.example.net/x.png"> /srv/srr /home/u/x`))
	if len(got) != 3 || !strings.Contains(got[0], "cdn.example.net") {
		t.Errorf("leaks = %v, want the host and both paths", got)
	}

	// The tree scan: every kind of entry it must report, in walk order, and
	// the clean file it must not.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "clean.txt"), []byte("https://feeds.example.com/a"))
	writeFile(t, filepath.Join(dir, "leak.gz"), gz(t, "see https://cdn.example.net/x"))
	writeFile(t, filepath.Join(dir, "bad.gz"), []byte("plain text, not a gzip stream"))
	writeFile(t, filepath.Join(dir, ".locked"), []byte("{}"))
	if err := os.Symlink("/home/u/x", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	probs, n, err := scanTree(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		".locked: an srr lease file",
		"bad.gz: gzip: invalid header",
		"leak.gz: URL host cdn.example.net",
		"link: not a regular file or a directory",
	}
	if len(probs) != len(want) || n != 3 {
		t.Fatalf("scanTree = %d files, problems %q; want 3 files and %d problems", n, probs, len(want))
	}
	for i, w := range want {
		if !strings.Contains(probs[i], w) {
			t.Errorf("problem %d = %q, want it to contain %q", i, probs[i], w)
		}
	}
}
