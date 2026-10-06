package main

import "drr/engine"

// defaultRootPipe returns a fresh copy of the pipeline seeded into the
// reserved `default` recipe when the store holds none. Returning a fresh
// slice each call keeps callers from mutating shared state.
func defaultRootPipe() []string {
	return []string{"#sanitize", "#minify"}
}

// defaultRecipeName is the reserved recipe every feed falls back to and the
// new home for what the old root pipe/ingest expressed. It always exists
// (every store session seeds it in memory when the store holds none); its
// pipe must not contain the #default composition token (enforced by the CLI:
// `recipe set default` rejects `#default`).
const defaultRecipeName = "default"

// Recipe is a named {ingest, pipe, secrets} bundle referenced by feeds
// (Feed.Recipe): engine.Recipe, aliased permanently. An empty field means
// "inherit the default recipe's value for that axis": each axis falls back
// independently (see recipeFor + Feed.Fetch).
type Recipe = engine.Recipe

// recipeFor resolves a recipe name against the map. An empty or unknown name
// returns the default recipe — lenient, so a dangling reference (a hand-edited
// drr.db) never crashes a fetch; the CLI prevents creating dangling refs. A
// plain map (not *DB) so the fetch path can resolve from fetchRun without
// threading the whole DB through Feed.Fetch.
func recipeFor(recipes map[string]Recipe, name string) Recipe {
	if name != "" {
		if r, ok := recipes[name]; ok {
			return r
		}
	}
	return recipes[defaultRecipeName]
}
