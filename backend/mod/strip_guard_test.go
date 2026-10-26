package mod

import (
	"fmt"
	"reflect"
	"testing"
)

// Review fixes of #strip (D174).

// block= never removes media: the guard counts words only.
func TestStripBlockKeepsMedia(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	media := `<p><img src="https://example.com/a.png" alt="chart"/></p><figure><img src="https://example.com/b.png"/></figure>`
	in := story + media + "<p>* * *</p>"
	item, got := stripItem(t, `#strip block="/^[\s*·•-]*$/"`, in)
	if got != story+media || len(item.Notes) != 0 { // only the "* * *" paragraph goes
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
	srcLine := `<p><img src="https://example.com/c.png"/> Source: Example</p>`
	_, got = stripItem(t, `#strip block="/^source: .*$/i"`, story+srcLine)
	if got != story+srcLine {
		t.Fatalf("srcLine with an image: got %q", got)
	}
}

// The removal-size term of the guard alone: 25 % of the words or 40, the larger.
func TestStripGuardRemovalSize(t *testing.T) {
	cases := []struct {
		keep, drop int
		held       bool
	}{
		{299, 101, true}, // 400 words, 101 > 100
		{300, 100, false},
		{59, 41, true}, // 100 words, 41 > 40, 59 left
	}
	for _, c := range cases {
		in := "<p>" + words(c.keep) + `</p><div class="b">` + words(c.drop) + "</div>"
		item, got := stripItem(t, `#strip select=div.b`, in)
		if c.held {
			want := []Note{{Step: "#strip", Kind: NoteStripHeld, Reason: fmt.Sprintf("would remove %d of %d words", c.drop, c.keep+c.drop)}}
			if got != in || !reflect.DeepEqual(item.Notes, want) {
				t.Errorf("%d/%d: got notes %+v", c.drop, c.keep+c.drop, item.Notes)
			}
		} else if got != "<p>"+words(c.keep)+"</p>" || len(item.Notes) != 0 {
			t.Errorf("%d/%d: removal expected, got %q notes %+v", c.drop, c.keep+c.drop, got, item.Notes)
		}
	}
}

// A removal of no words is never held, however short the post.
func TestStripZeroWordRemovalNotHeld(t *testing.T) {
	in := "<p>" + words(15) + `</p><img class="ad" src="https://example.com/ad.gif">`
	item, got := stripItem(t, `#strip select=img.ad`, in)
	if got != "<p>"+words(15)+"</p>" || len(item.Notes) != 0 {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
	in = "<p>" + words(12) + `</p><span class="b">one two three</span>`
	item, got = stripItem(t, `#strip select=span.b`, in)
	if got != in || len(item.Notes) != 1 {
		t.Fatalf("3-word removal: got %q notes %+v", got, item.Notes)
	}
}
