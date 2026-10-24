package mod

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// D140: the transforms a pipe names, in order, without repeats.
func TestAITransforms(t *testing.T) {
	pipe := []string{`#readability selector="a b"`, "#ai name=deals", "#ai name=deals", "#ai name=x", "#ai", "cmd --ai"}
	if got, want := AITransforms(pipe), []string{"deals", "x"}; !slices.Equal(got, want) {
		t.Fatalf("AITransforms = %v, want %v", got, want)
	}
}

// rewriterFunc is a hand-written Rewriter test double.
type rewriterFunc func(ctx context.Context, transform string, i *RawItem) (string, string, bool)

func (f rewriterFunc) Rewrite(ctx context.Context, transform string, i *RawItem) (string, string, bool) {
	return f(ctx, transform, i)
}

// D140: #ai replaces the content with the rewriter's card, and keeps it
// when the rewriter declines or none is on the context.
func TestAIStepRewrites(t *testing.T) {
	var gotName string
	card := rewriterFunc(func(_ context.Context, name string, _ *RawItem) (string, string, bool) {
		gotName = name
		return "<p>card</p>", "", true
	})
	i := &RawItem{Content: "<p>post</p>"}
	if err := Process(WithRewriter(context.Background(), card), "#ai name=deals", i); err != nil {
		t.Fatal(err)
	}
	if i.Content != "<p>card</p>" || gotName != "deals" {
		t.Fatalf("Content = %q via %q, want the card via deals", i.Content, gotName)
	}

	decline := rewriterFunc(func(context.Context, string, *RawItem) (string, string, bool) { return "", "", false })
	i = &RawItem{Content: "<p>post</p>"}
	if err := Process(WithRewriter(context.Background(), decline), "#ai name=deals", i); err != nil || i.Content != "<p>post</p>" {
		t.Fatalf("declined: Content = %q, err = %v, want unchanged and nil", i.Content, err)
	}

	i = &RawItem{Content: "<p>post</p>"}
	if err := Process(context.Background(), "#ai name=deals", i); err != nil || i.Content != "<p>post</p>" {
		t.Fatalf("no rewriter: Content = %q, err = %v, want unchanged and nil", i.Content, err)
	}
}

// A rewrite's title replaces the item's (D151); an empty one, or
// a declined rewrite, leaves the item's own title.
func TestAIStepSetsTitle(t *testing.T) {
	cases := []struct {
		name, title string
		ok          bool
		want        string
	}{
		{"titled card", "Luz LED", true, "Luz LED"},
		{"untitled card", "", true, "Luz LED por 10,83€"},
		{"declined", "Ignored", false, "Luz LED por 10,83€"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := rewriterFunc(func(context.Context, string, *RawItem) (string, string, bool) {
				return "<p>card</p>", c.title, c.ok
			})
			i := &RawItem{Title: "Luz LED por 10,83€", Content: "<p>post</p>"}
			if err := Process(WithRewriter(context.Background(), r), "#ai name=deals", i); err != nil {
				t.Fatal(err)
			}
			if i.Title != c.want {
				t.Fatalf("Title = %q, want %q", i.Title, c.want)
			}
		})
	}
}

// D140: the only error #ai returns is the cancellation of its context.
func TestAIStepReturnsOnlyCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelling := rewriterFunc(func(context.Context, string, *RawItem) (string, string, bool) {
		cancel()
		return "", "", false
	})
	i := &RawItem{Content: "<p>post</p>"}
	if err := Process(WithRewriter(ctx, cancelling), "#ai name=deals", i); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if i.Content != "<p>post</p>" {
		t.Fatalf("Content = %q, want unchanged", i.Content)
	}
}

func TestAIStepCompile(t *testing.T) {
	if _, err := Compile([]string{"#ai"}); err == nil || !strings.Contains(err.Error(), `missing parameter "name"`) {
		t.Fatalf("#ai: err = %v, want missing parameter \"name\"", err)
	}
	if _, err := Compile([]string{"#ai name=x extra=1"}); err == nil || !strings.Contains(err.Error(), `unknown parameter "extra"`) {
		t.Fatalf("#ai name=x extra=1: err = %v, want unknown parameter", err)
	}
	if _, err := Compile([]string{"#ai name=x"}); err != nil {
		t.Fatalf("#ai name=x: %v", err)
	}
	if !slices.Contains(Builtins(), AIStep) {
		t.Fatalf("Builtins() = %v, want %s", Builtins(), AIStep)
	}
}
