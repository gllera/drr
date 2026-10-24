// D140: key.go reads an API key file.
package aitx

import (
	"fmt"
	"strings"
	"unicode"

	"drr/internal/secretfile"
)

// LoadKey reads the Claude API key from path the way loadMCPToken reads the
// /mcp token (secretfile.Read, D91): the file must not be readable or
// writable by others, the key is trimmed of surrounding whitespace, and an
// empty key or one with whitespace inside is refused, since a header value can
// never carry it. what prefixes every error ("categorize key file", "ai key
// file").
func LoadKey(path, what string) (string, error) {
	key, err := secretfile.Read(path, what)
	if err != nil {
		return "", err
	}
	if key == "" {
		return "", fmt.Errorf("%s %s: empty", what, path)
	}
	if strings.ContainsFunc(key, unicode.IsSpace) {
		return "", fmt.Errorf("%s %s: key contains whitespace", what, path)
	}
	return key, nil
}
