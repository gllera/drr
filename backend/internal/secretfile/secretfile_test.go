package secretfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRead pins the shared half of every key and token file's read (D91):
// the trim, the others' read and write bits refused (their execute bit
// allowed), and every error prefixed by what and the path.
func TestRead(t *testing.T) {
	write := func(content string, mode fs.FileMode) string {
		p := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, c := range []struct {
		content string
		mode    fs.FileMode
	}{{"s3cret", 0o600}, {"s3cret\n", 0o640}, {"  s3cret\r\n", 0o601}} {
		got, err := Read(write(c.content, c.mode), "test file")
		if err != nil || got != "s3cret" {
			t.Fatalf("%q at %04o: %q, %v", c.content, c.mode, got, err)
		}
	}
	for _, mode := range []fs.FileMode{0o644, 0o602} {
		p := write("s3cret", mode)
		_, err := Read(p, "test file")
		if err == nil || !strings.HasPrefix(err.Error(), "test file "+p+": readable or writable by others") {
			t.Fatalf("mode %04o: err = %v", mode, err)
		}
	}
	p := filepath.Join(t.TempDir(), "nope")
	if _, err := Read(p, "test file"); !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "test file "+p+": ") {
		t.Fatalf("err = %v", err)
	}
}
