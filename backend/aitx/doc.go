// Package aitx is the AI transform: an operator-written prompt, a field
// declaration and a Go html/template that rewrite one article at fetch time
// (D140, spec §4).
//
// Parse turns a transform's YAML spec into a *Transform whose declaration has
// become a strict JSON schema (Schema) and whose template has been parsed and
// dry-run against a sample answer of the declared shape, so a transform that
// Parse accepts is never in a state the step cannot use. The package does no
// I/O: the API call, the id substitution and the store belong to later layers.
//
// The files, in the order an article goes through them:
//   - spec.go parses the YAML spec (prompt, fields, template and the optional
//     title, with size caps and the name rules); schema.go builds the strict
//     JSON schema from the fields; render.go parses the template and the title
//     template (both with the pct helper), dry-runs them and executes them.
//   - compact.go turns an article's HTML into the compact text the model reads,
//     with an id for every link and image, within the byte cap.
//   - engine.go is the process's Engine: the request (cached system prompt, no
//     tools, the schema as the output format), the failure reasons, the daily
//     token cap and the per-transform counters (in memory, per process).
//     key.go reads the key file; client.go is what the Engine shares with the
//     sorter's classifier (backend/categorize.go): the client, the flag
//     checks, the answer's text, a refusal's error and the configuration's
//     failures.
//   - apply.go checks an answer (ids the article was given, verbatim values
//     found in it, after NFC, with whitespace ignored and dashes read as
//     hyphens) and renders it.
//
// Every failure leaves the article as it was; Rewrite returns an Outcome, never
// an error, and the caller (backend/ai.go) logs the reason.
package aitx
