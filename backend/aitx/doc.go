// Package aitx is the AI transform: an operator-written prompt, a field
// declaration and a Go html/template that rewrite one article at fetch time
// (D140, the AI-transforms design §4), or, for a transform whose use is summary, make the summary
// card stored beside it (D156).
//
// Parse turns a transform's YAML spec into a *Transform whose declaration has
// become a strict JSON schema (Schema) and whose template has been parsed and
// dry-run against a sample answer of the declared shape, so a transform that
// Parse accepts is never in a state the step cannot use. The package does no
// I/O: the API call, the id substitution and the store belong to later layers.
//
// The files, in the order an article goes through them:
//   - spec.go parses the YAML spec (prompt, fields, template, the optional
//     title, use and dedup, with size caps and the name rules) and
//     holds each use's system preamble; schema.go builds the strict
//     JSON schema from the fields; render.go parses the template and the title
//     template (both with the pct helper), dry-runs them and executes them.
//   - compact.go turns an article's HTML into the compact text the model reads,
//     with an id for every link and image with a web URL, within the byte cap;
//     for a summary a <pre> block keeps its lines and indentation (its links
//     as their text, no image in it), and a self-hosted asset key is an
//     image id too.
//   - engine.go is the process's Engine: the request (cached system prompt, no
//     tools, the schema as the output format), the failure reasons, the daily
//     token cap, which each live call holds its estimate against while it
//     runs (D234), and the per-transform counters (in
//     memory, per process).
//     key.go reads the key file; client.go is what the Engine shares with the
//     sorter's classifier (backend/categorize.go): the client, the flag
//     checks, the answer's text, a refusal's error and the configuration's
//     failures.
//   - apply.go checks an answer (ids the article was given, verbatim values
//     found in it, after NFC, with whitespace ignored and dashes read as
//     hyphens, and code values found with their whitespace exact but for
//     no-break spaces) and renders it; a summary drops a value that fails its
//     check instead of the answer.
//   - dedup.go (D184) checks a rewrite's dedup: paths against the
//     fields and makes the card's dedup key from a checked answer: the
//     transform's name and each path's value (a price as its cents, the
//     currency ignored, other text folded as the store folds a title), hashed
//     to an int64, none for a null value or a list answer of other than one
//     item.
//   - A digest (D159) reads a window of articles, not one:
//     window.go numbers them and lays out the text the model reads, and
//     digest.go checks the answer strictly (every ref the number of one of
//     the window's articles), renders the edition with each ref resolved
//     to the article and its in-reader link, and makes the digest's batch
//     request, batch answer and live call.
//
// Every failure leaves the article as it was; Rewrite returns an Outcome, never
// an error, and the caller (backend/ai.go) logs the reason.
package aitx
