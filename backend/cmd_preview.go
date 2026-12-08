package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"drr/aitx"
	"drr/ingest"
	"drr/mod"
)

type PreviewCmd struct {
	Net netFlags `embed:"" group:"Network flags:"`
	// AI runs the pipe's #ai steps; without a key file they keep the posts
	// and the page says so (D140).
	AI      aiFlags      `embed:"" group:"AI transform flags:"`
	Summary summaryFlags `embed:"" group:"Article summary flags:"`
	Digest  digestFlags  `embed:"" group:"Daily digest flags:"`

	URL       *url.URL `arg:"" help:"URL to preview."`
	Summarize bool     `name:"summarize" help:"Also write the summaries the feed would get; spends API calls. Without it a preview never summarizes, a stored feed's Summarize tick included."`
	Recipe    string   `short:"r" default:"default" help:"Preview as if the feed used this recipe."`
	Pipe      []string `short:"p" sep:"none" help:"Ad-hoc pipeline override (repeat -p per step), like a feed-level pipe: overrides the recipe's pipe; #default expands to the recipe's effective pipe."`
	Ingest    string   `short:"i" help:"Ad-hoc ingest override, like a feed-level ingest: built-in ('#feed', '#digest') or shell command. Overrides the recipe's ingest. A '#digest' preview is one live Claude API call at the full price, counted against digest-daily-tokens."`
	Secrets   []string `name:"secrets" sep:"none" help:"Ad-hoc secret-scope grant override (repeat per scope), like a feed-level grant: overrides the recipe's."`
	Addr      string   `short:"a" default:"localhost:8080" env:"DRR_PREVIEW_ADDR" help:"Address to listen on."`
	Day       string   `name:"day" placeholder:"YYYY-MM-DD" help:"Replay the #digest edition of this past UTC day: due at the URL's at on that day, over the articles fetched in the 24 hours up to then, with the feed's previous edition as of then. Only with the #digest ingest; one live call, like any digest preview."`
}

var previewTmpl = template.Must(template.New("preview").Funcs(template.FuncMap{
	// Emitting the article body UNESCAPED is the entire point of `drr preview`:
	// the operator runs it to see what a recipe's pipeline actually produces,
	// and an escaped body would render the HTML as literal text — showing them
	// nothing they came to look at. The page is served on localhost to the
	// operator who invoked the command, from content they are inspecting
	// precisely because they do not trust it yet.
	//nolint:gosec // G203: unescaped by design; this is the preview
	"rawHTML":  func(s string) template.HTML { return template.HTML(s) },
	"unixTime": func(ts int64) string { return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04:05 UTC") },
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 8 8' fill='%23f26522'><circle cx='1' cy='7' r='1'/><path d='M0 3v1a4 4 0 014 4h1A5 5 0 000 3z'/><path d='M0 0v1a7 7 0 017 7h1A8 8 0 000 0z'/></svg>" />
<title>drr - Preview</title>
<style>
  :root { color-scheme: light dark; }
  body { max-width: 800px; margin: 0 auto; padding: 1em; font-family: sans-serif; }
  article { border-bottom: 1px solid #ccc; padding: 1em 0; }
  article:last-child { border-bottom: none; }
  .meta { color: #666; font-size: 0.85em; }
  h2 { margin: 0 0 0.3em; }
  h2 a { text-decoration: none; color: #1a0dab; }
  h2 a:hover { text-decoration: underline; }
  .content { margin-top: 0.5em; line-height: 1.5; overflow-wrap: break-word; word-break: break-word; }
  .content img { max-width: 100%; height: auto; }
  .banner { border: 1px solid #c90; background: #fff4d6; color: #5a4300; padding: 0.5em 0.8em; border-radius: 4px; }
  @media (prefers-color-scheme: dark) {
    body { background: #1a1a1a; color: #e0e0e0; }
    h2 a { color: #8ab4f8; }
    .meta { color: #999; }
    article { border-color: #444; }
    .banner { background: #3a2f10; color: #f0d890; border-color: #806020; }
  }
</style>
</head>
<body>
<main>
{{with .AIOff}}<p class="banner">AI transforms are off: {{.}}. The #ai steps kept every post as it is.</p>{{end}}
{{with .SummaryOff}}<p class="banner">Summaries are off: {{.}}. The posts are shown without them.</p>{{end}}
{{if not .Items}}<p>No articles found.</p>{{else}}
{{range .Items}}
<article>
  <h2>{{if .Link}}<a href="{{.Link}}">{{.Title}}</a>{{else}}{{.Title}}{{end}}</h2>
  <div class="meta">{{unixTime .Published}}</div>
  {{with .Summary}}<div class="summary">{{rawHTML .}}</div>{{end}}
  <div class="content">{{rawHTML .Content}}</div>
</article>
{{end}}
{{end}}
</main>
</body>
</html>`))

// previewFetch runs the ingest half of a preview/resolve probe: it resolves
// the effective ingest strategy (ingestOverride acting as a feed-level
// override over the recipe's, over the default's) and fetches rawURL through
// it on a one-shot client. Shared by renderPreview (which then runs the
// pipeline) and resolveProbe (which only reads the wire's metadata).
func previewFetch(ctx context.Context, recipes map[string]Recipe, recipeName, ingestOverride, rawURL string) (ingest.Result, error) {
	// The shared probe client and a pooled body buffer, like every other
	// subscribe-time probe: a client per call built a transport whose idle
	// keep-alives had to be thrown away again (they were, deliberately) rather
	// than reused by the next probe, and the buffer is --max-feed-size, 5 MB by
	// default, per call (FET14).
	buf, release := ingest.ProbeBuf(globals.MaxFeedSize * (1 << 10))
	defer release()

	name := effectiveRecipe(recipes, recipeName, Recipe{Ingest: ingestOverride}).Ingest
	result, err := ingest.Fetch(ctx, name, resolveClient(), buf, ingest.Request{URL: rawURL, MaxSize: len(buf) - 1})
	if err != nil {
		return ingest.Result{}, fmt.Errorf("ingest %q: %w", name, err)
	}
	return result, nil
}

// resolveProbe is the look-before-you-subscribe probe behind POST /api/resolve
// and drr_resolve_feed: it fetches rawURL through the recipe's ingest (with the
// same feed-level overrides as renderPreview) and reports the resolved feed URL
// (subscribe-time discovery folds a homepage to its advertised feed), the
// feed-level title and the item count. Read-only and advisory — save
// re-resolves server-side, so a skipped or failed probe never blocks an add.
func resolveProbe(ctx context.Context, recipeName, ingestOverride string, secretsOverride []string, rawURL string) (resolveFeedOut, error) {
	if !validFeedURL(rawURL) {
		return resolveFeedOut{}, fmt.Errorf("invalid url %q", rawURL)
	}
	recipes, err := probeRecipes(ctx, "drr feed add", recipeName, ingestOverride, secretsOverride, rawURL)
	if err != nil {
		return resolveFeedOut{}, err
	}
	// The probe simulates the feed's fetch, secret grant included — an
	// external ingest needing its credentials must resolve here too.
	ctx = grantSecrets(ctx, recipes, recipeName, secretsOverride)
	res, err := previewFetch(ctx, recipes, recipeName, ingestOverride, rawURL)
	if err != nil {
		return resolveFeedOut{}, err
	}
	out := resolveFeedOut{URL: res.ResolvedURL, Title: res.Title, Items: len(res.Items)}
	if out.URL == "" {
		out.URL = rawURL
	}
	return out, nil
}

// previewPage is a preview's result: the processed posts, and AIOff, why
// the pipe's #ai steps kept every post when the process runs none (no
// ai-key-file, or a stopped engine: the AI-transforms design §5.5, D140). Items carry their Summary
// when the preview summarized, and SummaryOff says why nothing was when it was
// asked to and could not (D156, the summaries design §4.7): no engine, no stored
// "summary" transform, the breaker's pause (with the time calls resume) or
// the daily cap.
type previewPage struct {
	Items      []*Item
	AIOff      string
	SummaryOff string
}

// previewPageOf is renderPreview over the store's own recipes and AI
// transforms: the one entry point `drr preview`, POST /api/preview and
// drr_preview_feed share. They are read in a short read-only scope that
// closes before the network preview starts. A remote preview's refusal, of a
// new command or of a new pairing of a command with a secret scope
// (D200), names `drr recipe set`, which stores it (a preview
// stores nothing, so `drr preview` would leave the remote one refused); of a
// pairing on a host no stored feed fetches with it (D202), `drr
// feed add`, which stores the first feed there. A
// pipe with #ai steps reads the transforms in the same scope: one the store
// does not hold (or cannot parse) is refused as a fetch refuses it, key or no
// key. With the process's usable AI engine the steps call it; without one
// they keep every post and the page says why (the AI-transforms design §5.5, D140). The calls count against the process's
// cap.
//
// Summaries (D156, the summaries design §4.7): a preview summarizes only when summarize is set
// (`drr preview --summarize`, drr_preview_feed's summarize); a stored feed's
// own Summarize tick does not turn it on, and POST /api/preview never asks, so
// a preview click spends no API call. The calls are the fetch's own
// (summaryRun), best effort, after the pipe; without an engine or the stored
// "summary" transform, or when the breaker or the daily cap stopped every call,
// the page says why (SummaryOff) and previews as before. limit bounds the items
// summarized to the first limit (the MCP tool returns only that many; 0 means
// all, as the CLI page shows them all), so a long feed does not pay for
// articles nobody sees. Their log lines name rawURL: a preview is of a URL,
// stored feed or not.
func previewPageOf(ctx context.Context, recipeName string, pipeOverride []string, ingestOverride string, secretsOverride []string, rawURL string, summarize bool, limit int) (previewPage, error) {
	eng, why := usableAI()
	var recipes map[string]Recipe
	var names []string
	var transforms map[string]*aitx.Transform
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		if recipes, err = probeRead(ctx, db, "drr recipe set", ingestOverride, pipeOverride); err != nil {
			return err
		}
		if err = refuseNewGrants(ctx, db, "drr recipe set", "drr feed add", func(recipes map[string]Recipe, _ map[int]*Feed) []runUse {
			run := effectiveRecipe(recipes, recipeName, Recipe{Ingest: ingestOverride, Pipe: pipeOverride, Secrets: secretsOverride})
			return []runUse{{run: run, url: rawURL, fetches: true}}
		}); err != nil {
			return err
		}
		names = mod.AITransforms(effectiveRecipe(recipes, recipeName, Recipe{Pipe: pipeOverride}).Pipe)
		if len(names) == 0 && !summarize {
			return nil
		}
		transforms, err = loadTransforms(ctx, db)
		return err
	})
	if err != nil {
		return previewPage{}, err
	}
	run := &aiRun{engine: eng, transforms: transforms}
	if err := run.unknownTransform(names); err != nil {
		return previewPage{}, err
	}
	var page previewPage
	switch {
	case len(names) == 0:
	case eng == nil:
		page.AIOff = why
	default:
		ctx = mod.WithRewriter(ctx, feedRewriter{run: run, feed: rawURL})
	}
	page.Items, err = renderPreview(ctx, recipes, recipeName, pipeOverride, ingestOverride, secretsOverride, rawURL)
	if err != nil || !summarize {
		return page, err
	}
	sumEng, sumWhy := usableSummary()
	sum := newSummaryRun(sumEng, sumWhy, transforms)
	if !sum.ready() {
		page.SummaryOff = sum.off
		return page, nil
	}
	items := page.Items
	if limit > 0 && limit < len(items) {
		items = items[:limit]
	}
	syncSummaryUsage(context.WithoutCancel(ctx), sumEng) // a stored day at the cap holds (D158)
	page.SummaryOff = sum.stoppedBy(sum.summarize(ctx, rawURL, items))
	syncSummaryUsage(context.WithoutCancel(ctx), sumEng) // D158
	return page, nil
}

// previewText is the summaries of a page as text, what `drr preview` prints
// when it summarized: each item's title, the summary's plain text indented
// under it, or the reason nothing was summarized (D156).
func previewText(page previewPage) string {
	var b strings.Builder
	if page.SummaryOff != "" {
		fmt.Fprintf(&b, "Summaries are off: %s.\n", page.SummaryOff)
	}
	for _, it := range page.Items {
		if it.Summary == "" {
			continue
		}
		fmt.Fprintf(&b, "%s\n", it.Title)
		text, _ := htmlText(it.Summary, 1<<16)
		for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
			fmt.Fprintf(&b, "    %s\n", line)
		}
	}
	return b.String()
}

// probeRecipes reads the store's recipes for a resolve probe, in a short
// read-only scope that closes before the probe's network I/O (probeRead).
// For a remote caller it also refuses a new pairing of the ingest with a
// secret scope (D200), or one on a host no stored feed fetches with it
// (D202, rawURL's): the run a feed carrying the overrides on
// recipeName makes, without its pipe, which a resolve does not run (the feed
// editor probes a stored feed's ingest without its own pipe, which may differ
// from its recipe's).
func probeRecipes(ctx context.Context, cli, recipeName, ingestOverride string, secretsOverride []string, rawURL string) (map[string]Recipe, error) {
	var recipes map[string]Recipe
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		if recipes, err = probeRead(ctx, db, cli, ingestOverride, nil); err != nil {
			return err
		}
		return refuseNewGrants(ctx, db, cli, cli, func(recipes map[string]Recipe, _ map[int]*Feed) []runUse {
			run := effectiveRecipe(recipes, recipeName, Recipe{Ingest: ingestOverride, Secrets: secretsOverride})
			return []runUse{{run: Recipe{Ingest: run.Ingest, Secrets: run.Secrets}, url: rawURL, fetches: true}}
		})
	})
	return recipes, err
}

// probeRead is a probe's read inside the caller's scope: the store's recipes,
// refusing first a remote caller's override that names a new shell command
// (D114): the probes run the ingest and pipe they are handed, exactly as
// given.
func probeRead(ctx context.Context, db *DB, cli, ingestOverride string, pipeOverride []string) (map[string]Recipe, error) {
	if err := refuseNewCommands(ctx, db, cli, ingestOverride, pipeOverride); err != nil {
		return nil, err
	}
	return db.Recipes(ctx)
}

// renderPreview fetches url through the resolved recipe's ingest, runs the
// module pipeline, and returns the processed articles (previewPageOf is its
// entry point over the store's recipes). Optional ad-hoc overrides with
// feed-level semantics (the same resolution Feed.Fetch applies to a feed's
// own Ingest/Pipe/Secrets): a non-empty pipeOverride replaces the recipe's
// effective pipe, #default inside it expanding to that pipe; a non-empty
// ingestOverride wins over the recipe's ingest; a non-empty secretsOverride
// wins over the recipe's secret-scope grant (stamped onto ctx up front, so
// both the ingest probe and the pipe see it — exactly what a real fetch does).
func renderPreview(ctx context.Context, recipes map[string]Recipe, recipeName string, pipeOverride []string, ingestOverride string, secretsOverride []string, rawURL string) ([]*Item, error) {
	ctx = grantSecrets(ctx, recipes, recipeName, secretsOverride)
	ctx = mod.WithLogFeed(ctx, rawURL)

	pipe := effectiveRecipe(recipes, recipeName, Recipe{Pipe: pipeOverride}).Pipe
	compiled, err := mod.Compile(pipe)
	if err != nil {
		return nil, fmt.Errorf("invalid pipeline %v: %w", pipe, err)
	}

	var result ingest.Result
	if name := effectiveRecipe(recipes, recipeName, Recipe{Ingest: ingestOverride}).Ingest; name == ingest.Digest {
		// A digest is previewed live over its URL's window (D159), the
		// URL a stored feed or not. Only a preview pays for one: a resolve
		// probe, through previewFetch, never reaches the API.
		result, err = (&Feed{URL: rawURL}).fetchDigest(ctx, &fetchRun{preview: true})
		if err != nil {
			err = fmt.Errorf("ingest %q: %w", ingest.Digest, err)
		}
	} else if _, replay := digestDayOf(ctx); replay {
		// --day replays a digest edition (D165): refused before any
		// fetch on another ingest.
		return nil, refuse("--day replays a %s edition: the preview's ingest is %q (pass -i %s)", ingest.Digest, name, ingest.Digest)
	} else {
		result, err = previewFetch(ctx, recipes, recipeName, ingestOverride, rawURL)
	}
	if err != nil {
		return nil, err
	}

	articles := make([]*Item, 0, len(result.Items))
	for _, i := range result.Items {
		if err := processItem(ctx, compiled, i, result.Lang); err != nil {
			return nil, err
		}
		if i.Drop {
			continue
		}
		var pub int64
		if i.Published != nil {
			pub = i.Published.Unix()
		}
		articles = append(articles, &Item{Title: i.Title, Content: i.Content, Link: i.Link, Published: pub,
			notes: i.Notes})
	}
	return articles, nil
}

// previewHandler serves the preview page of page.
func previewHandler(page previewPage) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := previewTmpl.Execute(w, page); err != nil {
			log.Println("template error:", err)
		}
	})
	return mux
}

func (o *PreviewCmd) Run() error {
	ctx := context.Background()
	if o.Day != "" {
		// A replay of a past #digest edition (D165): checked before
		// anything is installed, and carried to the digest preview on ctx.
		var err error
		if ctx, err = withDigestDay(ctx, o.Day); err != nil {
			return err
		}
	}
	if err := installAIEngines(o.AI, o.Summary, o.Digest); err != nil {
		return err
	}
	page, err := previewPageOf(ctx, o.Recipe, o.Pipe, o.Ingest, o.Secrets, o.URL.String(), o.Summarize, 0)
	if err != nil {
		return err
	}
	// Every call the preview makes is behind it: report them now, as a CLI
	// process does when it ends (the AI-transforms design §6), since the page server runs until
	// the operator kills it.
	logAIUsage()

	fmt.Print(previewText(page))
	fmt.Printf("Serving %d articles at http://%s\n", len(page.Items), o.Addr)
	mux := previewHandler(page)
	// No timeouts, deliberately: this is a foreground debugging server the
	// operator starts to look at one render and stops with Ctrl-C, bound to
	// localhost:8080. There is no untrusted client to slow-read it, and a
	// read deadline on a page the operator leaves open is a worse default.
	//nolint:gosec // G114: local, foreground, operator-lifetime preview server
	return http.ListenAndServe(o.Addr, mux)
}
