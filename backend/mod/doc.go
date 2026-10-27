// Package mod is the content pipeline: the built-in modules (#sanitize,
// #minify, #readability, #ai, #filter, #dedupmedia, #unlazy, #embed, #enclosure,
// #untrack, #selfhost, #strip), external (shell) steps, the subprocess
// environment and its secret scopes (secrets.go), and the HTML parser's
// amplification guard.
//
// A pipe is compiled once per fetch into stateless steps (Compile, D125): each
// built-in's compile function (Register, RegisterDOM) parses its token's
// parameters once, so a bad one fails the pipe there, and the compiled
// Pipeline is safe for concurrent use. A Session (session.go) runs it over one
// item, parsing the content once for every DOM step in a row; a step's panic
// costs its item, never its feed.
//
// amplify.go is the write path's parse guard (D110): Amplifies flags content
// whose tree could amplify, ParseBodyFragment (helper_assets.go), the one
// parse, refuses it with ErrAmplifies, the fetch's processItem defuses such an
// item before the pipeline (Defuse), and #readability refuses such a page.
// processItem's session (NewCheckedSession) scans the item's content once and
// parses that exact string without a second scan.
//
// The per-module and per-parameter catalog is backend/docs/ARCHITECTURE.md's
// "Module System" section.
package mod
