package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"unicode"
)

// mcpTokenMinLen is the shortest bearer token `drr serve` accepts for /mcp:
// the token is the endpoint's only credential, so a guessable one is refused
// at startup rather than served (D91).
const mcpTokenMinLen = 32

// loadMCPToken reads the /mcp bearer token from path and returns its SHA-256.
// Only the hash is kept in memory, so the request path compares fixed-size
// digests in constant time whatever the token's length (D91). The file must
// not be readable or writable by others, the token is trimmed of surrounding whitespace
// (editors and `echo` add a newline), and whitespace inside it is a mistake
// worth refusing: a header value can never carry it.
func loadMCPToken(path string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	fi, err := os.Stat(path)
	if err != nil {
		return zero, fmt.Errorf("mcp token file %s: %w", path, err)
	}
	// Others reading it leak the token; others writing it let anyone
	// substitute their own. The execute bit means nothing for a data file (D91).
	if m := fi.Mode().Perm(); m&0o006 != 0 {
		return zero, fmt.Errorf("mcp token file %s: readable or writable by others (mode %04o); restrict it to its owner and group", path, m)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return zero, fmt.Errorf("mcp token file %s: %w", path, err)
	}
	tok := strings.TrimSpace(string(raw))
	if len(tok) < mcpTokenMinLen {
		return zero, fmt.Errorf("mcp token file %s: token shorter than %d characters", path, mcpTokenMinLen)
	}
	if strings.ContainsFunc(tok, unicode.IsSpace) {
		return zero, fmt.Errorf("mcp token file %s: token contains whitespace", path)
	}
	return sha256.Sum256([]byte(tok)), nil
}
