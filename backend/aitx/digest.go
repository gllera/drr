// D159: digest.go checks and renders a digest's answer over its
// window, and makes the digest's calls: its batch request, its batch
// answer and the live call a preview makes (the digest design §5.3, §5.5).
package aitx

import (
	"context"
	"math"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/anthropics/anthropic-sdk-go"

	"drr/internal/jsonx"
)

// Edition is an applied digest answer: its title, its rendered HTML, and
// the distinct ids of the articles it cites. Refs follow the declared
// fields' order (each field in turn, a list's items in theirs), not the
// order of the answer's members, which the decoded answer does not keep.
type Edition struct {
	Title, HTML string
	Refs        []int64
}

// ApplyDigest checks answer (the model's JSON) against t's fields and the
// window w, and renders the template and the title template. It is strict,
// as a rewrite is: any value that fails its check fails the whole answer,
// and err is always a *Failure. A wrong shape, or JSON that does not parse,
// is bad-answer; a ref that is not the number of one of w's articles (not
// an integer, outside 1..N, or null where the field is not optional: null is
// never read as an article) is unknown-id; a required text that is null or
// blank, or a template that renders nothing, is empty; a template that fails
// is template. Only a field declared with ? may be null, at the top as in a
// list: the schema leaves every top-level value nullable, so this check is
// the rule (the digest schema, D159).
//
// A ref reaches the templates as {title, feed, link, href}, href the
// reader's route to the article, "./#<id>": links never come from the
// model. Both templates also get date (w.Date()) and count (w.Len()), the
// names a digest reserves at the top (D159); with no title template, or
// one that renders nothing or over maxTitleRunes runes, the title is
// "Digest — <date>": an edition has no title of its own to keep.
func (t *Transform) ApplyDigest(w *Window, answer []byte) (Edition, error) {
	ed, f := t.applyDigest(w, answer)
	if f != nil {
		return Edition{}, f
	}
	return ed, nil
}

// applyDigest is ApplyDigest with its failure typed, for AnswerDigest.
func (t *Transform) applyDigest(w *Window, answer []byte) (Edition, *Failure) {
	if !t.IsDigest() {
		return Edition{}, notDigest(t)
	}
	var data map[string]any
	if err := jsonx.Unmarshal(answer, &data); err != nil {
		return Edition{}, fail("bad-answer", "not a JSON object: %w", err)
	}
	if data == nil {
		return Edition{}, fail("bad-answer", "the answer is null")
	}
	if len(data) != len(t.Fields) {
		return Edition{}, fail("bad-answer", "members do not match the declared fields")
	}
	c := digestCheck{w: w, seen: map[int64]bool{}}
	for _, f := range t.Fields {
		v, present := data[f.Name]
		if !present {
			return Edition{}, fail("bad-answer", "field %q is missing", f.Name)
		}
		nv, err := c.value(f, v)
		if err != nil {
			return Edition{}, err
		}
		data[f.Name] = nv
	}
	data["date"], data["count"] = w.Date(), w.Len()
	out, err := t.render(data)
	if err != nil {
		return Edition{}, fail("template", "body: %w", err)
	}
	if out = strings.TrimSpace(out); out == "" {
		return Edition{}, fail("empty", "the template rendered nothing")
	}
	title, err := t.renderTitle(data)
	if err != nil {
		return Edition{}, fail("template", "title: %w", err)
	}
	if title == "" {
		title = "Digest — " + w.Date()
	}
	return Edition{Title: title, HTML: out, Refs: c.refs}, nil
}

// notDigest is the failure of a transform whose use is not digest, passed
// where a digest's is wanted: refused before a request and in the check.
func notDigest(t *Transform) *Failure {
	return fail("bad-answer", "transform %q has use %s, not %s", t.Name, t.Use, UseDigest)
}

// digestCheck is one ApplyDigest's walk: the window the refs name and the
// ids cited so far.
type digestCheck struct {
	w    *Window
	refs []int64
	seen map[int64]bool
}

// value checks one value of field f and returns what the templates get.
func (c *digestCheck) value(f Field, v any) (any, *Failure) {
	if v == nil {
		switch {
		case f.Optional:
			return nil, nil
		case f.Type == Text:
			return nil, fail("empty", "field %q is null", f.Name)
		case f.Type == Ref:
			return nil, fail("unknown-id", "field %q is null: it must name one of the window's %d articles", f.Name, c.w.Len())
		}
		return nil, fail("bad-answer", "field %q is null but not optional", f.Name)
	}
	switch f.Type {
	case List:
		rows, ok := v.([]any)
		if !ok {
			return nil, fail("bad-answer", "field %q is not a list", f.Name)
		}
		for _, r := range rows {
			row, ok := r.(map[string]any)
			if !ok || len(row) != len(f.Items) {
				return nil, fail("bad-answer", "field %q: an item does not match the declared fields", f.Name)
			}
			for _, it := range f.Items {
				iv, present := row[it.Name]
				if !present {
					return nil, fail("bad-answer", "field %q: item field %q is missing", f.Name, it.Name)
				}
				nv, err := c.value(it, iv)
				if err != nil {
					return nil, err
				}
				row[it.Name] = nv
			}
		}
		return rows, nil
	case Ref:
		return c.ref(f.Name, v)
	case Bool:
		if _, ok := v.(bool); !ok {
			return nil, fail("bad-answer", "field %q is not a boolean", f.Name)
		}
		return v, nil
	case Text:
		s, ok := v.(string)
		if !ok {
			return nil, fail("bad-answer", "field %q is not text", f.Name)
		}
		if !f.Optional && strings.TrimSpace(s) == "" {
			return nil, fail("empty", "field %q is empty", f.Name)
		}
		return s, nil
	}
	// Parse refuses every other type in a digest (checkUseFields).
	return nil, fail("bad-answer", "field %q: type %s is not a digest's", f.Name, f.Type)
}

// ref resolves a ref's value, the number of one of the window's articles,
// to the article the templates get, and notes its id once.
func (c *digestCheck) ref(name string, v any) (any, *Failure) {
	n, ok := v.(float64)
	if !ok || n != math.Trunc(n) || n < 1 || n > float64(c.w.Len()) {
		b, _ := jsonx.Marshal(v)
		return nil, fail("unknown-id", "field %q: %s is not the number of one of the window's %d articles", name, clip(string(b), 50), c.w.Len())
	}
	a := c.w.arts[int(n)-1]
	if !c.seen[a.ID] {
		c.seen[a.ID] = true
		c.refs = append(c.refs, a.ID)
	}
	return map[string]any{"title": a.Title, "feed": a.Feed, "link": a.Link, "href": "./#" + strconv.FormatInt(a.ID, 10)}, nil
}

// DigestRequest builds a digest's batch request over w as BatchRequest
// builds an article's: the config stop, the cap check, the params (the
// window's text as the user message, nothing compacted) and the same
// reservation and size formulas. Its error is a *Failure (config,
// daily-cap, bad-answer for a transform that is not a digest), already
// counted.
func (e *Engine) DigestRequest(t *Transform, customID string, w *Window) (BatchRequest, error) {
	params, _, f := e.digestParams(t, w, false)
	if f != nil {
		return BatchRequest{}, f
	}
	return batchRequest(t, customID, w.Text(), params), nil
}

// digestParams admits a digest's call over w and builds it (request),
// holding its estimate when live; a transform that is not a digest is refused
// before anything is sent or held.
func (e *Engine) digestParams(t *Transform, w *Window, live bool) (anthropic.MessageNewParams, int64, *Failure) {
	if !t.IsDigest() {
		f := notDigest(t)
		e.failed(t, "", f.Reason, f.Err, true)
		return anthropic.MessageNewParams{}, 0, f
	}
	params, hold, res := e.request(t, w.Text(), "", live)
	if res != nil {
		return params, 0, res.failure()
	}
	return params, hold, nil
}

// AnswerDigest applies a model answer to w as Answer does an article's: it
// counts msg's usage first, whatever follows (the request was paid for),
// then fails on a stop reason other than the end of the turn (refusal,
// max-tokens, api) or on ApplyDigest's checks, each counted under its
// reason; an edition counts as Rewritten.
func (e *Engine) AnswerDigest(t *Transform, w *Window, msg *anthropic.Message) (Edition, *Failure) {
	return e.answerDigest(t, w, msg, 0)
}

// answerDigest is AnswerDigest that also settles a live call's hold with the
// usage, in the same step (D234).
func (e *Engine) answerDigest(t *Transform, w *Window, msg *anthropic.Message, hold int64) (Edition, *Failure) {
	e.countUsage(t.Name, msg.Usage, hold)
	if reason, err := stopFailure(msg); err != nil {
		return Edition{}, e.failed(t, "", reason, err, true).failure()
	}
	ed, f := t.applyDigest(w, []byte(AnswerText(msg)))
	if f != nil {
		e.failed(t, "", f.Reason, f.Err, true)
		return Edition{}, f
	}
	e.mu.Lock()
	e.bump(t.Name, func(s *TransformStats) { s.Rewritten++ })
	e.mu.Unlock()
	return ed, nil
}

// OnItsWay returns ctx traced, and a report of whether a request made under
// it got its connection: from then on the API may have seen the request and
// bill it, so a caller whose call was cut counts the request's estimate
// (D159). It is httptrace's GotConn: it runs on the calling goroutine
// with the connection in hand, before a byte of the request is written, so it
// has run whenever the server saw the request. WroteRequest runs on the
// transport's writer goroutine and may land after a cut call has returned. A
// cut between the two counts too: the safe side.
func OnItsWay(ctx context.Context) (context.Context, func() bool) {
	var on atomic.Bool
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { on.Store(true) },
	}), on.Load
}

// Digest is a digest's live call, for a preview: the request DigestRequest
// would batch, sent under the engine's timeout, and its answer through
// AnswerDigest. A ctx the caller cancelled gives a failure wrapping
// context.Canceled, not counted as a failure. When the cut came once the
// request was on its way, the caller's or the engine's own timeout, the API
// may still answer and bill it, and its usage is never read, so the request's
// estimate (the reservation a batch of it holds) counts against the day
// instead, never zero (D159): a reader whose Preview gave up does not
// take the spend out of the cap. From its admission the call holds that
// estimate against the cap, so previews started together cannot all pass it;
// its usage replaces the hold, or on a failure what it is taken to have cost
// (D234).
func (e *Engine) Digest(ctx context.Context, t *Transform, w *Window) (Edition, *Failure) {
	params, hold, f := e.digestParams(t, w, true)
	if f != nil {
		return Edition{}, f
	}
	held := hold
	defer func() { e.settle(held, 0) }() // a failure's, or a panic's on the way
	traced, onItsWay := OnItsWay(ctx)
	msg, res := e.call(traced, t, params, "")
	if res != nil {
		if (ctx.Err() != nil || res.Reason == "timeout") && onItsWay() {
			e.settle(held, hold) // the hold is the request's estimate
			held = 0
		}
		return Edition{}, res.failure()
	}
	held = 0
	return e.answerDigest(t, w, msg, hold)
}
