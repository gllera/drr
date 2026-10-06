package main

import (
	"path"
	"strings"
	"testing"
)

// TestShellMime pins the deterministic Content-Types the embedded bundle's
// file names resolve to (the rows the retired `frontend update` mime test
// covered), independent of the host's mime database.
func TestShellMime(t *testing.T) {
	cases := []struct{ name, want string }{
		{"index.html", "text/html; charset=utf-8"},
		{"frontend.5730a221.css", "text/css; charset=utf-8"},
		{"frontend.778222e7.js", "text/javascript; charset=utf-8"},
		{"icon.aea4e164.svg", "image/svg+xml"},
		{"manifest.webmanifest", "application/manifest+json"},
		{"sitemap.txt", "text/plain; charset=utf-8"},
		{"icon-192.936dab90.png", "image/png"},
		{"favicon.ico", "image/x-icon"},
		{"font.woff2", "font/woff2"},
	}
	for _, c := range cases {
		if got := shellMime[strings.ToLower(path.Ext(c.name))]; got != c.want {
			t.Errorf("shellMime[ext(%q)] = %q, want %q", c.name, got, c.want)
		}
	}
	if got, ok := shellMime[".xyzzy"]; ok {
		t.Errorf("shellMime[.xyzzy] = %q, want no entry", got)
	}
}
