package mod

import (
	"context"
	"strings"
	"testing"
)

// FuzzMinifySettles pins what #minify gives when it runs after #sanitize
// (D108, as D191 amends it): running the pair again changes only how the
// content is spelled, and running it a third time changes nothing.
//
// One pass is not a fixed point, and #minify cannot make it one: minify/v2
// collapses whitespace before it decodes a character reference, and unescapes
// an ampersand before it drops a stray end tag. So `0&#13; ` comes out as
// `0\r`, which the next pass reads as a line feed and trims, and
// `<td>&amp;</tr>0` as `<td>&0`, which the next pass writes `<td>&amp;0`. A
// parser reads each pair alike. The nightly run found the first shape on three
// nights and a longer run the second; both are seeds.
//
// sanitize(minify(sanitize x)) == minify(sanitize x) does not hold either,
// because bluemonday re-quotes the attributes minify unquotes.
func FuzzMinifySettles(f *testing.F) {
	f.Add(`<p>hello <b>world</b></p>`)
	f.Add(`<p class="a b" id="x">hi   there</p>`)
	f.Add(`<a href="https://example.com/a?b=c&amp;d=e">x</a>`)
	f.Add(`<ul><li>one</li><li>two</li></ul><table><tr><td>1</td></tr></table>`)
	f.Add(`<img src="https://example.com/a.png" alt="a b">`)
	f.Add(`<p unclosed`)
	f.Add("")
	// A carriage-return reference, which #sanitize keeps as `&#13;`: in text,
	// beside the space the minifier trims, and in an attribute.
	f.Add("0&#13A")
	f.Add("0&#Xd ")
	f.Add("0 &#13")
	f.Add(`<img src="https://example.com/a.png" alt="a&#13;b">`)
	f.Add("<pre>a&#13;b</pre>")
	// An ampersand before a stray end tag.
	f.Add("<td>&<a00></tr>0")

	ctx := context.Background()

	run := func(t *testing.T, content string) string {
		t.Helper()
		item := &RawItem{Content: content}
		for _, step := range []string{"#sanitize", "#minify"} {
			if err := Process(ctx, step, item); err != nil {
				t.Fatalf("%s returned an error on feed content: %v", step, err)
			}
		}
		return item.Content
	}

	f.Fuzz(func(t *testing.T, content string) {
		if len(content) > 64<<10 {
			t.Skip()
		}
		once := run(t, content)
		twice := run(t, once)
		if a, b := spelledAlike(once), spelledAlike(twice); a != b {
			t.Fatalf("a second pass changed more than the spelling:\n in:    %q\n once:  %q\n twice: %q", content, once, twice)
		}
		if thrice := run(t, twice); thrice != twice {
			t.Fatalf("does not settle:\n in:     %q\n once:   %q\n twice:  %q\n thrice: %q", content, once, twice, thrice)
		}
	})
}

// spelledAlike is html as #sanitize writes it, without its whitespace: what
// two minified forms of one document share, whatever each escapes, quotes or
// trims.
func spelledAlike(html string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r', '\f':
			return -1
		}
		return r
	}, Sanitize(html))
}
