package mod

import (
	"fmt"
	"reflect"
	"strings"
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

// The floor does not hold an article that keeps media; a text-only one is
// still held; "neither text nor media" is unchanged (D181).
func TestStripFloorExemptWithMedia(t *testing.T) {
	foot := `<p class="f">one two three</p>`
	for _, m := range []string{
		`<img src="https://example.com/a.png" alt="x">`,
		`<video src="https://example.com/a.mp4"></video>`,
		`<audio src="https://example.com/a.mp3"></audio>`,
	} {
		in := "<p>" + words(19) + "</p>" + m + foot // 22 words, 19 would stay
		item, got := stripItem(t, `#strip select=p.f`, in)
		// The parser renders a void element self-closed.
		if want := "<p>" + words(19) + "</p>" + m; strings.ReplaceAll(got, "/>", ">") != want || len(item.Notes) != 0 {
			t.Errorf("%s: got %q notes %+v", m, got, item.Notes)
		}
	}
	in := "<p>" + words(19) + "</p>" + foot
	item, got := stripItem(t, `#strip select=p.f`, in)
	if got != in || len(item.Notes) != 1 {
		t.Errorf("text only: got %q notes %+v", got, item.Notes)
	}
	// Media inside the removal does not count as media that remains.
	in = "<p>" + words(19) + `</p><p class="f">one two three <img src="https://example.com/a.png"></p>`
	if _, got = stripItem(t, `#strip select=p.f`, in); got != in {
		t.Errorf("media removed with the footer: got %q", got)
	}
	// The cap still holds with media; neither text nor media is still held.
	in = `<img src="https://example.com/a.png"><p>` + words(5) + `</p><div class="b">` + words(45) + "</div>"
	if _, got = stripItem(t, `#strip select=div.b`, in); got != in {
		t.Errorf("cap with media: got %q", got)
	}
	in = `<img class="ad" src="https://example.com/a.png">`
	item, got = stripItem(t, `#strip select=img.ad`, in)
	if got != in || len(item.Notes) != 1 || item.Notes[0].Reason != "would leave no text or media" {
		t.Errorf("empty article: got %q notes %+v", got, item.Notes)
	}
}

// max= replaces the 25 % in the cap; the 40-word allowance stays.
func TestStripMaxParam(t *testing.T) {
	in := "<p>" + words(140) + `</p><div class="b">` + words(60) + "</div>" // 30 % of 200, over the 40 words
	item, got := stripItem(t, `#strip select=div.b`, in)
	if got != in || len(item.Notes) != 1 {
		t.Fatalf("default: got %q notes %+v", got, item.Notes)
	}
	item, got = stripItem(t, `#strip select=div.b max=35`, in)
	if got != "<p>"+words(140)+"</p>" || len(item.Notes) != 0 {
		t.Fatalf("max=35: got %q notes %+v", got, item.Notes)
	}
	// 41 of 100 words is over both 35 % and the 40-word allowance.
	in = "<p>" + words(59) + `</p><div class="b">` + words(41) + "</div>"
	if _, got = stripItem(t, `#strip select=div.b max=35`, in); got != in {
		t.Fatalf("41 of 100 at max=35: got %q", got)
	}
	if _, got = stripItem(t, `#strip select=div.b max=100`, "<p>"+words(30)+`</p><div class="b">`+words(70)+"</div>"); got != "<p>"+words(30)+"</p>" {
		t.Fatalf("max=100: got %q", got)
	}
	for _, v := range []string{"0", "101", "-5", "x", "35%", "2.5", ""} {
		if _, err := Compile([]string{"#strip select=p max=" + v}); err == nil || !strings.Contains(err.Error(), "max=") {
			t.Errorf("max=%q: err %v", v, err)
		}
	}
}
