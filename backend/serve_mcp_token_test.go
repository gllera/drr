package main

import (
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTokenFile writes content into a fresh temp dir and chmods it to mode
// (the umask would otherwise mask the requested bits).
func writeTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadMCPTokenTrimsAndHashes(t *testing.T) {
	tok := strings.Repeat("a", 64)
	for _, content := range []string{tok, tok + "\n", tok + "\r\n", "  " + tok + "\n"} {
		got, err := loadMCPToken(writeTokenFile(t, content, 0o640))
		if err != nil {
			t.Fatalf("%q: %v", content, err)
		}
		if got != sha256.Sum256([]byte(tok)) {
			t.Fatalf("%q: hash is not sha256 of the trimmed token", content)
		}
	}
}

func TestLoadMCPTokenAcceptsOthersExecuteOnly(t *testing.T) {
	if _, err := loadMCPToken(writeTokenFile(t, strings.Repeat("a", 64), 0o601)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMCPTokenRefuses(t *testing.T) {
	cases := []struct {
		name, content string
		mode          os.FileMode
		want          string
	}{
		{"short", strings.Repeat("a", 31), 0o600, "shorter than 32 characters"},
		{"inner whitespace", strings.Repeat("a", 32) + "\n" + strings.Repeat("b", 32), 0o600, "contains whitespace"},
		{"others read", strings.Repeat("a", 64), 0o644, "readable or writable by others"},
		{"others write", strings.Repeat("a", 64), 0o602, "readable or writable by others"},
		{"empty", "\n", 0o600, "shorter than 32 characters"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := writeTokenFile(t, c.content, c.mode)
			_, err := loadMCPToken(p)
			wantErr(t, err, c.want)
			if !strings.Contains(err.Error(), p) {
				t.Fatalf("err = %v, want it to name %s", err, p)
			}
		})
	}
}

func TestLoadMCPTokenMissingFileNamesThePath(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nope")
	_, err := loadMCPToken(p)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), p) {
		t.Fatalf("err = %v, want ErrNotExist naming %s", err, p)
	}
}
