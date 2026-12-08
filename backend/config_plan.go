package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"drr/engine"
	"drr/internal/jsonx"
)

// The config editor's plan (D204; the config editor design's "The
// change list", "Merge" and "Apply"). planConfigEdit merges an edit against
// the store as one read session finds it, judges the end state, lists the
// changes in apply order and names each removal's cost and each change's side
// effects; changesFingerprint is the list's identity, which the apply checks
// before it writes. renderPlan writes the list for the terminal, and
// mergedYAML the text an edit with conflicts is resumed on. decodeEditDoc
// reads the operator's YAML strictly, and lineOfError points an error found
// in the merged document at the operator's line.

// configEditHeader is the head comment of the document the editor opens
// (the design's "The document"); docToYAML writes each line after "# ".
var configEditHeader = []string{
	"drr configuration. Save and close the editor to see the changes before anything is applied.",
	"Removing an entry deletes it (a feed with its articles). An entry without an id is new.",
	"Comments are not kept: this file is rebuilt from the store each time it is opened.",
}

// configPlan is an edit planned against the store.
type configPlan struct {
	Store       configDoc        // the store as this plan read it: the next base
	Merged      configDoc        // what the store becomes; once valid, as the writers store it (validateEndState)
	Changes     []configChange   // none while Conflicts holds one
	Conflicts   []configConflict // fields, or whole items, mine and the store changed differently; a local plan's grant conflicts (grantConflicts)
	Fingerprint string           // changesFingerprint(Changes)
}

// planConfigEdit plans the edit mine makes of base, the document as opened,
// against the store as one read session finds it: the store's document (with
// ids), the merge, and with no conflict the end state's validation, the
// change list, its costs and its side effects. With conflicts the plan has no
// changes and nothing is validated: the operator resolves them first. A
// valid end state is listed as the store's writers will store it
// (D204): validateEndState leaves Merged normalized (a profile
// trimmed, a feed's or recipe's pipe without blank steps, a holder's
// sources in the store's order), so a change is shown as it will be kept,
// and the same text planned again once applied lists nothing. An end state
// that fails validation is the error (configErrors, whose pointers are into
// Merged, then as merged), returned with the plan so the caller can point
// each error at the operator's text (lineOfError); so is an id mine lists
// twice, which the merge refuses, with Merged mine itself. Any other error
// comes alone.
//
// A local caller's plan has one more kind of conflict (D224): a
// field the store alone changed since base, under a run the edit makes new,
// judged again after each such field is set back to the operator's value
// until a round finds none (grantConflicts). The merge would take the
// store's value and compose it with the operator's grant into a run nobody
// confirmed. Over HTTP the end state's check refuses every new run
// (checkAuthority); the CLI's admits them, so the operator decides instead.
// They are judged beside the merge's own conflicts and before validation: a
// plan with conflicts or errors is edited again on Merged against the store
// (cmd_store_edit.go's rebase, after a conflict or a re-plan after the
// deletions), and with the store as the base no later plan sees the store's
// change as one.
func planConfigEdit(ctx context.Context, base, mine *configDoc) (*configPlan, error) {
	var p *configPlan
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		store, reads, err := readConfigDoc(ctx, db, true)
		if err != nil {
			return err
		}
		merged, conflicts, taken, err := mergeDocs(base, mine, &store)
		if errors.As(err, new(configErrors)) {
			// An id mine lists twice: the pointers are into mine.
			p = &configPlan{Store: store, Merged: *mine}
			return err
		}
		if err != nil {
			return err
		}
		p = &configPlan{Store: store, Merged: merged, Conflicts: conflicts}
		if !isRemoteCaller(ctx) {
			var cs []configConflict
			if p.Merged, cs, err = grantConflicts(&p.Store, &p.Merged, taken); err != nil {
				return err
			}
			p.Conflicts = append(p.Conflicts, cs...)
		}
		if len(p.Conflicts) > 0 {
			return nil
		}
		if p.Changes, err = validateEndState(ctx, reads, &p.Store, &p.Merged); err != nil {
			return err
		}
		return annotateChanges(reads, &p.Store, &p.Merged, p.Changes)
	})
	var ces configErrors
	if err != nil && (p == nil || !errors.As(err, &ces)) {
		return nil, err
	}
	p.Fingerprint = changesFingerprint(p.Changes)
	return p, err
}

// annotateChanges fills each change of cs, the list diffDocs made from the
// document from, the store's as a session read it (reads, readConfigDoc's),
// to the document to, with what the plan shows beside it: its side effects,
// the grants it makes that the store does not hold and, for a removal, its
// cost. The plan annotates its list with it, and the apply annotates the
// list it computes again before comparing the two fingerprints, so the two
// lists are made alike. A store that lacks a removed feed or branch is an
// error.
func annotateChanges(reads *storeReads, from, to *configDoc, cs []configChange) error {
	setEffects(cs, from, to)
	setGrants(cs, from, to)
	return setCosts(reads, cs)
}

// setEffects names each change of cs, the list from the document from to the
// document to, with its side effects (the design's "The change list"), as
// the list shows them on its line:
//   - "resort" for a change that moves the tree's version (ctv) or the
//     relevance profile, so the sorter sorts and scores its window again,
//     paid (D136, D137, D189). It says exactly what the engine does
//     (D204), and never a paid re-sort that does
//     not happen: a branch added or removed; a branch whose own name (its
//     path's last name: a sub-branch whose path changes only with its
//     parent's rename keeps its own), description, closed flag or tier
//     changes (UpdateCategory); a holder of sources, a branch or the tree,
//     whose set of tags and feeds changes (setSources), a feed counted by
//     its id, so a claimed feed's URL written anew in both places moves
//     nothing, nor does a deleted feed's claim, which goes with its row
//     (D137). A holder the list leaves whose set changes all the same (a
//     feed removed and its URL given to another, which the holder then
//     claims) is set again in step 3, and the note goes on the change of
//     each feed it claims anew. And the profile, only when it is set or
//     changed to a non-empty text (both trimmed as SetProfile trims
//     them): clearing it leaves the scored tiers as they are and costs
//     nothing (D189);
//   - "watch-restart" for a watch rule whose spec changes, which drops its
//     hits and matches from now on;
//   - "seen-kept" for a feed whose URL changes, which keeps its seen history
//     (D92).
//
// It depends on the two documents alone, so a list diffDocs computes again
// later names the same effects.
func setEffects(cs []configChange, from, to *configDoc) {
	was, now := sourceSets(from, to)
	names := func(doc *configDoc) map[string]string {
		out := make(map[string]string, len(doc.Categories))
		for i, b := range doc.Categories {
			_, name, _ := splitParent(b.Path)
			out[entryKey(b.ID, i)] = name
		}
		return out
	}
	wasName, nowName := names(from), names(to)
	resort := func(c *configChange) {
		if !slices.Contains(c.Effects, "resort") {
			c.Effects = append(c.Effects, "resort")
		}
	}
	listed := map[string]bool{} // the holders cs changes
	for i := range cs {
		c := &cs[i]
		c.Effects = nil
		switch {
		case c.Kind == "relevance_profile":
			// SetProfile re-scores only for a profile that is set and new;
			// clearing one moves gen alone and leaves the tiers as they are.
			if profileResorts(from.RelevanceProfile, to.RelevanceProfile) {
				c.Effects = []string{"resort"}
			}
		case c.Kind == "category":
			listed[c.Key] = true // a new branch's claims re-sort with its addition
			if c.Op != '~' || branchMetaChanges(c, wasName[c.Key], nowName[c.Key]) || !slices.Equal(was[c.Key], now[c.Key]) {
				c.Effects = []string{"resort"}
			}
		case c.Kind == "category_sources":
			listed[treeHolder] = true
			if !slices.Equal(was[treeHolder], now[treeHolder]) {
				c.Effects = []string{"resort"}
			}
		case c.Kind == "watch" && c.Op == '~' && changesField(c, "spec"):
			c.Effects = []string{"watch-restart"}
		case c.Kind == "feed" && c.Op == '~' && changesField(c, "url"):
			c.Effects = []string{"seen-kept"}
		}
	}
	for h, keys := range now {
		if listed[h] || slices.Equal(was[h], keys) {
			continue
		}
		for _, k := range keys {
			f, ok := strings.CutPrefix(k, "f:")
			if !ok || slices.Contains(was[h], k) {
				continue
			}
			for i := range cs {
				if c := &cs[i]; c.Kind == "feed" && c.Op != '-' && c.Key == f {
					resort(c)
				}
			}
		}
	}
}

// profileResorts is whether setting the relevance profile from was to now
// makes the engine re-score the window: the new text, trimmed as SetProfile
// trims it, is not empty and differs from the old one, trimmed (D189).
func profileResorts(was, now *string) bool {
	return strings.TrimSpace(orZero(now)) != "" && strings.TrimSpace(orZero(now)) != strings.TrimSpace(orZero(was))
}

// treeHolder is the tree's key among sourceSets' holders; a branch's is its
// change key.
const treeHolder = "tree"

// sourceSets is each holder's set of sources in the document from, as the
// store holds it once the feeds to removes are gone (their claims go with
// their rows), and in the document to: "t:<tag>" and "f:<feed key>", sorted,
// by holder. A feed's key is its id, or new:<i> for to's i-th feed, a new
// one, as diffDocs keys it; a URL that names no feed of its document holds
// nothing.
func sourceSets(from, to *configDoc) (was, now map[string][]string) {
	kept := map[string]bool{}
	for i, f := range to.Feeds {
		kept[entryKey(f.ID, i)] = true
	}
	keysOf := func(doc *configDoc, keep func(string) bool) func(tags, feeds []string) []string {
		byURL := map[string]string{}
		for i, f := range doc.Feeds {
			if k := entryKey(f.ID, i); keep(k) {
				byURL[f.URL] = k
			}
		}
		return func(tags, feeds []string) []string {
			out := make([]string, 0, len(tags)+len(feeds))
			for _, t := range tags {
				out = append(out, "t:"+t)
			}
			for _, u := range feeds {
				if k, ok := byURL[u]; ok {
					out = append(out, "f:"+k)
				}
			}
			slices.Sort(out)
			return slices.Compact(out)
		}
	}
	sets := func(doc *configDoc, keys func(tags, feeds []string) []string) map[string][]string {
		out := map[string][]string{}
		for i, b := range doc.Categories {
			out[entryKey(b.ID, i)] = keys(b.Tags, b.Feeds)
		}
		if ts := doc.CategorySources; ts != nil {
			out[treeHolder] = keys(ts.Tags, ts.Feeds)
		} else {
			out[treeHolder] = keys(nil, nil)
		}
		return out
	}
	was = sets(from, keysOf(from, func(k string) bool { return kept[k] }))
	now = sets(to, keysOf(to, func(string) bool { return true }))
	return was, now
}

// branchMetaChanges is whether c, a stored branch's change, changes what
// UpdateCategory compares: its own name (was and now, its path's last name
// before and after: a path whose last name stays changes only with a
// parent's rename), description, closed flag or tier.
func branchMetaChanges(c *configChange, was, now string) bool {
	return was != now || slices.ContainsFunc(c.Fields, func(f fieldChange) bool {
		return f.Name == "description" || f.Name == "closed" || f.Name == "tier"
	})
}

func changesField(c *configChange, name string) bool {
	return slices.ContainsFunc(c.Fields, func(f fieldChange) bool { return f.Name == name })
}

// setCosts fills each removal's cost from reads, the store as the session
// read it: a feed's stored and ★ Saved articles; a branch's sub-branches, its
// whole subtree, which its removal takes (diffDocs lists only the root-most
// removed branch), and its Total, the articles filed in it, its subtree's
// rolled up (D136).
func setCosts(reads *storeReads, cs []configChange) error {
	for i := range cs {
		c := &cs[i]
		if c.Op != '-' {
			continue
		}
		switch c.Kind {
		case "feed":
			id, err := strconv.Atoi(c.Key)
			if err != nil {
				return fmt.Errorf("config plan: feed key %q: %w", c.Key, err)
			}
			f := reads.feeds[id]
			if f == nil {
				return fmt.Errorf("config plan: feed %d is not in the store the plan read", id)
			}
			c.Cost = &deleteCost{Articles: int64(f.Total), Saved: int64(f.Saved)}
		case "category":
			id, err := strconv.ParseInt(c.Key, 10, 64)
			if err != nil {
				return fmt.Errorf("config plan: branch key %q: %w", c.Key, err)
			}
			if c.Cost = branchCost(reads.tree, id); c.Cost == nil {
				return fmt.Errorf("config plan: branch %d is not in the store the plan read", id)
			}
		}
	}
	return nil
}

// branchCost is what removing branch id of tree loses, nil when tree lacks it.
func branchCost(tree []engine.Category, id int64) *deleteCost {
	var cost *deleteCost
	kids := map[int64][]int64{}
	for _, b := range tree {
		kids[b.Parent] = append(kids[b.Parent], b.ID)
		if b.ID == id {
			cost = &deleteCost{Filed: b.Total}
		}
	}
	if cost == nil {
		return nil
	}
	var under func(int64) int64
	under = func(p int64) (n int64) {
		for _, k := range kids[p] {
			n += 1 + under(k)
		}
		return n
	}
	cost.Branches = under(id)
	return cost
}

// changesFingerprint is a change list's identity (D204; the
// design's "Apply"): the hex SHA-256 of its canonical JSON with two counts
// left out, which move on their own while the operator reads the list: a
// removed feed's articles, which every fetch cycle adds to, and a removed
// branch's filed articles, which every sort round moves and which stay
// anyway. Anything else that differs, a removed feed's ★ Saved count or a
// removed branch's sub-branches included, makes another list, which the
// operator confirms again. An empty list is one list, nil or not, and cs is
// left as it is.
func changesFingerprint(cs []configChange) string {
	cs = slices.Clone(cs)
	if len(cs) == 0 {
		cs = nil
	}
	for i := range cs {
		c := &cs[i]
		if c.Op != '-' || c.Cost == nil {
			continue
		}
		cost := *c.Cost
		switch c.Kind {
		case "feed":
			cost.Articles = 0
		case "category":
			cost.Filed = 0
		}
		c.Cost = &cost
	}
	// Strings, integers and lists of them: the encoding cannot fail.
	b, _ := jsonx.Marshal(cs)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// blockFields are the fields whose text the list shows as a line diff.
var blockFields = map[string]bool{"spec": true, "relevance_profile": true, "description": true}

// renderPlan writes the change list for the terminal (the design's "The
// change list"): a header, then one line per change, in apply order, with its
// fields' values before → after (a line diff under the line for a long
// text), a removal's cost and the side effects it causes, then one line per
// conflict. Nothing is summarized away.
func renderPlan(w io.Writer, p *configPlan) {
	var b strings.Builder
	var counts []string
	if len(p.Changes) > 0 {
		counts = append(counts, counted(int64(len(p.Changes)), "change", "changes"))
	}
	if len(p.Conflicts) > 0 {
		counts = append(counts, counted(int64(len(p.Conflicts)), "conflict", "conflicts"))
	}
	if len(counts) == 0 {
		counts = []string{"no changes"}
	}
	b.WriteString("drr store edit: " + strings.Join(counts, ", ") + "\n")
	if len(p.Changes)+len(p.Conflicts) > 0 {
		b.WriteByte('\n')
	}
	for i := range p.Changes {
		writeChange(&b, &p.Changes[i])
	}
	for _, c := range p.Conflicts {
		writeConflict(&b, c)
	}
	fmt.Fprint(w, b.String())
}

// listedChange is a change as the list words it, the one wording of the
// terminal's list (writeChange) and the dialog's (changeView), so the two
// say the same (D204).
type listedChange struct {
	Subject string   // the item (changeSubject); "" for a kind whose one field is the item (shapeValue): its fields lead the line
	Fields  []string // each field's values (fieldValues), an addition's naming field left to the subject, then each long text's name
	Cost    string   // a removal's cost (costText), "" for none
	Effects []string // the side effects (effectText), then each grant the store does not hold (grantText)
}

// listChange is c as the list words it, and the line diff (textChange) of
// each of c.Fields that the list shows as one, by index ("" for any other).
func listChange(c *configChange) (listedChange, []string) {
	k := kindNamed(c.Kind)
	var t listedChange
	var texts []string
	diffs := make([]string, len(c.Fields))
	for i, f := range c.Fields {
		switch {
		case c.Op == '+' && f.Name == k.label: // the subject names it
		case blockFields[f.Name]:
			texts = append(texts, f.Name+":")
			diffs[i] = textChange(k, f)
		default:
			t.Fields = append(t.Fields, f.Name+": "+fieldValues(k, f, c.Op))
		}
	}
	t.Fields = append(t.Fields, texts...)
	if k.shape != shapeValue {
		t.Subject = changeSubject(c.Kind, c.Key, c.Label)
	}
	if c.Cost != nil {
		t.Cost = costText(c)
	}
	for _, e := range c.Effects {
		t.Effects = append(t.Effects, effectText(e))
	}
	for _, g := range c.Grants {
		t.Effects = append(t.Effects, grantText(g))
	}
	return t, diffs
}

// writeChange writes one change: its line (the subject, the fields' values,
// the name of each long text it changes, the cost, then the side effects),
// and under it each long text's line diff, indented six spaces.
func writeChange(b *strings.Builder, c *configChange) {
	t, diffs := listChange(c)
	parts := t.Fields
	head := string(c.Op)
	if t.Subject == "" { // the one field is the item
		head += " " + strings.Join(parts, "  ")
		parts = nil
	} else {
		head += " " + t.Subject
	}
	if t.Cost != "" {
		parts = append(parts, t.Cost)
	}
	line := "  " + strings.Join(slices.Concat([]string{head}, parts), "  ")
	if len(t.Effects) > 0 {
		line += "   " + strings.Join(t.Effects, "  ")
	}
	b.WriteString(line + "\n")
	for _, d := range diffs {
		for l := range strings.Lines(d) {
			b.WriteString("      " + l)
		}
	}
}

// writeConflict writes one conflict, its line as conflictText words it.
func writeConflict(b *strings.Builder, c configConflict) {
	b.WriteString("  ! " + conflictText(c) + "\n")
}

// conflictText is a conflict as the list words it after its "!", in the
// terminal's list and the dialog's: the field's two values, or for a whole
// item (removed on one side and changed on the other, or added on both)
// that the two differ, then, for a grant conflict, the run the edit would
// make with the store's value (runNote, D224). A grant conflict
// on a whole item is one only the store added.
func conflictText(c configConflict) string {
	k := kindNamed(c.Kind)
	subject := changeSubject(c.Kind, c.Key, c.Label)
	end := runNote(c) + ": edit to resolve"
	switch {
	case c.Field == "" && c.Run != "":
		return subject + ": the store added it" + end
	case c.Field == "":
		return subject + ": yours and the store's differ" + end
	}
	values := "yours " + planValue(k, c.Field, c.Mine) + ", the store now " + planValue(k, c.Field, c.Store)
	if k.shape == shapeValue { // the one field is the item
		return c.Field + ": " + values + end
	}
	return subject + "  " + c.Field + ": " + values + end
}

// kindNamed is the docKinds entry named name.
func kindNamed(name string) docKind {
	if i := slices.IndexFunc(docKinds, func(k docKind) bool { return k.name == name }); i >= 0 {
		return docKinds[i]
	}
	return docKind{name: name}
}

// changeSubject names an item in the list: a feed or a branch by its id and
// its title or path (a new one by the latter alone), another item by its
// name, a single item by its kind.
func changeSubject(kind, key, label string) string {
	switch {
	case kindNamed(kind).shape == shapeList && strings.HasPrefix(key, "new:"):
		return kind + " " + strconv.Quote(label)
	case kindNamed(kind).shape == shapeList:
		return kind + " " + key + " " + strconv.Quote(label)
	case key == "":
		return kind
	}
	return kind + " " + displayText(key, false)
}

// fieldValues is a field's values in a change: after alone for an addition,
// else before → after.
func fieldValues(k docKind, f fieldChange, op byte) string {
	if op == '+' {
		return planValue(k, f.Name, f.After)
	}
	return planValue(k, f.Name, f.Before) + " → " + planValue(k, f.Name, f.After)
}

// planValue is a field's value, compact JSON or "" when absent, as the list
// shows it: a text as it is, a list of texts joined by commas, anything else
// as JSON. An absent value is the kind's default where it has one (closed:
// false), else (none).
func planValue(k docKind, name, v string) string {
	if v == "" {
		d, ok := k.defaults[name]
		if !ok {
			return "(none)"
		}
		v = d
	}
	var s string
	if jsonx.Unmarshal([]byte(v), &s) == nil {
		return displayText(s, false)
	}
	var list []string
	if jsonx.Unmarshal([]byte(v), &list) == nil {
		for i, item := range list {
			list[i] = displayText(item, true)
		}
		return strings.Join(list, ", ")
	}
	return readableJSON(v)
}

// hidesText reports whether r, printed as it is, can move or hide text on a
// terminal or in an editor: a control character (a carriage return writes
// over its line), a format character (U+202E reverses what follows, U+200B
// is invisible) or a line or paragraph separator. The plan is what the
// operator confirms, so an operator's text must not rearrange a line of it.
func hidesText(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// displayText is a text as the list shows it: as it is, or quoted when bare
// it would read as something else (empty, edged with spaces, (none), in a
// list holding a comma) or when it holds a character hidesText names. The
// quote escapes every such character (strconv.Quote escapes all that
// strconv.IsPrint refuses, which they all are).
func displayText(s string, inList bool) string {
	if s == "" || s == "(none)" || strings.TrimSpace(s) != s || strings.ContainsFunc(s, hidesText) ||
		(inList && strings.Contains(s, ",")) {
		return strconv.Quote(s)
	}
	return s
}

// visibleLine is a line of an operator's text with every character
// hidesText names, a tab but, written as its Go escape.
func visibleLine(s string) string {
	hides := func(r rune) bool { return r != '\t' && hidesText(r) }
	if !strings.ContainsFunc(s, hides) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if hides(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// readableJSON is a compact JSON value with its strings escaped minimally
// (a less-than sign as itself, where jsonx escapes it), and every character
// hidesText names escaped, so the value stays one readable line of a
// terminal or a YAML comment. Compact JSON holds no control character
// outside its strings, so each one escaped is inside a string, and an escape
// is valid JSON there.
func readableJSON(v string) string {
	raw, err := jsontext.AppendFormat(nil, v)
	if err != nil {
		return v
	}
	var b strings.Builder
	for _, r := range string(raw) {
		if !hidesText(r) {
			b.WriteRune(r)
		} else if r1, r2 := utf16.EncodeRune(r); r1 != unicode.ReplacementChar {
			fmt.Fprintf(&b, "\\u%04x\\u%04x", r1, r2)
		} else {
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

// textChange is the line diff of a long text's change, its hunks with each
// line visible (visibleLine); writeChange indents it under the change's line.
func textChange(k docKind, f fieldChange) string {
	d := lineDiff("", "", planText(k, f.Name, f.Before), planText(k, f.Name, f.After))
	if d == "" {
		// lineDiff reads a final line break as no line.
		return "(only the final line break differs)\n"
	}
	// The first two lines name the sides; the hunks follow.
	_, d, _ = strings.Cut(d, "\n")
	_, d, _ = strings.Cut(d, "\n")
	var b strings.Builder
	for line := range strings.Lines(d) {
		b.WriteString(visibleLine(strings.TrimSuffix(line, "\n")) + "\n")
	}
	return b.String()
}

// planText is a text field's value as text: "" when absent and the kind has
// no default for it.
func planText(k docKind, name, v string) string {
	if v == "" {
		if v = k.defaults[name]; v == "" {
			return ""
		}
	}
	var s string
	if jsonx.Unmarshal([]byte(v), &s) != nil {
		return v
	}
	return s
}

// costText is what a removal loses, as the list shows it.
func costText(c *configChange) string {
	if c.Kind == "category" {
		return counted(c.Cost.Branches, "sub-branch", "sub-branches") + ", " +
			counted(c.Cost.Filed, "article", "articles") + " filed (the articles stay)"
	}
	return counted(c.Cost.Articles, "article", "articles") + ", " + groupDigits(c.Cost.Saved) + " saved: deleted for good"
}

// effectText is a side effect as the list names it.
func effectText(e string) string {
	switch e {
	case "resort":
		return fmt.Sprintf("⟳ re-sorts the last %d days of articles (paid)", int(sortWindow/(24*time.Hour)))
	case "watch-restart":
		return "matches only from now on"
	case "seen-kept":
		return "(seen history kept)"
	}
	return e
}

// counted is n with digit groups, then one or many.
func counted(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return groupDigits(n) + " " + many
}

// groupDigits writes n with a comma between groups of three digits.
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	sign := ""
	if n < 0 {
		sign, s = "-", s[1:]
	}
	var b strings.Builder
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	return sign + b.String()
}

// mergedYAML is the text an edit with conflicts is resumed on (the design's
// "Resolving"): Merged as YAML under the header, every conflicting member
// holding mine's value, with a note above it giving the store's. The parse
// drops comments, so the notes need no stripping before the next comparison.
func mergedYAML(p *configPlan) ([]byte, error) {
	raw, err := jsonx.Marshal(&p.Merged)
	if err != nil {
		return nil, fmt.Errorf("config plan: encode the merged document: %w", err)
	}
	items, err := itemsOf(&p.Merged)
	if err != nil {
		return nil, err
	}
	header := slices.Clone(configEditHeader)
	notes := map[string][]string{}
	for _, c := range p.Conflicts {
		ptr, note := items.conflictNote(c)
		note += runNote(c)
		if ptr == "" {
			header = append(header, note)
		} else {
			notes[string(ptr)] = append(notes[string(ptr)], note)
		}
	}
	return docToYAML(raw, header, notes)
}

// conflictNote places c's note in d, the merged document: above the member
// that conflicts; above its item when d lacks the member (mine removed it);
// and in the header (pointer "") when d lacks the item too. The note names
// what its place does not.
func (d *docItems) conflictNote(c configConflict) (pointer jsontext.Pointer, note string) {
	ki := slices.IndexFunc(docKinds, func(k docKind) bool { return k.name == c.Kind })
	if ki < 0 {
		return "", fmt.Sprintf("conflict: %s %s: the store now has %s", c.Kind, c.Key, readableJSON(c.Store))
	}
	k, set := docKinds[ki], &d.sets[ki]
	has := "the store now has " + readableJSON(c.Store)
	switch def, ok := k.defaults[c.Field]; {
	case c.Field == "" && c.Run != "": // a grant conflict's: an entry only the store added
		has = "the store added this entry"
	case c.Store != "":
	case c.Field == "":
		has = "the store removed this entry"
	case ok:
		has = "the store now has " + def
	default:
		has = "the store now has none"
	}
	member := jsontext.Pointer("").AppendToken(k.member)
	var item jsontext.Pointer // the item's pointer, "" when d lacks it
	key := c.Key
	switch k.shape {
	case shapeValue, shapeObject:
		if key = ""; len(set.items[key].fields) > 0 {
			item = member
		}
	case shapeNamedText, shapeNamedObject:
		if set.items[key] != nil {
			item = member.AppendToken(key)
		}
	case shapeList:
		if i := slices.Index(set.keys, key); i >= 0 {
			item = member.AppendToken(strconv.Itoa(i))
		}
	}
	whole := k.shape == shapeValue || k.shape == shapeNamedText // the item is its one field
	switch {
	case item != "" && (c.Field == "" || whole):
		return item, "conflict: " + has
	case item != "" && mapHas(set.items[key].fields, c.Field):
		return item.AppendToken(c.Field), "conflict: " + has
	case item != "":
		return item, "conflict: " + c.Field + ": " + has
	}
	where := changeSubject(c.Kind, c.Key, c.Label)
	if c.Field != "" && !whole {
		where += " " + c.Field
	}
	return "", "conflict: " + where + ": " + has
}

// decodeEditDoc reads the operator's YAML into a document, strictly
// (D204; D95): a member the document does not know, or a value
// of the wrong type, is an error at its line, never ignored, as is anything
// the YAML codec refuses. Every error is a *yamlError, which is
// errValidation.
func decodeEditDoc(yamlDoc []byte) (*configDoc, error) {
	raw, err := docFromYAML(yamlDoc)
	if err != nil {
		var ye *yamlError
		if errors.As(err, &ye) {
			return nil, ye
		}
		return nil, &yamlError{Msg: err.Error()}
	}
	var doc configDoc
	if err := json.Unmarshal(raw, &doc, json.RejectUnknownMembers(true)); err != nil {
		ye := &yamlError{Msg: strings.TrimPrefix(err.Error(), "json: ")}
		var se *json.SemanticError
		if errors.As(err, &se) {
			ye.Line, ye.Msg = yamlLineOf(yamlDoc, se.JSONPointer), decodeErrorText(se)
		}
		return nil, ye
	}
	return &doc, nil
}

// decodeErrorText says what a decode refused, naming the member by its path.
func decodeErrorText(se *json.SemanticError) string {
	toks := slices.Collect(se.JSONPointer.Tokens())
	if errors.Is(se.Err, json.ErrUnknownName) && len(toks) > 0 {
		msg := fmt.Sprintf("unknown member %q", toks[len(toks)-1])
		if len(toks) > 1 {
			msg = visibleLine(strings.Join(toks[:len(toks)-1], "/")) + ": " + msg
		}
		return msg
	}
	where := visibleLine(strings.Join(toks, "/"))
	if where == "" {
		where = "the document"
	}
	want, got := goTypeText(se.GoType), jsonKindText(se.JSONKind)
	if se.JSONKind == '0' && len(se.JSONValue) > 0 {
		got = string(se.JSONValue)
	}
	if want == "" || got == "" {
		return where + ": " + strings.TrimPrefix(se.Error(), "json: ")
	}
	return fmt.Sprintf("%s: want %s, not %s", where, want, got)
}

// goTypeText names what a Go type reads, in the YAML's words.
func goTypeText(t reflect.Type) string {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return ""
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "an integer"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.Map, reflect.Struct:
		return "a mapping"
	}
	return ""
}

// jsonKindText names a JSON value's kind in the YAML's words.
func jsonKindText(k jsontext.Kind) string {
	switch k {
	case '"':
		return "a string"
	case '0':
		return "a number"
	case 't', 'f':
		return "true or false"
	case 'n':
		return "null"
	case '{':
		return "a mapping"
	case '[':
		return "a list"
	}
	return ""
}

// lineOfError gives, for a JSON pointer into merged, the line of mineYAML,
// the operator's text, that an error there concerns (D204); 0 when mine
// holds no such entry (one the store added) or the pointer is "".
// merged keeps mine's order but drops an entry the store removed and mine
// left as it was, and adds the store's additions after mine's (mergeDocs), so
// a feed or a branch, a list's entry (docKinds' shapeList), is found in mine
// by its id, and a new one, merged's k-th entry without an id, is mine's
// k-th; transforms, recipes, watch rules and the single items are named alike
// in both. A member mine leaves out (one the store set) is pointed at by its
// entry. The text is parsed, and the lists' ids read, once for every error.
func lineOfError(mineYAML []byte, mine, merged *configDoc) func(pointer string) int {
	root, err := yamlParse(mineYAML)
	if err != nil {
		return func(string) int { return 0 }
	}
	type entryLists struct{ mine, merged []string }
	ids := map[string]entryLists{} // a list's member → its entries' ids in each document
	for _, k := range docKinds {
		if k.shape == shapeList {
			ids[k.member] = entryLists{entryIDs(mine, k.member), entryIDs(merged, k.member)}
		}
	}
	return func(pointer string) int {
		toks := slices.Collect(jsontext.Pointer(pointer).Tokens())
		if len(toks) == 0 {
			return 0
		}
		entry := 1 // how many tokens name the entry
		if ki := slices.IndexFunc(docKinds, func(k docKind) bool { return k.member == toks[0] }); ki >= 0 && len(toks) > 1 {
			switch docKinds[ki].shape {
			case shapeList:
				i, err := strconv.Atoi(toks[1])
				if err != nil {
					return 0
				}
				l := ids[toks[0]]
				j := mineIndex(l.mine, l.merged, i)
				if j < 0 {
					return 0
				}
				toks[1], entry = strconv.Itoa(j), 2
			case shapeNamedText, shapeNamedObject:
				entry = 2
			}
		}
		if line, depth := yamlFind(root, toks); depth >= entry {
			return line
		}
		return 0
	}
}

// entryIDs is the ids of doc's feeds or branches as text, "" for an entry
// without one.
func entryIDs(doc *configDoc, member string) []string {
	var ids []string
	if member == "feeds" {
		for _, f := range doc.Feeds {
			ids = append(ids, idText(f.ID))
		}
		return ids
	}
	for _, c := range doc.Categories {
		ids = append(ids, idText(c.ID))
	}
	return ids
}

// mineIndex is the index in mine of merged's entry i, -1 when mine lacks it:
// mine's entry with the same id (or with none, for a new one) that has as
// many such before it. An id is once in each but where mine lists one twice,
// which the merge refuses, pointing into mine as merged (planConfigEdit): its
// second entry is then mine's second.
func mineIndex(mine, merged []string, i int) int {
	if i < 0 || i >= len(merged) {
		return -1
	}
	k := 0
	for _, id := range merged[:i] {
		if id == merged[i] {
			k++
		}
	}
	for j, id := range mine {
		if id != merged[i] {
			continue
		}
		if k == 0 {
			return j
		}
		k--
	}
	return -1
}
