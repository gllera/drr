package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode"

	"drr/internal/secretfile"
)

// mcpTokenMinLen is the shortest bearer token `drr serve` accepts for /mcp:
// the token is the endpoint's only credential, so a guessable one is refused
// at startup rather than served (D91).
const mcpTokenMinLen = 32

// loadMCPToken reads the /mcp bearer token from path and returns its SHA-256.
// Only the hash is kept in memory, so the request path compares fixed-size
// digests in constant time whatever the token's length (D91). The file must
// not be readable or writable by others and the token is trimmed of
// surrounding whitespace (secretfile.Read); whitespace inside it is a mistake
// worth refusing: a header value can never carry it.
func loadMCPToken(path string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	tok, err := secretfile.Read(path, "mcp token file")
	if err != nil {
		return zero, err
	}
	if len(tok) < mcpTokenMinLen {
		return zero, fmt.Errorf("mcp token file %s: token shorter than %d characters", path, mcpTokenMinLen)
	}
	if strings.ContainsFunc(tok, unicode.IsSpace) {
		return zero, fmt.Errorf("mcp token file %s: token contains whitespace", path)
	}
	return sha256.Sum256([]byte(tok)), nil
}
