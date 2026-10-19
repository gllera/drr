package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// readerCSP is index.html's page policy; the page's own <meta> must match it
// byte for byte (a meta CSP may carry every directive readerCSP uses). The
// header sent on index.html is readerCSPHeader: readerCSP plus
// frame-ancestors 'none' (design §4.6), the one directive a meta CSP cannot
// carry, which is why readerCSP itself never holds it.
func TestReaderCSPMatchesIndexHTML(t *testing.T) {
	if strings.Contains(readerCSP, "frame-ancestors") {
		t.Fatalf("readerCSP must not carry frame-ancestors (a meta CSP cannot): %q", readerCSP)
	}
	if want := readerCSP + "; frame-ancestors 'none'"; readerCSPHeader != want {
		t.Errorf("readerCSPHeader = %q, want %q", readerCSPHeader, want)
	}
	html, err := os.ReadFile("../frontend/src/index.html")
	if err != nil {
		t.Fatal(err)
	}
	meta := regexp.MustCompile(`http-equiv="Content-Security-Policy"\s+content="([^"]+)"`).FindSubmatch(html)
	if meta == nil {
		t.Fatal("index.html has no Content-Security-Policy meta tag")
	}
	if got := string(meta[1]); got != readerCSP {
		t.Errorf("index.html meta CSP drifted from readerCSP:\n got %q\nwant %q", got, readerCSP)
	}
}
