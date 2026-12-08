package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// The config editor's grants (D224): the runs a document's store
// makes, what the store holds of them (its shell commands and pairings, as
// command_authority.go judges a remote write, and the secret hosts an item
// keeps), and from that the grants each change of the list makes that the
// store does not hold (setGrants), and a local plan's grant conflicts: a
// field only the store changed, under a run the edit makes new
// (grantConflicts).

// runFields are the fields of a feed and of a recipe that decide the runs it
// makes (D114, D200, D202): what runs, with which secret scopes, on which
// URL. A recipe's run fetches nothing; a feed's runs on its URL.
var runFields = map[string][]string{
	"feed":   {"url", "ingest", "pipe", "recipe", "secrets"},
	"recipe": {"ingest", "pipe", "secrets"},
}

// changesRun is whether c, a change of a feed or a recipe, changes a run its
// item makes: an addition, or a change of one of runFields.
func changesRun(c *configChange) bool {
	fields, ok := runFields[c.Kind]
	return ok && (c.Op == '+' || c.Op == '~' && slices.ContainsFunc(c.Fields, func(f fieldChange) bool {
		return slices.Contains(fields, f.Name)
	}))
}

// configGrant is a grant a change makes that the store does not hold
// (D224): the shell command Cmd handed the secret scope Scope, on
// Host, the scheme and host of the URL of a feed that runs it as the list
// shows them (hostText), or "" for a recipe's own run, which fetches nothing
// (a pairing no feed of the edit runs on a host yet).
type configGrant struct{ Cmd, Scope, Host string }

// docRun is one run a document's store makes (storeRuns's), with the item
// whose run it is: a recipe's own (kind "recipe", key its name) or a feed's on
// its URL (kind "feed", key its change key, entryKey), and the recipes it
// resolves through: its own, or a feed's as recipeFor resolves its name, then
// default, which every axis it leaves empty falls back to.
type docRun struct {
	kind, key string
	recipes   []string
	runUse
}

// docRuns is every run doc's store makes, in storeRuns's order: each
// recipe's own, by name, then each feed's, in the document's order. Each run
// is resolved from its axes as the writers keep them (runAxes), so a
// document judged before validation, which normalizes them, makes the runs
// it will store.
func docRuns(doc *configDoc) []docRun {
	through := func(name string) []string {
		if _, ok := doc.Recipes[name]; ok && name != defaultRecipeName {
			return []string{name, defaultRecipeName}
		}
		return []string{defaultRecipeName}
	}
	recipes := make(map[string]Recipe, len(doc.Recipes))
	for name, r := range doc.Recipes {
		recipes[name] = runAxes(r)
	}
	runs := make([]docRun, 0, len(doc.Recipes)+len(doc.Feeds))
	for _, name := range slices.Sorted(maps.Keys(recipes)) {
		runs = append(runs, docRun{kind: "recipe", key: name, recipes: through(name),
			runUse: runUse{run: effectiveRecipe(recipes, name, Recipe{})}})
	}
	for i, f := range doc.Feeds {
		own := runAxes(Recipe{Ingest: f.Ingest, Pipe: f.Pipe, Secrets: f.Secrets})
		runs = append(runs, docRun{kind: "feed", key: entryKey(f.ID, i), recipes: through(f.Recipe),
			runUse: runUse{run: effectiveRecipe(recipes, f.Recipe, own), url: f.URL, fetches: true}})
	}
	return runs
}

// runAxes is r's ingest, pipe and secret scopes as normalizeRecipe and
// normalizeFeed keep them: the ingest trimmed, each step and scope trimmed
// and the blank ones dropped. A blank step left in would replace the
// recipe's pipe and hide its commands (resolvePipe), and a blank ingest the
// recipe's ingest (ingest.Select).
func runAxes(r Recipe) Recipe {
	return Recipe{Ingest: strings.TrimSpace(r.Ingest), Pipe: filterPipe(r.Pipe), Secrets: filterPipe(r.Secrets)}
}

// runCommands is the shell commands run runs: its ingest when it is one, then
// each pipe step that is one (pairings' commands, D114).
func runCommands(run Recipe) []string {
	var cmds []string
	if ingestCommand(run.Ingest) {
		cmds = append(cmds, run.Ingest)
	}
	for _, s := range run.Pipe {
		if pipeCommand(s) {
			cmds = append(cmds, s)
		}
	}
	return cmds
}

// heldRuns is what a store's runs hold, as the remote checks read it: its
// shell commands (commandsIn's), its pairings (D200) and its secret hosts
// (D202, grantRefusal's).
type heldRuns struct {
	cmds  map[string]bool
	pairs map[pairing]bool
	hosts map[secretHost]bool
}

// heldBy is what store holds in the runs an edit to end leaves
// (D224). Its shell commands and pairings come from every run of
// store's but a feed's that end deletes, a recipe's own that end removes and
// one that resolves through such a recipe, as checkAuthority judges a remote
// write against the store without what the edit removes (default is never
// removed: validateEndState refuses it). A secret host is held only by an
// item whose run gives it in both store and end: a feed the edit moves off a
// host holds nothing there, so another feed moved onto it, by the operator
// or meanwhile by another writer, gets the grant as new. The apply's step 3
// starts from the store as step 2's deletions left it and judges both of its
// lists against the same end, so they find what the plan found.
func heldBy(store, end *configDoc) heldRuns {
	keep := map[string]bool{"recipe\x00" + defaultRecipeName: true}
	for i, f := range end.Feeds {
		keep["feed\x00"+entryKey(f.ID, i)] = true
	}
	for name := range end.Recipes {
		keep["recipe\x00"+name] = true
	}
	type itemHost struct {
		item string // kind and key
		secretHost
	}
	stays := map[itemHost]bool{} // each secret host a run of end gives, by its item
	for _, r := range docRuns(end) {
		if r.fetches {
			for _, p := range pairings(r.run) {
				stays[itemHost{r.kind + "\x00" + r.key, secretHost{p, hostOf(r.url)}}] = true
			}
		}
	}
	h := heldRuns{cmds: map[string]bool{}, pairs: map[pairing]bool{}, hosts: map[secretHost]bool{}}
	for _, r := range docRuns(store) {
		if !keep[r.kind+"\x00"+r.key] || slices.ContainsFunc(r.recipes, func(name string) bool { return !keep["recipe\x00"+name] }) {
			continue
		}
		for _, c := range runCommands(r.run) {
			h.cmds[c] = true
		}
		for _, p := range pairings(r.run) {
			h.pairs[p] = true
			if sh := (secretHost{p, hostOf(r.url)}); r.fetches && stays[itemHost{r.kind + "\x00" + r.key, sh}] {
				h.hosts[sh] = true
			}
		}
	}
	return h
}

// newIn is what r makes that h does not hold: each grant, a pairing on the
// host of a feed's run or a recipe's own pairing, and each shell command, in
// the run's order.
func (h heldRuns) newIn(r docRun) (grants []configGrant, cmds []string) {
	var host urlHost
	if r.fetches {
		host = hostOf(r.url)
	}
	for _, p := range pairings(r.run) {
		if r.fetches && !h.hosts[secretHost{p, host}] {
			grants = append(grants, configGrant{p.cmd, p.scope, hostText(host)})
		} else if !r.fetches && !h.pairs[p] {
			grants = append(grants, configGrant{Cmd: p.cmd, Scope: p.scope})
		}
	}
	for _, c := range runCommands(r.run) {
		if !h.cmds[c] {
			cmds = append(cmds, c)
		}
	}
	return grants, cmds
}

// hostText is a secret host as the list shows it: the scheme and host as a
// URL's start, the host alone with no scheme, or a whole URL quoted
// (hostOf).
func hostText(h urlHost) string {
	switch {
	case h.whole:
		return strconv.Quote(h.name)
	case h.scheme == "":
		return displayText(h.name, false)
	}
	return displayText(h.scheme+"://"+h.name, false)
}

// grantText is a grant as the list words it: what the shell command is
// given, and where.
func grantText(g configGrant) string {
	s := fmt.Sprintf("gives %q secret scope %q", g.Cmd, g.Scope)
	if g.Host != "" {
		s += " on " + g.Host
	}
	return s
}

// setGrants names on each change of cs, the list from the document from to
// the document to, the grants to makes that from's store does not hold in
// the runs the edit leaves (heldBy, D224), so the operator
// confirms each command, scope and host a secret goes to. A run of to that
// holds one is named on each change of cs that changes it (changesRun): its
// own item's, and its recipes'. A recipe's own pairing is left out of a
// change that names it on a host already. It depends on the two documents
// alone, as setEffects does.
func setGrants(cs []configChange, from, to *configDoc) {
	at := map[string]int{} // a changed run's item, kind and key → its change in cs
	for i := range cs {
		c := &cs[i]
		c.Grants = nil
		if changesRun(c) {
			at[c.Kind+"\x00"+c.Key] = i
		}
	}
	if len(at) == 0 {
		return
	}
	held := heldBy(from, to)
	for _, r := range docRuns(to) {
		grants, _ := held.newIn(r)
		if len(grants) == 0 {
			continue
		}
		items := []string{r.kind + "\x00" + r.key}
		for _, name := range r.recipes {
			items = append(items, "recipe\x00"+name)
		}
		for _, item := range items {
			if i, ok := at[item]; ok {
				for _, g := range grants {
					if !slices.Contains(cs[i].Grants, g) {
						cs[i].Grants = append(cs[i].Grants, g)
					}
				}
			}
		}
	}
	for _, i := range at {
		hosted := map[pairing]bool{} // the pairings the change names on a host
		for _, g := range cs[i].Grants {
			if g.Host != "" {
				hosted[pairing{g.Cmd, g.Scope}] = true
			}
		}
		cs[i].Grants = slices.DeleteFunc(cs[i].Grants, func(g configGrant) bool {
			return g.Host == "" && hosted[pairing{g.Cmd, g.Scope}]
		})
	}
}

// grantConflicts is, for a local caller's plan of merged, each field of
// taken (what the merge took from the store alone, mergeDocs's) that a run
// making something store does not hold in the runs the edit leaves (heldBy)
// depends on: one of runFields of the run's own item or of a recipe it
// resolves through, or the whole item, which the store added
// (D224). Each comes as a conflict whose Run names the first thing
// the run makes new: a grant, else a shell command. It returns them with
// merged as the plan keeps it: each conflicting field set back to the
// operator's value (withMine). A value set back changes the runs again (a
// feed back on the recipe it had, which the store changed too), so the rest
// of taken is judged again on the document set back, round by round, until a
// round finds none: each round takes at least one entry of taken, which is
// finite. The rest of taken stays merged, the store's change kept, so an edit
// whose grants the store did not touch plans as before.
func grantConflicts(store, merged *configDoc, taken []configConflict) (configDoc, []configConflict, error) {
	end, left := *merged, taken
	var out []configConflict
	for {
		runs := grantRound(store, &end, left)
		if len(runs) == 0 {
			return end, out, nil
		}
		var cs, rest []configConflict
		for i, c := range left {
			if what, ok := runs[i]; ok {
				c.Run = what
				cs = append(cs, c)
			} else {
				rest = append(rest, c)
			}
		}
		var err error
		if end, err = withMine(&end, cs); err != nil {
			return configDoc{}, nil, err
		}
		out, left = append(out, cs...), rest
	}
}

// grantRound is one round of grantConflicts over end: the index in taken of
// each field a run of end making something new depends on, with the Run of
// its conflict.
func grantRound(store, end *configDoc, taken []configConflict) map[int]string {
	under := map[string][]int{} // an item, kind and key → its fields in taken a run depends on
	for i, c := range taken {
		if fields, ok := runFields[c.Kind]; ok && (c.Field == "" || slices.Contains(fields, c.Field)) {
			under[c.Kind+"\x00"+c.Key] = append(under[c.Kind+"\x00"+c.Key], i)
		}
	}
	if len(under) == 0 {
		return nil
	}
	held := heldBy(store, end)
	runs := map[int]string{} // an index in taken → the Run of its conflict
	for _, r := range docRuns(end) {
		grants, cmds := held.newIn(r)
		var what string
		switch {
		case len(grants) > 0:
			what = grantText(grants[0])
		case len(cmds) > 0:
			what = fmt.Sprintf("runs the new shell command %q", cmds[0])
			if r.fetches {
				what += " on " + hostText(hostOf(r.url))
			}
		default:
			continue
		}
		items := []string{r.kind + "\x00" + r.key}
		for _, name := range r.recipes {
			items = append(items, "recipe\x00"+name)
		}
		for _, item := range items {
			for _, i := range under[item] {
				if _, ok := runs[i]; !ok {
					runs[i] = what
				}
			}
		}
	}
	return runs
}

// runNote is what a grant conflict adds to its words, the run the edit would
// make with the store's change (configConflict.Run): after a field's two
// values, or after the words of an entry only the store added (Field ""),
// which the operator never had; "" for another conflict.
func runNote(c configConflict) string {
	switch {
	case c.Run == "":
		return ""
	case c.Field == "":
		return ", and with it this edit " + c.Run
	}
	return " (with the store's, this edit " + c.Run + ")"
}
