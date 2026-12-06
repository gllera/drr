package main

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"drr/mod"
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

// sanitizeGap judges one stored pipe, as written, and returns why it leaves
// the boundary open, or "" when it keeps it. Three ways: no #sanitize at all,
// an external step after the last one (an external step's stdout replaces the
// item, content included, and drr cannot tell one that only reads it), or a
// built-in whose output is remote markup after it (mod.RemoteMarkup:
// #readability's page, #ai's card). The other built-ins after #sanitize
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
		if name := mod.StepName(s); name == sanitizeStep || name == pipeDefault {
			last = i
		}
	}
	if last < 0 {
		return "no #sanitize step: the feed's markup is stored as fetched"
	}
	after := mod.StepName(steps[last])
	for _, s := range steps[last+1:] {
		switch name := mod.StepName(s); {
		case !strings.HasPrefix(name, "#"):
			return fmt.Sprintf("external step %q runs after %s, so what it writes is stored unsanitized", s, after)
		case name == "#ai":
			// D218 B7: #ai fetches no page; what it writes is the card.
			return fmt.Sprintf("%s runs after %s, so what it writes is stored unsanitized", name, after)
		case mod.RemoteMarkup(name):
			return fmt.Sprintf("%s runs after %s, so the page it fetches is stored unsanitized", name, after)
		}
	}
	return ""
}

// warnRecipeSanitizeGap is the recipe axis's write-time warning: storeRecipe,
// the tail of every recipe writer, calls it with the pipe it is about to
// store, after the command check, just before PutRecipe.
func warnRecipeSanitizeGap(name string, pipe []string) {
	if gap := sanitizeGap(pipe, name == defaultRecipeName); gap != "" {
		slog.Warn(sanitizeGapMsg, "recipe", name, "pipe", pipe, "reason", gap)
	}
}

// warnFeedSanitizeGap is the feed axis's: storeFeed, the tail of every feed
// writer, calls it with the feed it is about to store, after the command
// check, just before AddFeed or SaveFeed. A feed being added has no id yet, so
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
