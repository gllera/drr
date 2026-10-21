package mod

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// registerStep registers a string-form built-in for one test.
func registerStep(t *testing.T, name string, compile func(Params) (Processor, error)) {
	t.Helper()
	Register(name, compile)
	t.Cleanup(func() { delete(registry, name) })
}

// registerDOMStep registers a parameterless DOM-form built-in for one test.
func registerDOMStep(t *testing.T, name string, fn DOMProcessor) {
	t.Helper()
	RegisterDOM(name, func(Params) (DOMProcessor, error) { return fn, nil })
	t.Cleanup(func() { delete(domRegistry, name) })
}

// probe installs a DOM step under name that records the body it was handed and
// optionally mutates it, so a test can observe how many parses a pipeline ran.
func probe(t *testing.T, name string, seen *[]*html.Node, mutate func(*html.Node) bool) {
	t.Helper()
	registerDOMStep(t, name, func(_ context.Context, _ *RawItem, body *html.Node) (bool, error) {
		*seen = append(*seen, body)
		if mutate == nil {
			return false, nil
		}
		return mutate(body), nil
	})
}

// compiled compiles tokens for a test, failing it on a compile error.
func compiled(t *testing.T, tokens ...string) []*Step {
	t.Helper()
	p, err := Compile(tokens)
	if err != nil {
		t.Fatalf("Compile(%q): %v", tokens, err)
	}
	return p.Steps()
}

// runAll runs every step of tokens through s, failing the test on an error.
func runAll(t *testing.T, s *Session, tokens ...string) {
	t.Helper()
	for _, st := range compiled(t, tokens...) {
		if err := s.Process(context.Background(), st); err != nil {
			t.Fatalf("%s: %v", st.Token(), err)
		}
	}
}

// The point of the session: a contiguous run of DOM steps shares ONE parse.
func TestSessionSharesOneParse(t *testing.T) {
	var seen []*html.Node
	probe(t, "#p1", &seen, nil)
	probe(t, "#p2", &seen, nil)

	i := &RawItem{Content: `<p>a</p>`}
	s := NewSession(i)
	defer s.Close()
	runAll(t, s, "#p1", "#p2")
	if len(seen) != 2 {
		t.Fatalf("steps run = %d, want 2", len(seen))
	}
	if seen[0] != seen[1] {
		t.Error("DOM steps got different parses; the session did not share one")
	}
}

// A DOM step sees what the previous DOM step changed, without a materialization
// in between — the shared body IS the handoff.
func TestSessionDOMStepsSeeEachOthersChanges(t *testing.T) {
	var seen []*html.Node
	probe(t, "#add", &seen, func(body *html.Node) bool {
		body.AppendChild(&html.Node{Type: html.ElementNode, Data: "hr"})
		return true
	})
	var found int
	probe(t, "#count", &seen, func(body *html.Node) bool {
		for c := body.FirstChild; c != nil; c = c.NextSibling {
			if c.Data == "hr" {
				found++
			}
		}
		return false
	})

	i := &RawItem{Content: `<p>a</p>`}
	s := NewSession(i)
	runAll(t, s, "#add", "#count")
	if found != 1 {
		t.Errorf("second step saw %d added nodes, want 1", found)
	}
	if i.Content != `<p>a</p>` {
		t.Errorf("content materialized early: %q", i.Content)
	}
	s.Close()
	if i.Content != `<p>a</p><hr/>` {
		t.Errorf("Close did not materialize the DOM: %q", i.Content)
	}
}

// A string step is a boundary: the DOM is materialized before it runs, and the
// content it leaves is re-parsed for the next DOM step.
func TestSessionStringStepIsABoundary(t *testing.T) {
	var seen []*html.Node
	probe(t, "#add", &seen, func(body *html.Node) bool {
		body.AppendChild(&html.Node{Type: html.ElementNode, Data: "hr"})
		return true
	})
	registerStep(t, "#tag", func(Params) (Processor, error) {
		return func(_ context.Context, i *RawItem) error {
			if !strings.Contains(i.Content, "<hr/>") {
				t.Errorf("string step ran before the DOM was materialized: %q", i.Content)
			}
			i.Content += "<p>b</p>"
			return nil
		}, nil
	})
	probe(t, "#after", &seen, nil)

	i := &RawItem{Content: `<p>a</p>`}
	s := NewSession(i)
	defer s.Close()
	runAll(t, s, "#add", "#tag", "#after")
	if len(seen) != 2 || seen[0] == seen[1] {
		t.Error("the step after a string boundary should get a fresh parse")
	}
	if !strings.Contains(i.Content, "<p>b</p>") {
		t.Errorf("string step's rewrite lost: %q", i.Content)
	}
}

// Nothing changed, nothing re-rendered: a no-op run leaves the content string
// byte-identical, quirky quoting and all. This is the contract each HTML step
// used to enforce for itself with a verbatim return.
func TestSessionNoOpKeepsContentVerbatim(t *testing.T) {
	const content = `<p CLASS='x' >a &amp; b<br></p >`
	var seen []*html.Node
	probe(t, "#noop", &seen, nil)

	i := &RawItem{Content: content}
	s := NewSession(i)
	runAll(t, s, "#noop")
	s.Close()
	if i.Content != content {
		t.Errorf("no-op run re-rendered the content: %q", i.Content)
	}
	if s.Rev() != 0 {
		t.Errorf("Rev = %d after a no-op run, want 0", s.Rev())
	}
}

// Rev counts content mutations from both step forms, so a caller can ask "did
// anything rewrite the content?" without holding a before-image.
func TestSessionRevCountsBothStepForms(t *testing.T) {
	var seen []*html.Node
	probe(t, "#touch", &seen, func(body *html.Node) bool {
		body.AppendChild(&html.Node{Type: html.ElementNode, Data: "hr"})
		return true
	})
	registerStep(t, "#rewrite", func(Params) (Processor, error) {
		return func(_ context.Context, i *RawItem) error {
			i.Content += "!"
			return nil
		}, nil
	})
	registerStep(t, "#readonly", func(Params) (Processor, error) {
		return func(context.Context, *RawItem) error { return nil }, nil
	})

	i := &RawItem{Content: `<p>a</p>`}
	s := NewSession(i)
	defer s.Close()
	for _, tc := range []struct {
		step string
		want int
	}{{"#readonly", 0}, {"#touch", 1}, {"#rewrite", 2}} {
		runAll(t, s, tc.step)
		if s.Rev() != tc.want {
			t.Errorf("after %s: Rev = %d, want %d", tc.step, s.Rev(), tc.want)
		}
	}
}

// The real DOM built-ins compose across one parse: #unlazy promotes the real
// URL, and #dedupmedia then sees the promoted src as a duplicate of the plain
// <img> — a handoff that only works if they share the body.
func TestSessionRealBuiltinsCompose(t *testing.T) {
	i := &RawItem{Content: `<p><img src="https://x.org/a.jpg"></p>` +
		`<p><img src="https://x.org/spacer.gif" data-src="https://x.org/a.jpg"></p>`}
	s := NewSession(i)
	runAll(t, s, "#unlazy", "#dedupmedia")
	s.Close()
	if n := strings.Count(i.Content, "<img"); n != 1 {
		t.Errorf("promoted duplicate not deduped (%d images left): %q", n, i.Content)
	}
}

// captureLogs routes slog's default logger into a buffer for one test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// A panic in a DOM step is contained to the step (D125): it is the step's
// error, logged with its stack, and it drops the session's parse. The tree the
// step left half-mutated is never rendered, the content keeps its last
// materialized string (an earlier step's unrendered change goes with the
// tree: there is no snapshot to restore), and the next DOM step re-parses it.
func TestSessionContainsADOMStepPanic(t *testing.T) {
	logs := captureLogs(t)
	var seen []*html.Node
	hr := func(body *html.Node) { body.AppendChild(&html.Node{Type: html.ElementNode, Data: "hr"}) }
	probe(t, "#add", &seen, func(body *html.Node) bool { hr(body); return true })
	probe(t, "#boom", &seen, func(body *html.Node) bool { hr(body); panic("boom") })
	probe(t, "#after", &seen, nil)

	i := &RawItem{Content: `<p>a</p>`}
	s := NewSession(i)
	steps := compiled(t, "#add", "#boom", "#after")
	if err := s.Process(context.Background(), steps[0]); err != nil {
		t.Fatalf("#add: %v", err)
	}
	err := s.Process(context.Background(), steps[1])
	if err == nil || err.Error() != "panicked: boom" {
		t.Fatalf("#boom: err = %v, want the contained panic", err)
	}
	if !strings.Contains(logs.String(), "pipeline step panicked") || !strings.Contains(logs.String(), "step=#boom") ||
		!strings.Contains(logs.String(), "stack=") {
		t.Errorf("the panic is not logged with its step and stack: %s", logs)
	}
	if err := s.Process(context.Background(), steps[2]); err != nil {
		t.Fatalf("#after: %v", err)
	}
	if len(seen) != 3 || seen[2] == seen[1] {
		t.Error("the step after a panic should get a fresh parse")
	}
	if n := countHR(seen[2]); n != 0 {
		t.Errorf("the re-parse holds %d <hr>, want 0: it must read the stored string", n)
	}
	s.Close()
	if i.Content != `<p>a</p>` {
		t.Errorf("content = %q, want the last materialized string", i.Content)
	}
}

// countHR counts the <hr> children of body.
func countHR(body *html.Node) int {
	n := 0
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if c.Data == "hr" {
			n++
		}
	}
	return n
}

// A panic in a string step is contained the same way (D125), and the session
// goes on with the content as the panic left it.
func TestSessionContainsAStringStepPanic(t *testing.T) {
	captureLogs(t)
	registerStep(t, "#boom", func(Params) (Processor, error) {
		return func(context.Context, *RawItem) error { panic(errors.New("string boom")) }, nil
	})
	i := &RawItem{Content: `<p>a</p>`}
	s := NewSession(i)
	defer s.Close()
	steps := compiled(t, "#boom", "#unlazy")
	if err := s.Process(context.Background(), steps[0]); err == nil || err.Error() != "panicked: string boom" {
		t.Fatalf("#boom: err = %v, want the contained panic", err)
	}
	if err := s.Process(context.Background(), steps[1]); err != nil {
		t.Fatalf("#unlazy after a contained panic: %v", err)
	}
	if i.Content != `<p>a</p>` {
		t.Errorf("content = %q", i.Content)
	}
}
