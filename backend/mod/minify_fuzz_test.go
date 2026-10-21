package mod

import (
	"context"
	"testing"
)

// FuzzMinifyIdempotent pins the property D108 relies on when #minify runs
// after #sanitize: minify(sanitize(minify(sanitize x))) == minify(sanitize x).
// The stronger sanitize(minify(sanitize x)) == minify(sanitize x) does not hold,
// because bluemonday re-quotes attributes that minify unquotes.
func FuzzMinifyIdempotent(f *testing.F) {
	f.Add(`<p>hello <b>world</b></p>`)
	f.Add(`<p class="a b" id="x">hi   there</p>`)
	f.Add(`<a href="https://example.com/a?b=c&amp;d=e">x</a>`)
	f.Add(`<ul><li>one</li><li>two</li></ul><table><tr><td>1</td></tr></table>`)
	f.Add(`<img src="https://example.com/a.png" alt="a b">`)
	f.Add(`<p unclosed`)
	f.Add("")

	m := New()
	ctx := context.Background()

	run := func(t *testing.T, content string) string {
		t.Helper()
		item := &RawItem{Content: content}
		for _, step := range []string{"#sanitize", "#minify"} {
			if err := m.Process(ctx, step, item); err != nil {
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
		if twice := run(t, once); twice != once {
			t.Fatalf("not idempotent:\n in:    %q\n once:  %q\n twice: %q", content, once, twice)
		}
	})
}
