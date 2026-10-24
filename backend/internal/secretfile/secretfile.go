// Package secretfile reads a credential from a file, the one way drr reads
// each of its key and token files (D91): the /mcp bearer token
// (serve_mcp_token.go) and the Claude API keys (aitx.LoadKey).
package secretfile

import (
	"fmt"
	"os"
	"strings"
)

// Read returns the content of the file at path, trimmed of surrounding
// whitespace (editors and `echo` add a newline), refusing a file others may
// read or write. what names the file in every error, before its path ("mcp
// token file", "ai key file"); the caller checks the value's own shape (empty,
// too short, whitespace inside, which a header value can never carry) with the
// same prefix.
func Read(path, what string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", what, path, err)
	}
	// Others reading it leak the secret; others writing it let anyone
	// substitute their own. The execute bit means nothing for a data file (D91).
	if m := fi.Mode().Perm(); m&0o006 != 0 {
		return "", fmt.Errorf("%s %s: readable or writable by others (mode %04o); restrict it to its owner and group", what, path, m)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", what, path, err)
	}
	return strings.TrimSpace(string(raw)), nil
}
