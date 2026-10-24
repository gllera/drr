// D140: key.go reads an API key file.
package aitx

import (
	"fmt"
	"os"
	"strings"
	"unicode"
)

// LoadKey reads the Claude API key from path the way loadMCPToken reads the
// /mcp token (D91): the file must not be readable or writable by others, the
// key is trimmed of surrounding whitespace, and an empty key or one with
// whitespace inside is refused, since a header value can never carry it. what
// prefixes every error ("categorize key file", "ai key file").
func LoadKey(path, what string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", what, path, err)
	}
	if m := fi.Mode().Perm(); m&0o006 != 0 {
		return "", fmt.Errorf("%s %s: readable or writable by others (mode %04o); restrict it to its owner and group", what, path, m)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", what, path, err)
	}
	key := strings.TrimSpace(string(raw))
	if key == "" {
		return "", fmt.Errorf("%s %s: empty", what, path)
	}
	if strings.ContainsFunc(key, unicode.IsSpace) {
		return "", fmt.Errorf("%s %s: key contains whitespace", what, path)
	}
	return key, nil
}
