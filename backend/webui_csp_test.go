package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The admin page's Content-Security-Policy is written down twice: webUICSP (the
// source of truth, sent as a header on admin.html and on every API response)
// and the <meta> in frontend/src/admin.html (the page's own policy). They are
// meant to be the same policy — the meta minus frame-ancestors, which a <meta>
// CSP cannot carry — and nothing else keeps them in step, so this test does.
func TestAdminCSPCopiesAgree(t *testing.T) {
	const frameAncestors = "; frame-ancestors 'none'"
	if !strings.HasSuffix(webUICSP, frameAncestors) {
		t.Fatalf("webUICSP must end with %q (the one directive a meta CSP cannot carry): %q", frameAncestors, webUICSP)
	}

	html, err := os.ReadFile("../frontend/src/admin.html")
	if err != nil {
		t.Fatal(err)
	}
	meta := regexp.MustCompile(`(?s)http-equiv="Content-Security-Policy"\s+content="([^"]+)"`).FindSubmatch(html)
	if meta == nil {
		t.Fatal("admin.html has no Content-Security-Policy meta tag")
	}
	if got, want := string(meta[1]), strings.TrimSuffix(webUICSP, frameAncestors); got != want {
		t.Errorf("admin.html meta CSP drifted from webUICSP:\n got %q\nwant %q", got, want)
	}
}

// readerCSP is index.html's header policy; the page's own <meta> must match it
// byte for byte (a meta CSP may carry every directive readerCSP uses).
func TestReaderCSPMatchesIndexHTML(t *testing.T) {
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
