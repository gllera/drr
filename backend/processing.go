package main

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"
	// xhtml: the stdlib "html" above owns the unqualified name here.
	xhtml "golang.org/x/net/html"

	"drr/mod"
)

var titlePolicy = bluemonday.StrictPolicy()

// processItem runs a RawItem through the compiled pipeline and normalises
// Title/Link/Content, leaving the item store-ready. It is a pure, store-free
// transform: GUID and Published are immutable for every step in the pipeline,
// and a change is reported as an error attributing the offending module. A
// step's error, a panic contained to its step included (mod.Session.Process),
// is the item's: the caller drops it.
// The store-side asset-upload step (feed.fetch's inline upload step) is
// deliberately NOT here — it performs I/O and applies only on the fetch path,
// so feed.fetch runs it after this returns. Callers without a store (preview,
// tests) get the finished content directly.
//
// feedLang is the language the SOURCE declares for the whole feed
// (ingest.Result.Lang), the last resort of the language stamp below; "" when
// the source declares none, which is the common case.
func processItem(ctx context.Context, pipe *mod.Pipeline, i *mod.RawItem, feedLang string) error {
	_, err := processItemBy(ctx, pipe, i, feedLang)
	return err
}

// processItemBy is processItem that also names the step that dropped the item
// (D176): a built-in by its name without the "#", a shell step by its
// pipe token. "" when the item was not dropped, or was dropped before the pipe.
func processItemBy(ctx context.Context, pipe *mod.Pipeline, i *mod.RawItem, feedLang string) (droppedBy string, err error) {
	// One content session for the whole item: the always-on steps below and
	// every DOM-capable pipeline step share ONE parse of the content, and the
	// string is materialized only at a boundary (a string-form step, or the
	// normalization after the loop). See mod/session.go.
	//
	// Every parse below refuses content whose tree could amplify (D110),
	// so the absolutizer, the language stamp and every DOM step would pass
	// such an item through untouched. The session scans the content once
	// (NewCheckedSession), before anything parses it: content that passed is
	// parsed without a second scan, and a flagged one is defused here, so the
	// pipeline runs on a copy it can parse (scanned at its parse, as is every
	// string a step writes), and says so.
	sess, passed := mod.NewCheckedSession(i)
	defer sess.Close()
	if !passed {
		slog.Log(ctx, mod.LogLevel(ctx), "defusing item content that could amplify the HTML parser's tree",
			"link", i.Link, "bytes", len(i.Content))
		i.Content = mod.Defuse(i.Content)
	}

	// Always-on URL normalization, BEFORE the pipeline: relative refs in the
	// feed's own markup resolve against the item's link, not the reader's own
	// origin (see absolutizeContent).
	absolutizeContent(sess, i.Link)
	// Always-on language stamp, BEFORE the pipeline so every step can read
	// i.Lang — #filter keep_lang consumes it instead of detecting on its own.
	// Precedence, strictly: a per-item declared Lang (the ingest strategy said
	// so about THIS item) > a confident detection > the feed's own declared
	// language. Detection reads the session's DOM (markup stripped), so raw
	// pre-sanitize content detects the same as clean text; its fail-open path
	// (short text, low confidence) leaves Lang empty.
	preTitle, preRev := i.Title, sess.Rev()
	if i.Lang == "" {
		i.Lang = mod.DetectLangNode(preTitle, sess.DOM())
	}
	// Last resort: what the feed declares about itself. Detection's gate is
	// deliberately conservative, so short microblog-style items — exactly the
	// ones a keep_lang pipe most needs a value for — routinely reach here
	// unstamped. Normalized through mod.NormalizeLangCode, which answers "" for
	// a tag that is not a code we recognize: a publisher's junk <language> must
	// stamp nothing rather than something confidently wrong. Remembered in
	// declaredLang so the post-pipe retry below can tell its own fallback from
	// a value a pipeline step chose.
	declaredLang := ""
	if i.Lang == "" {
		declaredLang = mod.NormalizeLangCode(feedLang)
		i.Lang = declaredLang
	}
	if steps := pipe.Steps(); len(steps) > 0 {
		GUID := i.GUID
		hadPub := i.Published != nil
		var pub time.Time
		if hadPub {
			pub = *i.Published
		}
		for _, st := range steps {
			m := st.Token()
			if err := sess.Process(ctx, st); err != nil {
				return "", fmt.Errorf("module %q failed: %w", m, err)
			}
			if GUID != i.GUID {
				return "", fmt.Errorf("module %q changed GUID", m)
			}
			hasPub := i.Published != nil
			if hasPub != hadPub || (hasPub && !pub.Equal(*i.Published)) {
				return "", fmt.Errorf("module %q changed Published", m)
			}
			// A drop signal short-circuits the remaining steps and skips
			// post-loop normalization — a dropped item is never stored, so
			// normalizing its fields is wasteful and misleading.
			if i.Drop {
				return stepName(m), nil
			}
			// A held item stops here too (D186): the fetch leaves
			// it out whole, so no later step (#ai, a shell command) spends
			// on it, and the next fetch runs the whole pipe again.
			if i.Held {
				return "", nil
			}
		}
	}
	// Materialize the DOM: everything below reads and rewrites the content
	// STRING. Close is idempotent, so the deferred one above becomes a no-op.
	sess.Close()
	i.Title = html.UnescapeString(titlePolicy.Sanitize(i.Title))
	i.Title = strings.Join(strings.Fields(strings.Map(stripControlKeepWS, i.Title)), " ")
	i.Link = strings.Map(stripControl, i.Link)
	i.Content = strings.Map(stripControlKeepWS, i.Content)
	// Second detection attempt, only when the pre-pipe pass came up empty and
	// the text it judged is no longer the text we hold — a step may have grown
	// the content past the gate (#readability replacing a short teaser with the
	// full article body).
	//
	// "Came up empty" includes an item still carrying the feed-declared
	// fallback: detection outranks it, so a step that grew the content must be
	// allowed to replace it. The value being ours is what the comparison
	// against declaredLang establishes — once a pipeline step has overridden
	// Lang, the item no longer holds a fallback and is left alone. And the
	// retry only overwrites on a real code: assigning unconditionally was safe
	// while the field could only be empty here, but it would now clear a good
	// fallback whenever the re-detection abstains too.
	//
	// The guard tracks whether DetectLangNode's exact INPUTS changed, not their
	// sizes. Skipping is then provably safe: DetectLangNode is a pure function
	// of (title, content DOM), so unchanged inputs give the identical answer. A size
	// comparison is not safe in either direction — the gate is a rune count of
	// EXTRACTED TEXT, while bytes are mostly markup, so a byte-heavy text-poor
	// teaser replaced by a byte-light text-rich body is a genuine growth that
	// shrinks, and the retry that case exists for would be skipped.
	//
	// The content side is the session's mutation counter rather than a
	// before-image: holding one would force the pre-pipe materialization the
	// session exists to avoid. It counts a step that rewrote the content, so
	// it answers the same question — with one deliberate exclusion, the
	// control-character strip just above, which cannot change a classification
	// (control characters are not letters, and the detector folds whitespace).
	if (i.Lang == "" || i.Lang == declaredLang) && (i.Title != preTitle || sess.Rev() != preRev) {
		// Through the session, like the pre-pipe stamp: when the pipe ended in
		// a DOM step the parse is already in hand, and when it did not, DOM()
		// re-parses the item's current content.
		if code := mod.DetectLangNode(i.Title, sess.DOM()); code != "" {
			i.Lang = code
		}
	}
	return "", nil
}

// stepName is a pipe token as a recording names it: a built-in without its
// "#" and parameters, a shell command as written.
func stepName(token string) string {
	if rest, ok := strings.CutPrefix(token, "#"); ok {
		name, _, _ := strings.Cut(rest, " ")
		return name
	}
	return token
}

// absolutizeContent resolves relative URL references in the session's content
// against the item's own link (mod.AbsolutizeNodes says which attributes and
// values). The reader resolves a relative reference against its own origin,
// so a feed shipping src="/images/x.jpg" would otherwise store a URL that
// 404s against drr forever: a stored article is never rewritten, so there is
// no repair. Runs pre-pipeline (beside the lang stamp) so every step,
// #selfhost included, sees resolvable URLs. It sees only the feed's own
// markup: a step that replaces the content afterwards owns the URLs of what it
// brings — #readability resolves its page's against the page's final URL
// (D109), and an external mod's output stays as the mod wrote it. An
// unusable link, unparseable content, and a no-op pass all leave the content
// verbatim — it rewrites the session's DOM in place and reports the change, so
// nothing is re-rendered until a boundary needs the string.
func absolutizeContent(sess *mod.Session, link string) {
	base, ok := mod.ParseHTTPURL(strings.TrimSpace(link))
	if !ok {
		return
	}
	body := sess.DOM()
	if body == nil {
		return
	}
	// page=false: the asset attributes only, with "assets/" keys kept — the
	// set this pass has always resolved, so what a feed stores is unchanged.
	if mod.AbsolutizeNodes([]*xhtml.Node{body}, base, false) {
		sess.Changed()
	}
}

// isC1 reports whether r is a C1 control (U+0080–U+009F). C1 controls have no
// printable glyph and no legitimate use in feed text, but survive #sanitize /
// #minify, so they would otherwise reach the reader (e.g. via a numeric ref
// like &#x9b;) and corrupt rendering or smuggle control bytes downstream.
func isC1(r rune) bool {
	return r >= 0x80 && r <= 0x9f
}

func stripControl(r rune) rune {
	if r <= ' ' || r == 0x7f || isC1(r) {
		return -1
	}
	return r
}

func stripControlKeepWS(r rune) rune {
	if (r < ' ' && r != '\t' && r != '\n' && r != '\r') || r == 0x7f || isC1(r) {
		return -1
	}
	return r
}

func validFeedURL(raw string) bool {
	if isDigestURL(raw) { // a #digest feed's parameters, not a location (D159)
		_, err := parseDigestURL(raw)
		return err == nil
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && u.Host != ""
}
