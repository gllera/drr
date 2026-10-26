package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"drr/mod"
)

// One #strip per effective pipe (D174). mod.Compile refuses a second at
// every fetch; these checks refuse it when a pipe is WRITTEN, so a feed pipe
// that expands #default over a recipe holding a #strip is never stored just to
// fail each cycle (the failure validatePipe exists to prevent). Compile's
// refusal stays the last line.

const stripStep = "#strip"

var errOneStrip = errors.New("a pipe holds at most one #strip")

func stripCount(pipe []string) int {
	n := 0
	for _, s := range pipe {
		if mod.StepName(s) == stripStep {
			n++
		}
	}
	return n
}

// stripOnePerFeed checks a feed's effective pipe (its own over its recipe's,
// #default expanded as a fetch does). recipes holds the recipe it names.
func stripOnePerFeed(ch *Feed, recipes map[string]Recipe) error {
	if stripCount(ch.effective(recipes).Pipe) <= 1 {
		return nil
	}
	if stripCount(ch.Pipe) > 0 {
		return fmt.Errorf("%w (recipe %q already has one)", errOneStrip, inheritedRecipeName(recipes, ch.Recipe))
	}
	return errOneStrip
}

// inheritedRecipeName names the recipe a #default in a feed's pipe expands
// to: the feed's recipe when it has a pipe of its own, else default.
func inheritedRecipeName(recipes map[string]Recipe, name string) string {
	if r, ok := recipes[name]; ok && name != "" && len(r.Pipe) > 0 {
		return name
	}
	return defaultRecipeName
}

// stripOnePerRecipe checks recipe name, already merged into recipes, against
// the pipe it expands to and against every feed that runs it, except those
// whose URL is in skip (an import replaces them and judged them itself).
func stripOnePerRecipe(name string, recipes map[string]Recipe, feeds map[int]*Feed, skip map[string]bool) error {
	r := recipes[name]
	if name != defaultRecipeName && stripCount(resolvePipe(recipes[defaultRecipeName].Pipe, r.Pipe)) > 1 {
		return fmt.Errorf("%w (recipe %q already has one)", errOneStrip, defaultRecipeName)
	}
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		f := feeds[id]
		if skip[f.URL] || (f.Recipe != name && name != defaultRecipeName) {
			continue
		}
		if stripCount(f.Pipe) > 0 && stripCount(f.effective(recipes).Pipe) > 1 {
			return fmt.Errorf("%w (feed %d %q already has one)", errOneStrip, id, f.Title)
		}
	}
	return nil
}
