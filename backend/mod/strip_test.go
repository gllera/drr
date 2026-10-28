package mod

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

// Tests for #strip (D174).

func words(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }

func stripItem(t *testing.T, token, content string) (*RawItem, string) {
	t.Helper()
	return stripItemIn(t, context.Background(), token, content)
}

// stripTaped is stripItem as a replay runs it, under a tape: the only run in
// which #strip keeps what it removed on Stripped.
func stripTaped(t *testing.T, token, content string) (*RawItem, string) {
	t.Helper()
	return stripItemIn(t, WithTape(context.Background(), &fakeTape{}), token, content)
}

func stripItemIn(t *testing.T, ctx context.Context, token, content string) (*RawItem, string) {
	t.Helper()
	item := &RawItem{GUID: 1, Content: content, Link: "http://e.com/a"}
	if err := Process(ctx, token, item); err != nil {
		t.Fatalf("Process(%q): %v", token, err)
	}
	return item, item.Content
}

func TestStripSelect(t *testing.T) {
	story := "<p>" + words(200) + "</p>"
	in := story + `<div class="share">Share this post now</div><p><a href="https://ads.example.com/x">Buy</a></p>`
	_, got := stripItem(t, `#strip select="div.share, a[href^='https://ads.example.com/']"`, in)
	if got != story {
		t.Fatalf("got %q", got)
	}
}

func TestStripBlockMatchesWholeText(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	_, got := stripItem(t, `#strip block="/^the post .* first appeared on .*$/i"`,
		story+"<p>The post Rates rise first appeared on Example.</p>")
	if got != story {
		t.Fatalf("anchored: got %q", got)
	}
	keep := "<p>Analysts said the report first appeared on Monday, then spread.</p>"
	_, got = stripItem(t, `#strip block="/first appeared on [a-z.]+/i"`,
		story+"<p>First appeared on example.com</p>"+keep)
	if got != story+keep {
		t.Fatalf("unanchored: got %q", got)
	}
}

func TestStripPrunesEmptyAndEdgeHr(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	_, got := stripItem(t, `#strip block=/^credit$/`, story+"<hr><div><p>credit</p></div>")
	if got != story {
		t.Fatalf("got %q", got)
	}
}

func TestStripGuardHoldsWhenTooMuch(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	in := "<p>" + words(15) + `</p><div class="b">` + words(45) + "</div>"
	item, got := stripItem(t, `#strip select=div.b`, in)
	if got != in {
		t.Fatalf("held article changed: %q", got)
	}
	want := []Note{{Step: "#strip", Kind: NoteStripHeld, Reason: "would remove 45 of 60 words"}}
	if !reflect.DeepEqual(item.Notes, want) {
		t.Fatalf("notes %+v", item.Notes)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("%d WARNs: %s", n, logs.String())
	}

	// Over 25 % but under 40 words: removed.
	in = "<p>" + words(70) + `</p><div class="b">` + words(30) + "</div>"
	item, got = stripItem(t, `#strip select=div.b`, in)
	if got != "<p>"+words(70)+"</p>" || len(item.Notes) != 0 {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}

	// Would keep 15 words: held.
	in = "<p>" + words(15) + `</p><div class="b">` + words(15) + "</div>"
	item, got = stripItem(t, `#strip select=div.b`, in)
	if got != in || len(item.Notes) != 1 || item.Notes[0].Reason != "would remove 15 of 30 words" {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
}

func TestStripComparadorShape(t *testing.T) {
	in := "<p>" + words(30) + `</p><p class="credit">` + words(25) + "</p>"
	item, got := stripItem(t, `#strip select=p.credit`, in)
	if got != "<p>"+words(30)+"</p>" || len(item.Notes) != 0 {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
}

func TestStripMatchesNothing(t *testing.T) {
	in := "<p>" + words(60) + "</p>"
	item, got := stripItem(t, `#strip select=div.none block=/^nope$/`, in)
	if got != in || len(item.Notes) != 0 {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
}

func TestStripNestedMatchCountedOnce(t *testing.T) {
	in := "<p>" + words(100) + `</p><div class="a"><p class="a">` + words(30) + "</p></div>"
	item, got := stripItem(t, `#strip select="div.a, p.a"`, in)
	if got != "<p>"+words(100)+"</p>" || len(item.Notes) != 0 {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
}

func TestStripCompileErrors(t *testing.T) {
	for _, tok := range []string{"#strip", "#strip select=", "#strip block=/(/", "#strip foo=1", "#strip select=p[", "#strip block=nope"} {
		if _, err := Compile([]string{tok}); err == nil {
			t.Errorf("%q: no error", tok)
		}
	}
	_, err := Compile([]string{"#strip select=p", "#strip select=div"})
	if err == nil || !strings.Contains(err.Error(), "a pipe holds at most one #strip") {
		t.Fatalf("second #strip: %v", err)
	}
}
