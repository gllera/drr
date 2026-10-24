package mod

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"

	"golang.org/x/net/html"
)

// The one-parse content session.
//
// Every HTML-walking step used to own a full parse/render round-trip of the
// item's content: #enclosure, #unlazy, #untrack, #dedupmedia, #embed,
// #selfhost, the language stamp and the URL absolutizer each turned the string
// into a DOM, walked it, and serialized it back. A rich pipe therefore parsed
// and re-rendered one article eight to eleven times — pure CPU on the box the
// fetch loop runs on, and every extra round-trip is another chance for the
// serializer to perturb content that nothing asked to change (which is why
// each of those steps carefully returns its input VERBATIM on a no-op).
//
// A Session is that round-trip, hoisted to the item: it parses once, hands the
// same *html.Node to every DOM-capable step in a contiguous run, and
// materializes a string only at a boundary — a step that works on the string
// form (#sanitize, #minify, #readability, an external shell mod), or the end
// of the pipeline. The verbatim-on-no-op contract survives unchanged: the DOM
// is rendered back only when some step actually reported a change.
//
// DOMProcessor is the step type that opts in; a plain Processor still works
// and simply forces the materialization it always implied.

// DOMProcessor is a compiled built-in pipeline step that reads and mutates the
// item's content as a parsed DOM instead of a string. body is the synthetic
// <body> whose children are the content fragment (the shape parseBodyHTML
// builds). Returning changed=true marks the session dirty, so the DOM is
// rendered back into RawItem.Content at the next string boundary; returning
// false leaves the content string untouched, byte for byte.
//
// A step still receives the item — for the fields that are NOT content (Raw,
// Link, Lang) — but must neither read nor write i.Content: the session owns
// it, so the string is STALE for as long as an earlier DOM step's changes are
// unrendered, and a write would be discarded by the next flush. The body is
// the content.
type DOMProcessor func(ctx context.Context, i *RawItem, body *html.Node) (changed bool, err error)

var domRegistry = map[string]func(Params) (DOMProcessor, error){}

// RegisterDOM registers a DOM-capable built-in available as "#name", the
// Session-aware sibling of Register: compile turns a token's parameters into
// the step once per Compile, and rejects a bad one there.
func RegisterDOM(name string, compile func(Params) (DOMProcessor, error)) {
	domRegistry[register(name)] = compile
}

// RegisterDOMBody registers the common shape: a parameterless built-in that
// walks the body and reports whether it changed anything. The "takes no
// parameters" contract (p.only) is then the engine's, stated once, instead of
// being restated by each such module's identical wrapper. Built-ins that DO
// take parameters, or that need the item, use RegisterDOM directly.
func RegisterDOMBody(name string, fn func(body *html.Node) bool) {
	RegisterDOM(name, func(p Params) (DOMProcessor, error) {
		if err := p.only(); err != nil {
			return nil, err
		}
		return func(_ context.Context, _ *RawItem, body *html.Node) (bool, error) {
			return fn(body), nil
		}, nil
	})
}

// Session is one item's content session: the parsed form of RawItem.Content,
// shared across a run of DOM steps and materialized back into the string only
// at a boundary. Not safe for concurrent use: one item, one goroutine.
type Session struct {
	i *RawItem

	// checked is the content string NewCheckedSession's scan passed, the
	// parse guard's (D110); hasChecked says there is one. DOM() parses that
	// exact string without scanning it again; any other string, a step's
	// rewrite or the caller's replacement of content that failed, goes through
	// ParseBodyFragment's scan.
	checked    string
	hasChecked bool

	// body is the parse of src; parsed records that the attempt was made (body
	// stays nil when the fragment does not parse, and a second DOM() for the
	// same string must not retry it). dirty means some step reported a change
	// that has not been rendered back yet.
	body   *html.Node
	src    string
	parsed bool
	dirty  bool

	// rev counts content mutations — DOM changes and string steps that
	// rewrote Content alike. Callers use it to answer "did anything touch the
	// content?" without holding (and therefore materializing) a before-image.
	rev int
}

// NewSession starts a content session for one item. The item's content is not
// parsed until a DOM step (or DOM()) asks for it, so a string-only pipeline
// costs nothing.
func NewSession(i *RawItem) *Session {
	return &Session{i: i}
}

// NewCheckedSession is NewSession for an item whose content the parse guard
// (D110) has not seen yet: it scans i.Content once (Amplifies) and reports
// whether the content passed. A pass records that exact string, and DOM()
// parses it without the second scan ParseBodyFragment would run over it; a
// failure records nothing, so what the caller puts in its place (Defuse) is
// scanned at its parse, as is every string a step writes later.
func NewCheckedSession(i *RawItem) (s *Session, passed bool) {
	s = NewSession(i)
	if Amplifies(i.Content) {
		return s, false
	}
	s.checked, s.hasChecked = i.Content, true
	return s, true
}

// DOM returns the item's content as a parsed body node, parsing on first use
// and re-parsing whenever the content string changed underneath (a string step
// or an external mod rewrote it). It returns nil when the fragment does not
// parse — every caller treats that as "pass the content through untouched".
// The parse runs the guard's scan (ParseBodyFragment) unless the content is
// byte for byte the string NewCheckedSession's scan passed (D110).
func (s *Session) DOM() *html.Node {
	if s.parsed && s.src == s.i.Content {
		return s.body
	}
	if s.hasChecked && s.i.Content == s.checked {
		s.body = bodyOf(parseFragment(s.i.Content))
	} else {
		s.body = parseBodyHTML(s.i.Content)
	}
	s.src = s.i.Content
	s.parsed = true
	s.dirty = false
	return s.body
}

// Changed marks the DOM mutated, so the next Flush renders it back into
// RawItem.Content. A step that changed nothing must not call it: that is what
// keeps a no-op pass byte-identical.
func (s *Session) Changed() {
	s.dirty = true
	s.rev++
}

// Rev is the content mutation counter (see Session.rev). Compare two readings
// to learn whether anything rewrote the content in between.
func (s *Session) Rev() int { return s.rev }

// Flush materializes a dirty DOM back into RawItem.Content. It is the boundary
// every string-form reader must cross first, and it is idempotent.
//
// A render failure keeps the last materialized string (the same fail-safe each
// step used to apply on its own) and DROPS the DOM, so the next step re-parses
// from the content that is actually stored rather than re-rendering a body
// that already proved unrenderable. html.Render only fails on a malformed node
// tree, which the parser cannot produce — the cost of the accumulated changes
// being discarded together is accepted for that.
func (s *Session) Flush() {
	if !s.dirty {
		return
	}
	s.dirty = false
	if s.body == nil {
		return
	}
	out, ok := renderBodyHTML(s.body)
	if !ok {
		s.drop()
		return
	}
	s.i.Content = out
	s.src = out
}

// Close ends the session, materializing any pending DOM changes. Callers
// defer it; it is idempotent, so an explicit Close before reading the content
// string is the normal way to end a pipeline.
func (s *Session) Close() { s.Flush() }

// drop discards the parse and any unrendered change in it, so the next DOM()
// re-parses the content string, which keeps its last materialized form.
func (s *Session) drop() {
	s.body, s.parsed, s.dirty = nil, false, false
}

// Process runs one compiled step against the session's item. A DOM-capable
// built-in runs on the shared parse; anything else (a string built-in, a shell
// command) first materializes the DOM, since it reads RawItem.Content.
//
// A panic in the step is contained to it (D125): logged with its stack, it
// becomes the step's error, so the caller drops the item as for any step
// error, rather than the panic failing the whole feed. It also drops the
// session's parse: a DOM step may have left the shared tree half-mutated, and
// nothing may render it, so the content string keeps its last materialized
// form and the unrendered changes of the run go with the tree, as with a
// failed render (Flush). No snapshot is restored: under one parse there is no
// per-step before-image to restore.
func (s *Session) Process(ctx context.Context, st *Step) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.drop()
			slog.Error("pipeline step panicked; recovered", "step", st.token, "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("panicked: %v", r)
		}
	}()
	if st.dom != nil {
		body := s.DOM()
		if body == nil {
			// Unparseable content: the DOM steps' shared fail-open — leave the
			// item exactly as it is rather than failing it.
			return nil
		}
		changed, err := st.dom(ctx, s.i, body)
		if changed {
			s.Changed()
		}
		return err
	}

	s.Flush()
	before := s.i.Content
	if st.str != nil {
		err = st.str(ctx, s.i)
	} else {
		err = runExternal(ctx, st.token, s.i)
	}
	if s.i.Content != before {
		s.rev++
	}
	return err
}
