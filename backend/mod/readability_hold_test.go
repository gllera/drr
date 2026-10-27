package mod

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

// D186: under a Holder, a #readability page fetch that fails for a
// reason that may pass holds the item (Held, a held note, content as it was);
// any other failure falls back as before and never asks the Holder.

// countHolder holds when yes is set and counts the questions.
type countHolder struct {
	yes   bool
	asked atomic.Int64
}

func (h *countHolder) Hold(*RawItem) bool {
	h.asked.Add(1)
	return h.yes
}

func runHeld(t *testing.T, ctx context.Context, h *countHolder, token, link string) *RawItem {
	t.Helper()
	item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: link}
	if err := Process(WithHolder(ctx, h), token, item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if item.Content != "<p>teaser</p>" {
		t.Errorf("content = %.60q, want the feed's text", item.Content)
	}
	return item
}

func statusHandler(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", code) }
}

func bodyHandler(ctype, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if ctype == "" {
			w.Header()["Content-Type"] = nil // suppress the server's own sniffing
		} else {
			w.Header().Set("Content-Type", ctype)
		}
		_, _ = io.WriteString(w, body)
	}
}

func TestReadabilityHoldsAFailureThatMayPass(t *testing.T) {
	allowPrivateForTest(t)
	block := make(chan struct{})
	defer close(block)
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	tests := []struct {
		name    string
		token   string
		handler http.HandlerFunc // nil: link is closedURL, where nothing listens
		want    string
	}{
		{"503", "#readability", statusHandler(503), "HTTP 503"},
		{"500", "#readability", statusHandler(500), "HTTP 500"},
		{"429", "#readability", statusHandler(429), "HTTP 429"},
		{"empty html", "#readability", bodyHandler("text/html; charset=utf-8", ""), "empty page"},
		{"empty untyped", "#readability", bodyHandler("", ""), "empty page"},
		{"blank untyped", "#readability", bodyHandler("", " \n\t "), "empty page"},
		{"blank text/plain", "#readability", bodyHandler("text/plain", "\n"), "empty page"},
		{"no article", "#readability", bodyHandler("text/html", "<html><body></body></html>"), "no article found"},
		// A selector match with neither text nor media is no article either
		// (D182 renders the match whole, so it is not empty HTML).
		{"blank selector match", "#readability selector=div#content_wrapper",
			bodyHandler("text/html", "<html><body><div id=\"content_wrapper\">\n   \n</div></body></html>"), "no article found"},
		{"timeout", "#readability timeout=50ms", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-block:
			case <-r.Context().Done():
			}
		}, "timeout"},
		{"body cut short", "#readability", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Length", "100000")
			_, _ = io.WriteString(w, "<html><body><p>The start of a page")
		}, "network error"},
		{"refused", "#readability", nil, "network error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			link := closedURL
			if tc.handler != nil {
				srv := httptest.NewServer(tc.handler)
				defer srv.Close()
				link = srv.URL
			}
			h := &countHolder{yes: true}
			item := runHeld(t, context.Background(), h, tc.token, link)
			if !item.Held || h.asked.Load() != 1 {
				t.Errorf("held = %v after %d questions, want held after 1", item.Held, h.asked.Load())
			}
			if want := []Note{{"#readability", NoteHeld, tc.want}}; !reflect.DeepEqual(item.Notes, want) {
				t.Errorf("notes = %v, want %v", item.Notes, want)
			}

			// A Holder that says no, and none at all: the fallback.
			for name, ctx := range map[string]context.Context{"refusing holder": WithHolder(context.Background(), &countHolder{}), "no holder": context.Background()} {
				item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: link}
				if err := Process(ctx, tc.token, item); err != nil {
					t.Fatalf("%s: Process: %v", name, err)
				}
				if item.Held || item.Content != "<p>teaser</p>" {
					t.Errorf("%s: held %v, content %.60q; want the fallback", name, item.Held, item.Content)
				}
				if want := []Note{{"#readability", NoteExcerpt, tc.want}}; !reflect.DeepEqual(item.Notes, want) {
					t.Errorf("%s: notes = %v, want %v", name, item.Notes, want)
				}
			}
		})
	}
}

func TestReadabilityDoesNotHoldThePagesOwnAnswer(t *testing.T) {
	challenge := `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><p>` +
		strings.Repeat("Checking your browser before accessing the site. ", 20) +
		`</p><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>`
	tests := []struct {
		name    string
		token   string
		handler http.HandlerFunc
		link    string // "" = the server's URL
		private bool
		want    string
	}{
		{"403", "#readability", statusHandler(403), "", true, "HTTP 403"},
		{"404", "#readability", statusHandler(404), "", true, "HTTP 404"},
		{"410", "#readability", statusHandler(410), "", true, "HTTP 410"},
		{"not a page", "#readability", bodyHandler("image/png", "\x89PNG\r\n\x1a\n"), "", true, "not a web page"},
		{"empty non-page", "#readability", bodyHandler("application/pdf", ""), "", true, "not a web page"},
		{"challenge", "#readability", bodyHandler("text/html", challenge), "", true, "challenge page"},
		{"selector miss", "#readability selector=div.nope", bodyHandler("text/html", readabilityArticleHTML), "", true, "selector matched nothing"},
		{"no link", "#readability", nil, "ftp://example.com/x", true, "no link"},
		{"blocked address", "#readability", bodyHandler("text/html", readabilityArticleHTML), "", false, "blocked address"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.private {
				allowPrivateForTest(t)
			}
			link := tc.link
			if tc.handler != nil {
				srv := httptest.NewServer(tc.handler)
				defer srv.Close()
				link = srv.URL
			}
			h := &countHolder{yes: true}
			item := runHeld(t, context.Background(), h, tc.token, link)
			if item.Held || h.asked.Load() != 0 {
				t.Errorf("held = %v after %d questions, want the fallback and no question", item.Held, h.asked.Load())
			}
			if want := []Note{{"#readability", NoteExcerpt, tc.want}}; !reflect.DeepEqual(item.Notes, want) {
				t.Errorf("notes = %v, want %v", item.Notes, want)
			}
		})
	}
}

// source=content fetches nothing, so it never holds: an empty article there
// is the content's own.
func TestReadabilitySourceContentNeverHolds(t *testing.T) {
	h := &countHolder{yes: true}
	item := &RawItem{GUID: 1, Content: "<html><body></body></html>", Link: "https://example.com/a"}
	if err := Process(WithHolder(context.Background(), h), "#readability source=content", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if item.Held || h.asked.Load() != 0 {
		t.Errorf("held = %v after %d questions, want neither", item.Held, h.asked.Load())
	}
	if want := []Note{{"#readability", NoteExcerpt, "no article found"}}; !reflect.DeepEqual(item.Notes, want) {
		t.Errorf("notes = %v, want %v", item.Notes, want)
	}
}

// A fetch the cycle cut is no failure of the page: the step stops with the
// context's error and counts no hold (D102).
func TestReadabilityCutFetchCountsNoHold(t *testing.T) {
	allowPrivateForTest(t)
	srv := httptest.NewServer(statusHandler(503))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := &countHolder{yes: true}
	item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
	if err := Process(WithHolder(ctx, h), "#readability", item); err == nil {
		t.Fatal("Process returned nil under a cut context")
	}
	if item.Held || h.asked.Load() != 0 || len(item.Notes) != 0 {
		t.Errorf("held %v, %d questions, notes %v; want none", item.Held, h.asked.Load(), item.Notes)
	}
}
