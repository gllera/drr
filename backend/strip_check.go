package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"drr/mod"
)

// One #strip and one #readability per effective pipe (D174, D172).
// mod.Compile refuses a second #strip at every fetch; these checks refuse a
// second of either when a pipe is WRITTEN, so a feed pipe that expands
// #default over a recipe holding one is never stored just to fail each cycle
// (the failure validatePipe exists to prevent). A second #readability re-reads
// the page and, when that fails, flags a good article as the feed's text, but
// Compile accepts it: pipes already stored keep fetching.

const (
	stripStep       = "#strip"
	readabilityStep = "#readability"
)

// oncePerPipe are the steps a pipe may hold once, in the order they are checked.
var oncePerPipe = []string{stripStep, readabilityStep}

var errOneStrip = errors.New("a pipe holds at most one #strip")

// errTwice is errOneStrip for step: "a pipe holds at most one <step>".
func errTwice(step string) error {
	if step == stripStep {
		return errOneStrip
	}
	return fmt.Errorf("a pipe holds at most one %s", step)
}

func stepCount(pipe []string, step string) int {
	n := 0
	for _, s := range pipe {
		if mod.StepName(s) == step {
			n++
		}
	}
	return n
}

func stripCount(pipe []string) int { return stepCount(pipe, stripStep) }

// stripOnePerFeed checks a feed's effective pipe (its own over its recipe's,
// #default expanded as a fetch does). recipes holds the recipe it names.
func stripOnePerFeed(ch *Feed, recipes map[string]Recipe) error {
	for _, step := range oncePerPipe {
		if stepCount(ch.effective(recipes).Pipe, step) <= 1 {
			continue
		}
		if stepCount(ch.Pipe, step) > 1 {
			return fmt.Errorf("%w (the feed's own pipe holds two)", errTwice(step))
		}
		if stepCount(ch.Pipe, step) > 0 {
			return fmt.Errorf("%w (recipe %q already has one)", errTwice(step), inheritedRecipeName(recipes, ch.Recipe))
		}
		return errTwice(step)
	}
	return nil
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
	for _, step := range oncePerPipe {
		if name != defaultRecipeName && stepCount(resolvePipe(def, recipes[name].Pipe), step) > 1 {
			return fmt.Errorf("%w (recipe %q already has one)", errTwice(step), defaultRecipeName)
		}
		if name == defaultRecipeName {
			for _, rn := range slices.Sorted(maps.Keys(recipes)) {
				if rn != defaultRecipeName && stepCount(resolvePipe(def, recipes[rn].Pipe), step) > 1 {
					return fmt.Errorf("%w (recipe %q already has one)", errTwice(step), rn)
				}
			}
		}
		for _, id := range slices.Sorted(maps.Keys(feeds)) {
			f := feeds[id]
			if skip[f.URL] || (f.Recipe != name && name != defaultRecipeName) {
				continue
			}
			if stepCount(f.Pipe, step) > 0 && stepCount(f.effective(recipes).Pipe, step) > 1 {
				return fmt.Errorf("%w (feed %d %q already has one)", errTwice(step), id, f.Title)
			}
		}
	}
	return nil
}
