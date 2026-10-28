package main

import (
	"fmt"
	"maps"
	"slices"

	"drr/mod"
)

// One #strip per effective pipe (D174). mod.Compile refuses a second #strip at
// every fetch (mod.ErrOneStrip); these checks refuse it when a pipe is
// WRITTEN, so a feed pipe that expands #default over a recipe holding one is
// never stored just to fail each cycle (the failure validatePipe exists to
// prevent). A pipe may hold any number of #readability steps (D178).

// stripOnePerFeed checks a feed's effective pipe (its own over its recipe's,
// #default expanded as a fetch does). recipes holds the recipe it names.
func stripOnePerFeed(ch *Feed, recipes map[string]Recipe) error {
	if mod.StripCount(ch.effective(recipes).Pipe) <= 1 {
		return nil
	}
	if mod.StripCount(ch.Pipe) > 1 {
		return fmt.Errorf("%w (the feed's own pipe holds two)", mod.ErrOneStrip)
	}
	if mod.StripCount(ch.Pipe) > 0 {
		return fmt.Errorf("%w (recipe %q already has one)", mod.ErrOneStrip, inheritedRecipeName(recipes, ch.Recipe))
	}
	return mod.ErrOneStrip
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
// whose URL is in skip (an import replaces them and judged them itself). A
// write of default moves every recipe's pipe that expands #default, so then
// each other recipe's resolved pipe is checked too, and every feed (a feed's
// own pipe may expand #default over any recipe).
func stripOnePerRecipe(name string, recipes map[string]Recipe, feeds map[int]*Feed, skip map[string]bool) error {
	def := recipes[defaultRecipeName].Pipe
	if name != defaultRecipeName && mod.StripCount(resolvePipe(def, recipes[name].Pipe)) > 1 {
		return fmt.Errorf("%w (recipe %q already has one)", mod.ErrOneStrip, defaultRecipeName)
	}
	if name == defaultRecipeName {
		for _, rn := range slices.Sorted(maps.Keys(recipes)) {
			if rn != defaultRecipeName && mod.StripCount(resolvePipe(def, recipes[rn].Pipe)) > 1 {
				return fmt.Errorf("%w (recipe %q already has one)", mod.ErrOneStrip, rn)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		f := feeds[id]
		if skip[f.URL] || (f.Recipe != name && name != defaultRecipeName) {
			continue
		}
		if mod.StripCount(f.Pipe) > 0 && mod.StripCount(f.effective(recipes).Pipe) > 1 {
			return fmt.Errorf("%w (feed %d %q already has one)", mod.ErrOneStrip, id, f.Title)
		}
	}
	return nil
}
