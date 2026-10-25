package mod

import (
	"slices"
	"strings"
	"testing"
)

func TestSanitizeAllowsAudio(t *testing.T) {
	got := runMod(t, "#sanitize", `<audio src="https://cdn.example/a.mp3" controls preload="none"></audio>`)
	for _, want := range []string{"<audio", `src="https://cdn.example/a.mp3"`, "controls", `preload="none"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

// A pipe step that self-hosts audio (srr-tts's TTS narration) writes a
// "#"-upload marker into <audio src> and relies on #sanitize keeping it until
// the end-of-pipeline upload rewrites it. The marker is a relative URL with an
// empty scheme, so it survives only because the policy allows relative URLs —
// a regression there leaves a player element with no source, silently.
func TestSanitizeKeepsAudioUploadMarker(t *testing.T) {
	got := runMod(t, "#sanitize", `<audio controls preload="none" src="#/tts/abc123.wav"></audio>`)
	if !strings.Contains(got, `src="#/tts/abc123.wav"`) {
		t.Errorf("upload marker stripped from audio src: %q", got)
	}
}

// <video poster> is the one media attribute bluemonday does not URL-check, so
// its own pattern decides what survives — and that pattern has to keep the
// "#"-upload marker too, or a poster an external ingest or pipe step placed in
// the cache dir is stripped before the end-of-pipeline upload can self-host it
// (D115). Only the marker form joins: a dangerous scheme still goes.
func TestSanitizeKeepsPosterUploadMarker(t *testing.T) {
	got := runMod(t, "#sanitize", `<video src="#/clip.mp4" poster="#/clip-poster.jpg"></video>`+
		`<video poster="javascript:alert(1)"></video><video poster="data:image/png;base64,AAAA"></video>`)
	if !strings.Contains(got, `poster="#/clip-poster.jpg"`) {
		t.Errorf("upload marker stripped from video poster: %q", got)
	}
	for _, bad := range []string{"javascript:", "data:"} {
		if strings.Contains(got, bad) {
			t.Errorf("dangerous poster %q survived: %q", bad, got)
		}
	}
}

func TestSanitizeURLSchemes(t *testing.T) {
	got := runMod(t, "#sanitize", `<a href="tel:+15551234">c</a><a href="geo:37.78,-122.39">m</a>`+
		`<a href="magnet:?xt=urn:btih:abc">t</a><a href="mailto:a@b.com">e</a>`+
		`<a href="https://example.com/x">h</a><a href="ftp://host/f">f</a>`+
		`<a href="javascript:alert(1)">j</a>`)
	// The allowlisted schemes survive. The reader's ANCHOR_ABS_OK (sanitize.ts)
	// is built from the same list, which gen-ts emits as URL_SCHEMES (D115).
	for _, want := range []string{`href="tel:+15551234"`, `href="geo:37.78,-122.39"`, `href="magnet:?xt=urn:btih:abc"`, `href="mailto:a@b.com"`, `href="https://example.com/x"`} {
		if !strings.Contains(got, want) {
			t.Errorf("allowlisted scheme dropped: missing %q in %q", want, got)
		}
	}
	// Schemes outside the allowlist lose their href.
	for _, bad := range []string{"ftp://host/f", "javascript:alert"} {
		if strings.Contains(got, bad) {
			t.Errorf("non-allowlisted scheme survived: %q in %q", bad, got)
		}
	}
}

func TestSanitizeStripsAudioBadAttrsAndSource(t *testing.T) {
	got := runMod(t, "#sanitize", `<audio src="https://cdn.example/a.mp3" onplay="x()" preload="evil">`+
		`<source src="https://cdn.example/a.ogg"></audio>`)
	if strings.Contains(got, "onplay") {
		t.Errorf("onplay survived: %q", got)
	}
	if strings.Contains(got, `preload="evil"`) {
		t.Errorf("bad preload value survived: %q", got)
	}
	if strings.Contains(got, "<source") {
		t.Errorf("<source> survived (not allowlisted): %q", got)
	}
}

// URLSchemes is the policy's AllowURLSchemes list and gen-ts's URL_SCHEMES
// (D115): a link in each scheme it names survives #sanitize, and the
// caller gets a copy, so editing it cannot move the policy.
func TestSanitizeKeepsEveryURLScheme(t *testing.T) {
	if want := []string{"mailto", "http", "https", "tel", "geo", "magnet"}; !slices.Equal(URLSchemes(), want) {
		t.Fatalf("URLSchemes() = %q, want %q", URLSchemes(), want)
	}
	URLSchemes()[0] = "ftp"
	if got := URLSchemes()[0]; got != "mailto" {
		t.Fatalf("URLSchemes() hands out the policy's own slice: an edit made its first scheme %q", got)
	}
	for _, scheme := range URLSchemes() {
		href := scheme + ":x"
		if scheme == "http" || scheme == "https" {
			href = scheme + "://example.com/x"
		}
		if got := runMod(t, "#sanitize", `<a href="`+href+`">x</a>`); !strings.Contains(got, `href="`+href+`"`) {
			t.Errorf("the %s: link lost its href: %q", scheme, got)
		}
	}
}

// FEB1's writer half: `id` is the LANDING of an in-page fragment link, so a
// footnote's target has to survive sanitization — but only in the conservative
// shape feeds actually emit. The reader mirrors this allowlist (sanitize.ts
// ID_TOKEN) and adds one rule of its own (no "srr-" prefix, its chrome
// namespace), so keep the two in step.
func TestSanitizeIDAllowlist(t *testing.T) {
	keep := []string{"fn1", "fnref:3", "footnote-12", "note_4", "a"}
	drop := []string{"has space", "9leading", "-dash", "", strings.Repeat("x", 80)}

	for _, id := range keep {
		if got := runMod(t, "#sanitize", `<p id="`+id+`">note</p>`); !strings.Contains(got, `id="`+id+`"`) {
			t.Errorf("id %q was stripped: %q", id, got)
		}
	}
	for _, id := range drop {
		if got := runMod(t, "#sanitize", `<p id="`+id+`">note</p>`); strings.Contains(got, "id=") {
			t.Errorf("exotic id %q survived: %q", id, got)
		}
	}
}

// The round trip the two halves exist for: the marker link and its target both
// come out of the writer intact, so the reader has something to wire up.
func TestSanitizeKeepsFootnoteRoundTrip(t *testing.T) {
	got := runMod(t, "#sanitize", `<p>text<a href="#fn1" id="fnref1">1</a></p>`+
		`<ol><li id="fn1">the note <a href="#fnref1">&#8617;</a></li></ol>`)
	for _, want := range []string{`href="#fn1"`, `id="fnref1"`, `id="fn1"`, `href="#fnref1"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %q", want, got)
		}
	}
}

// D159: a digest edition links each story to the reader's article route,
// `./#<id>`, which the reader keeps on a link as base + `#<id>` and opens in
// place (sanitize.ts routeContentUrl, handleRouteClick). The writer has no
// notion of the reader's origin; it keeps the route because the policy allows
// relative URLs, on <a> and <area> alike, and this pins that it does.
// A writer-side pin only: the reader drops `/#12` under a subpath base
// (sanitize.bounds.test.ts), and the digest writes `./#<id>`, the one spelling
// that is the route at a root base and a subpath one alike.
func TestSanitizeKeepsRouteLink(t *testing.T) {
	for _, href := range []string{"./#12", "/#12", "./#0"} {
		for _, markup := range []string{
			`<p><a href="` + href + `">story</a></p>`,
			`<map name="m"><area href="` + href + `" alt="story"></map>`,
		} {
			if got := runMod(t, "#sanitize", markup); !strings.Contains(got, `href="`+href+`"`) {
				t.Errorf("route link %q lost its href: %q", href, got)
			}
		}
	}
}

// srr-tts's narration sync: data-tts stamps a narrated block with its
// segment index, data-tts-t on the narration <audio> carries the segment
// start-time table. Both are display hints the reader consumes; the value
// regexes are what keeps them from ever smuggling markup — anything but a
// bounded digit run / a comma-joined decimal list is stripped.
func TestSanitizeKeepsTTSSyncAttrs(t *testing.T) {
	got := runMod(t, "#sanitize", `<audio controls preload="none" data-tts-t="0,4.2,11.8" src="#/tts/abc.wav"></audio>`+
		`<p data-tts="1">a</p><h2 data-tts="2">b</h2><li data-tts="3">c</li>`+
		`<div DATA-TTS="7">u</div>`)
	for _, want := range []string{`data-tts-t="0,4.2,11.8"`, `<p data-tts="1">`, `<h2 data-tts="2">`, `data-tts="3"`, `data-tts="7"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestSanitizeRejectsMalformedTTSSyncAttrs(t *testing.T) {
	// The `&#10;`-embedded-newline cases below pin two subtle properties: entity
	// decoding happens BEFORE policy matching (so a literal newline reaches the
	// regex, not the four raw characters "&#10;"), and Go's regexp `$` — unlike
	// PCRE's — does not match just before a trailing/embedded newline, so it
	// can't be used to smuggle extra content after one.
	got := runMod(t, "#sanitize", `<audio controls data-tts-t="1,evil()" src="https://e.com/a.mp3"></audio>`+
		`<p data-tts="x">a</p><p data-tts="12345">b</p><span data-tts="1">inline</span>`+
		`<audio data-tts-t="1,2&#10;x" src="https://e.com/b.mp3"></audio>`+
		`<p data-tts="12&#10;">a</p>`+
		`<audio data-tts="1" src="https://e.com/c.mp3"></audio>`+
		`<p data-tts-t="1,2">x</p>`)
	if strings.Contains(got, "data-tts") {
		t.Errorf("malformed/misplaced tts attr survived: %q", got)
	}
}

// D140: the data-drr hooks of an AI transform's card. Every value of the
// fixed set survives on every element a template may put it on.
func TestSanitizeKeepsDrrHooks(t *testing.T) {
	values := []string{"card", "photo", "product", "prices", "price", "old", "discount", "note", "where", "buy", "sep"}
	for _, el := range []string{"section", "img", "p", "span", "s", "hr", "a"} {
		for _, v := range values {
			in := `<` + el + ` data-drr="` + v + `">`
			switch el {
			case "img":
				in = `<img data-drr="` + v + `" src="https://example.com/a.jpg">`
			case "a":
				in = `<a data-drr="` + v + `" href="https://example.com/x">x</a>`
			}
			got := runMod(t, "#sanitize", in)
			if !strings.Contains(got, `data-drr="`+v+`"`) {
				t.Errorf("%s data-drr=%q dropped: %q", el, v, got)
			}
		}
	}
}

func TestSanitizeRejectsBadDrrHooks(t *testing.T) {
	got := runMod(t, "#sanitize", `<p data-drr="evil">a</p><p data-drr="card x">b</p>`+
		`<p data-drr="card&#10;">c</p><blockquote data-drr="card">d</blockquote>`)
	if strings.Contains(got, "data-drr") {
		t.Errorf("bad data-drr survived: %q", got)
	}
	for _, s := range []string{"a", "b", "c", "d"} {
		if !strings.Contains(got, ">"+s+"<") {
			t.Errorf("element %q lost: %q", s, got)
		}
	}
}

// D156: the hooks of a summary card survive #sanitize on every element
// a summary template puts them on; an unknown value or a script never keeps one.
func TestSanitizeKeepsSummaryHooks(t *testing.T) {
	values := []string{"summary", "lead", "points", "figures", "steps", "step", "code", "links"}
	els := []string{"ul", "ol", "li", "table", "tr", "th", "td", "pre", "code", "div"}
	for _, el := range els {
		for _, v := range values {
			got := Sanitize(`<` + el + ` data-drr="` + v + `">x</` + el + `>`)
			if !strings.Contains(got, `data-drr="`+v+`"`) {
				t.Errorf("%s data-drr=%q dropped: %q", el, v, got)
			}
		}
		if got := Sanitize(`<` + el + ` data-drr="x">y</` + el + `>`); strings.Contains(got, "data-drr") {
			t.Errorf("%s: unknown value survived: %q", el, got)
		}
	}
	if got := Sanitize(`<script data-drr="summary">alert(1)</script><p>k</p>`); strings.Contains(got, "data-drr") || strings.Contains(got, "script") || strings.Contains(got, "alert") {
		t.Errorf("script kept or carried a hook: %q", got)
	}
}
