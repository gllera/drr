package main

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The sanitizer boundary on the config side (D115). #sanitize is the
// writer half of the XSS boundary, and what passes it is what the store keeps
// for good; but no pipe is required to run it — a feed pipe replaces its
// recipe's, and the browser suite's attack corpus stores a `-p "#minify"` feed
// on purpose, so the reader's own sanitizer meets raw markup. A pipe that
// leaves the boundary open is therefore accepted (validatePipe refuses
// nothing for it) and WARNED about: once at each write that stores it, after
// every check that write makes (D114's included), so a refused write says
// nothing; and once per process when a fetch cycle loads it to run
// (warnStoredSanitizeGaps).

// sanitizeStep is the built-in the boundary is about.
const sanitizeStep = "#sanitize"

// sanitizeGapMsg is the warning's message, write and load alike.
const sanitizeGapMsg = "pipe stores content #sanitize has not passed"

// remoteMarkupSteps are the built-ins that replace an item's content with
// markup fetched from the network, which only a later #sanitize clamps:
// #readability's extracted page (readability.go says to place it before
// #sanitize), and #ai's card, built from the post and the model's words
// (D140).
var remoteMarkupSteps = map[string]bool{"#readability": true, "#ai": true}

// sanitizeGap judges one stored pipe, as written, and returns why it leaves
// the boundary open, or "" when it keeps it. Three ways: no #sanitize at all,
// an external step after the last one (an external step's stdout replaces the
// item, content included, and drr cannot tell one that only reads it), or a
// remoteMarkupSteps built-in after it. The other built-ins after #sanitize
// (#minify, #selfhost) only rewrite what passed it, and pass.
//
// #default stands for the pipe it expands to, the next one down the chain,
// which is a stored pipe too and judged on its own; so it counts as that
// pipe's #sanitize. An empty pipe inherits the same way and has nothing of its
// own to judge, except the default recipe's (isDefault), the bottom of the
// chain, where empty means no pipeline at all.
func sanitizeGap(steps []string, isDefault bool) string {
	if len(steps) == 0 {
		if isDefault {
			return "the default recipe has no pipe, so the feeds that inherit it run no #sanitize"
		}
		return ""
	}
	last := -1 // the last step that sanitizes: #sanitize, or #default's pipe
	for i, s := range steps {
		if name := stepName(s); name == sanitizeStep || name == pipeDefault {
			last = i
		}
	}
	if last < 0 {
		return "no #sanitize step: the feed's markup is stored as fetched"
	}
	for _, s := range steps[last+1:] {
		switch name := stepName(s); {
		case !strings.HasPrefix(name, "#"):
			return fmt.Sprintf("external step %q runs after %s, so what it writes is stored unsanitized", s, stepName(steps[last]))
		case remoteMarkupSteps[name]:
			return fmt.Sprintf("%s runs after %s, so the page it fetches is stored unsanitized", name, stepName(steps[last]))
		}
	}
	return ""
}

// stepName is a pipe step's first word: the built-in's name, or the external
// command's program.
func stepName(step string) string {
	if fields := strings.Fields(step); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// warnRecipeSanitizeGap is the recipe axis's write-time warning: each recipe
// writer (setRecipe, applyConfigDoc) calls it with the pipe it is about to
// store, just before PutRecipe.
func warnRecipeSanitizeGap(name string, pipe []string) {
	if gap := sanitizeGap(pipe, name == defaultRecipeName); gap != "" {
		slog.Warn(sanitizeGapMsg, "recipe", name, "pipe", pipe, "reason", gap)
	}
}

// warnFeedSanitizeGap is the feed axis's: each feed writer (upsertView,
// commitImportedFeeds, applyConfigDoc) calls it with the feed it is about to
// store, just before AddFeed or SaveFeed. A feed being added has no id yet, so
// the line names it by title and URL.
func warnFeedSanitizeGap(ch *Feed) {
	if gap := sanitizeGap(ch.Pipe, false); gap != "" {
		slog.Warn(sanitizeGapMsg, "title", ch.Title, "url", ch.URL, "pipe", ch.Pipe, "reason", gap)
	}
}

// sanitizeGapsWarned holds the stored pipes warnStoredSanitizeGaps has logged
// in this process, keyed by owner and steps: the --interval loop loads them
// every cycle and says so once, and an edited pipe is a new key.
var sanitizeGapsWarned sync.Map

// warnStoredSanitizeGaps is the load-time warning, run by the fetch cycle's
// snapshot over the pipes it is about to run: every recipe's and each
// selected feed's own, each warned once per process.
func warnStoredSanitizeGaps(recipes map[string]Recipe, feeds []*Feed) {
	for _, name := range slices.Sorted(maps.Keys(recipes)) {
		pipe := recipes[name].Pipe
		if gap := sanitizeGap(pipe, name == defaultRecipeName); gap != "" && firstSanitizeGap("recipe "+name, pipe) {
			slog.Warn(sanitizeGapMsg, "recipe", name, "pipe", pipe, "reason", gap)
		}
	}
	for _, ch := range feeds {
		if gap := sanitizeGap(ch.Pipe, false); gap != "" && firstSanitizeGap("feed "+strconv.Itoa(ch.id), ch.Pipe) {
			slog.Warn(sanitizeGapMsg, "feed", ch, "pipe", ch.Pipe, "reason", gap)
		}
	}
}

// firstSanitizeGap records owner's pipe as warned and reports whether it was
// not already.
func firstSanitizeGap(owner string, pipe []string) bool {
	_, seen := sanitizeGapsWarned.LoadOrStore(owner+"\x00"+strings.Join(pipe, "\x00"), struct{}{})
	return !seen
}
