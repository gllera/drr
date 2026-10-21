package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The /mcp route (D91): the MCP tools of `drr mcp` over streamable HTTP,
// behind a bearer token drr checks itself.

// requireBearer admits a request whose Authorization header is
// `Bearer <token>` (scheme case-insensitive) with sha256(token) equal to
// tokenHash, compared in constant time. It is our own middleware, not the
// SDK's auth.RequireBearerToken, which refuses any TokenInfo without an
// Expiration (D91).
func requireBearer(tokenHash [sha256.Size]byte, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f := strings.Fields(r.Header.Get("Authorization")); len(f) == 2 && strings.EqualFold(f[0], "Bearer") {
			got := sha256.Sum256([]byte(f[1]))
			if subtle.ConstantTimeCompare(got[:], tokenHash[:]) == 1 {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

// mcpHTTPHandler serves one MCP server, built once, statelessly with JSON
// responses (no session, no SSE stream to hold open), behind the API header
// set and the bearer gate. The SDK's localhost DNS-rebinding check stays on.
// Every request the server receives is a remote caller's, so its tools may not
// introduce a shell command (D114); stdio's server (`drr mcp`) is local.
func mcpHTTPHandler(tokenHash [sha256.Size]byte) http.Handler {
	srv := newMCPServer()
	srv.AddReceivingMiddleware(remoteCallerMiddleware)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return apiHeaders(requireBearer(tokenHash, h))
}
