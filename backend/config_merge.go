package main

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"drr/internal/jsonx"
)

// The config editor's comparison (D204; the config editor design's
// "The document" and "Merge"): mergeDocs joins three versions of the
// configuration document (base, the document as opened; mine, as edited;
// store, the store now) and diffDocs lists what changes between two. Both cut
// each document into items through its jsonx encoding: the dedup default, the
// relevance profile and the tree's sources are one item each, transforms,
// recipes and watch rules are keyed by name, and feeds and branches by id (a
// new entry, with no id, by its position, and only the edited document holds
// one). An item's fields are its JSON members, a transform's or watch rule's
// one field its `spec`, and they are compared as compact JSON: the comparison
// is of parsed documents, never of the operator's bytes. A value the store
// keeps as no value at all (an empty list, a branch's `closed: false` or
// `tier: none`, an empty profile) is read as absent, so writing one out is no
// change.

// configChange is one entry of the change list. diffDocs lists them in apply
// order.
type configChange struct {
	Op      byte          // '+', '~' or '-'
	Kind    string        // "dedup_days", "transform", "recipe", "watch", "relevance_profile", "category", "feed", "category_sources"
	Key     string        // the name, the id as text, new:<index> for a new entry, or "" for a single item
	Label   string        // a feed's title, a branch's path, a name
	Fields  []fieldChange // '~': the fields that change; '+': every set field; '-': none
	Cost    *deleteCost   // what a '-' feed or branch takes with it, which the plan fills
	Effects []string      // the side effects the plan names: "resort", "watch-restart", "seen-kept"
	// Grants are the grants a feed's or a recipe's change makes that the
	// store does not hold, which the plan fills (setGrants, D224).
	Grants []configGrant `json:",omitempty"`
}

// fieldChange is one field of a change: the compact JSON of each value, ""
// when the member is absent.
type fieldChange struct{ Name, Before, After string }

// configConflict is an item mine and the store both changed, differently: a
// field of it, or with Field "" the whole item, which one side removed. Mine
// and Store are the compact JSON of each side's value, "" when absent.
//
// A local plan also makes one of a field, or an item, that only the store
// changed, when a run the edit makes new depends on it (grantConflicts,
// D224). Run then says what the edit runs with the store's value,
// as the list words it; it is "" for every conflict of the merge.
type configConflict struct{ Kind, Key, Label, Field, Mine, Store, Run string }

// deleteCost is what removing a feed (Articles, Saved) or a branch (Branches,
// the sub-branches that go with it, and Filed) loses.
type deleteCost struct{ Articles, Saved, Branches, Filed int64 }

// docShape is how a kind's items sit in the document.
type docShape int

const (
	shapeValue       docShape = iota // the member is the one item's one field
	shapeObject                      // the member is the one item, its members the fields
	shapeNamedText                   // name → text, each item's one field "spec"
	shapeNamedObject                 // name → object, each item's fields its members
	shapeList                        // a list of entries keyed by "id"
)

// docKind is one kind of item: its name in the change list, the document's
// member that holds it, and its fields in the order the document writes them.
type docKind struct {
	name, member string
	shape        docShape
	fields       []string
	label        string            // the field that names a list entry: a feed's title, a branch's path
	defaults     map[string]string // a field's value the store keeps as none, read as absent
}

// docKinds are the kinds in apply order, the order diffDocs lists them in.
// The fields of a recipe, a branch, a feed and the tree's sources come from
// their types, so a field added to one (feedConfig's above all, D107) is a
// field here with no edit.
var docKinds = []docKind{
	{name: "dedup_days", member: "dedup_days", shape: shapeValue, fields: []string{"dedup_days"}},
	{name: "transform", member: "transforms", shape: shapeNamedText, fields: []string{"spec"}},
	{name: "recipe", member: "recipes", shape: shapeNamedObject, fields: memberNames(reflect.TypeFor[Recipe]())},
	{name: "watch", member: "watch", shape: shapeNamedText, fields: []string{"spec"}},
	{name: "relevance_profile", member: "relevance_profile", shape: shapeValue, fields: []string{"relevance_profile"},
		defaults: map[string]string{"relevance_profile": `""`}},
	{name: "category", member: "categories", shape: shapeList, fields: entryFields(reflect.TypeFor[categoryConfig]()), label: "path",
		defaults: map[string]string{"closed": "false", "tier": `"none"`}},
	{name: "feed", member: "feeds", shape: shapeList, fields: entryFields(reflect.TypeFor[docFeed]()), label: "title"},
	{name: "category_sources", member: "category_sources", shape: shapeObject, fields: memberNames(reflect.TypeFor[treeSourcesConfig]())},
}

// memberNames is struct type t's JSON member names in the order its encoding
// writes them: a field by its tag's name, else its Go name, and an embedded
// struct with no name inlined in its place, as encoding/json/v2 embeds it.
// None of the document's types shadows a name, so no precedence rule is
// needed.
func memberNames(t reflect.Type) []string {
	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-":
		case f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct:
			names = append(names, memberNames(f.Type)...)
		case f.IsExported():
			names = append(names, cmp.Or(name, f.Name))
		}
	}
	return names
}

// entryFields is a list entry's fields: its members but the id, which keys it.
func entryFields(t reflect.Type) []string {
	return slices.DeleteFunc(memberNames(t), func(n string) bool { return n == "id" })
}

// docItem is one item of a document.
type docItem struct {
	id     string            // a list entry's id as the document writes it; "" for a new entry and the other kinds
	label  string            // what names it in the change list
	fields map[string]string // member → compact JSON; an absent member has no entry
}

// itemSet is one kind's items in one document, keys in the document's order
// (a map's names sorted).
type itemSet struct {
	keys  []string
	items map[string]*docItem
}

func (s *itemSet) add(key string, it *docItem) {
	s.keys = append(s.keys, key)
	s.items[key] = it
}

// docItems is one document cut into items: its version and a set per
// docKinds entry, and fresh names its first new list entry ("" when none).
type docItems struct {
	version jsontext.Value
	sets    []itemSet
	fresh   string
}

// itemsOf cuts doc into items. A list naming one id twice is the operator's
// mistake: every entry that repeats an earlier one's id is an error of its
// own, configErrors with its pointer into doc (/<member>/<i>/id), so a
// caller that cut the operator's document points each at its line
// (D204). A member the edit does not know, srr's
// "out" for one, is the operator's mistake too (errValidation): it would
// otherwise be dropped in silence.
//
// The decodes here and in cut are encoding/json/v2's strict defaults, not
// jsonx's leniency, on purpose: they read drr's own canonical encoding of a
// configDoc, never the operator's text, so anything they refuse (a member
// named twice, invalid UTF-8, a type that does not fit) is a bug to surface.
func itemsOf(doc *configDoc) (*docItems, error) {
	var buf bytes.Buffer
	if err := jsonx.Encode(&buf, doc); err != nil {
		return nil, fmt.Errorf("config merge: encode: %w", err)
	}
	var top map[string]jsontext.Value
	if err := json.Unmarshal(buf.Bytes(), &top); err != nil {
		return nil, fmt.Errorf("config merge: decode: %w", err)
	}
	d := &docItems{version: top["version"], sets: make([]itemSet, len(docKinds))}
	delete(top, "version")
	var twice configErrors
	for i, k := range docKinds {
		raw := top[k.member]
		delete(top, k.member)
		if err := k.cut(raw, &d.sets[i], &d.fresh, &twice); err != nil {
			return nil, err
		}
	}
	if len(top) > 0 {
		return nil, refuse("member %q: drr keeps no such configuration; remove it", slices.Sorted(maps.Keys(top))[0])
	}
	if len(twice) > 0 {
		return nil, twice
	}
	return d, nil
}

// cut fills set with the kind's items from raw, its member's value (nil when
// absent). A single item is there even when its member is absent: it is the
// default, never removed. A list entry whose id an earlier one has is left
// out and added to twice, named by its own label.
func (k docKind) cut(raw jsontext.Value, set *itemSet, fresh *string, twice *configErrors) error {
	set.items = map[string]*docItem{}
	present := len(raw) > 0
	var members map[string]jsontext.Value
	if present && k.shape != shapeValue && k.shape != shapeList {
		if err := json.Unmarshal(raw, &members); err != nil {
			return fmt.Errorf("config merge: %s: %w", k.member, err)
		}
	}
	switch k.shape {
	case shapeValue:
		it := &docItem{fields: map[string]string{}}
		if present {
			k.set(it.fields, k.fields[0], string(raw))
		}
		set.add("", it)
	case shapeObject:
		fields, err := k.fieldsOf(members)
		if err != nil {
			return err
		}
		set.add("", &docItem{fields: fields})
	case shapeNamedText:
		for _, name := range slices.Sorted(maps.Keys(members)) {
			set.add(name, &docItem{label: name, fields: map[string]string{"spec": string(members[name])}})
		}
	case shapeNamedObject:
		for _, name := range slices.Sorted(maps.Keys(members)) {
			var obj map[string]jsontext.Value
			if err := json.Unmarshal(members[name], &obj); err != nil {
				return fmt.Errorf("config merge: %s %q: %w", k.name, name, err)
			}
			fields, err := k.fieldsOf(obj)
			if err != nil {
				return err
			}
			set.add(name, &docItem{label: name, fields: fields})
		}
	case shapeList:
		var list []map[string]jsontext.Value
		if present {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("config merge: %s: %w", k.member, err)
			}
		}
		for i, obj := range list {
			it := &docItem{}
			var id *int64
			if v, ok := obj["id"]; ok && !k.absent("id", string(v)) {
				id = new(int64)
				if err := json.Unmarshal(v, id); err != nil {
					return fmt.Errorf("config merge: %s %d: id: %w", k.name, i, err)
				}
				it.id = idText(id)
			} else if *fresh == "" {
				*fresh = fmt.Sprintf("%s %d has no id", k.name, i)
			}
			key := entryKey(id, i)
			delete(obj, "id")
			var err error
			if it.fields, err = k.fieldsOf(obj); err != nil {
				return err
			}
			it.label = k.labelOf(it.fields)
			if _, dup := set.items[key]; dup {
				*twice = append(*twice, configError{
					Pointer: fmt.Sprintf("/%s/%d/id", k.member, i),
					Msg:     fmt.Sprintf("%s: id %s is listed twice", changeSubject(k.name, key, it.label), it.id),
				})
				continue
			}
			set.add(key, it)
		}
	}
	return nil
}

// entryKey is a list entry's key in the change list (D204): its
// id as text (idText), or new:<i> for the i-th entry of its list when it has
// no id, a new one. diffDocs keys a feed or a branch by it and the end check
// (endCheck.byKey) finds a change's entry by it, the one helper, so the two
// cannot drift apart; the apply's entryOf reads its keys back.
func entryKey[T int | int64](id *T, i int) string {
	if id == nil {
		return "new:" + strconv.Itoa(i)
	}
	return idText(id)
}

// fieldsOf is an object's members as an item's fields, an absent value left
// out. A member the kind does not list is an error, never dropped.
func (k docKind) fieldsOf(obj map[string]jsontext.Value) (map[string]string, error) {
	fields := make(map[string]string, len(obj))
	for name, v := range obj {
		if !slices.Contains(k.fields, name) {
			return nil, fmt.Errorf("config merge: %s member %q is not one the merge knows", k.name, name)
		}
		k.set(fields, name, string(v))
	}
	return fields, nil
}

// set records a field's value unless it is absent.
func (k docKind) set(fields map[string]string, name, v string) {
	if !k.absent(name, v) {
		fields[name] = v
	}
}

// absent is whether v, a field's compact JSON, is a value the store keeps as
// no value at all (D204): null, an empty list or object, and the
// kind's defaults. Writing one is then no change and no conflict, the same
// as leaving the member out.
func (k docKind) absent(name, v string) bool {
	if d, ok := k.defaults[name]; ok && d == v {
		return true
	}
	return v == "null" || v == "[]" || v == "{}"
}

// labelOf names a list entry by its label field's text ("" when absent).
func (k docKind) labelOf(fields map[string]string) string {
	var s string
	if v, ok := fields[k.label]; ok {
		if err := jsonx.Unmarshal([]byte(v), &s); err != nil {
			return ""
		}
	}
	return s
}

// value is it as the document writes it under its name or in its list: a
// single value or a spec as the text, an object as its members in the
// document's order, a list entry's id first.
func (k docKind) value(it *docItem) string {
	if k.shape == shapeValue || k.shape == shapeNamedText {
		return it.fields[k.fields[0]]
	}
	var b strings.Builder
	b.WriteByte('{')
	if it.id != "" {
		b.WriteString(`"id":` + it.id)
	}
	for _, name := range k.fields {
		if v, ok := it.fields[name]; ok {
			if b.Len() > 1 {
				b.WriteByte(',')
			}
			b.WriteString(quoteJSON(name) + ":" + v)
		}
	}
	b.WriteByte('}')
	return b.String()
}

// quoteJSON is s as a JSON string. Every name here was decoded from JSON,
// so it is valid UTF-8 and AppendQuote cannot fail.
func quoteJSON(s string) string {
	b, _ := jsontext.AppendQuote(nil, s)
	return string(b)
}

// doc rebuilds the configDoc d holds and decodes it strictly, so a field the
// merge could not place is an error, never one dropped in silence.
func (d *docItems) doc() (configDoc, error) {
	var b strings.Builder
	b.WriteString(`{"version":` + string(d.version))
	for i, k := range docKinds {
		set := &d.sets[i]
		var v string
		switch k.shape {
		case shapeValue, shapeObject:
			it := set.items[""]
			if len(it.fields) == 0 {
				continue
			}
			v = k.value(it)
		case shapeNamedText, shapeNamedObject:
			if len(set.keys) == 0 {
				continue
			}
			members := make([]string, len(set.keys))
			for j, key := range set.keys {
				members[j] = quoteJSON(key) + ":" + k.value(set.items[key])
			}
			v = "{" + strings.Join(members, ",") + "}"
		case shapeList:
			entries := make([]string, len(set.keys))
			for j, key := range set.keys {
				entries[j] = k.value(set.items[key])
			}
			v = "[" + strings.Join(entries, ",") + "]"
		}
		b.WriteString("," + quoteJSON(k.member) + ":" + v)
	}
	b.WriteByte('}')
	var doc configDoc
	if err := json.Unmarshal([]byte(b.String()), &doc, json.RejectUnknownMembers(true)); err != nil {
		return configDoc{}, fmt.Errorf("config merge: the merged document: %w", err)
	}
	return doc, nil
}

// mergeDocs joins mine and the store's changes since base, field by field
// (the design's "Merge"): a field changed in mine only takes mine's value, in
// the store only the store's, the same way on both sides that value, and
// differently on both sides it is a conflict that keeps mine's. An item
// removed on one side and changed on the other is a conflict that keeps
// mine's side; one removed on one side and left on the other goes, and one
// the store added stays. An item both sides added (a name, or an id the store
// gave a new entry during the edit, which mine then names) is kept when the
// two agree, and is otherwise one conflict on the whole item that keeps
// mine's, never a mix of the two that nobody wrote. The version is mine's.
//
// merged keeps mine's order in its lists and puts the entries the store added
// after mine's, so an index into merged's lists names the entry mine's text
// holds at that index and an error found in merged points at the operator's
// line. The one exception is an entry the store removed and mine left as it
// was: merged drops it, and mine's later entries move up one.
//
// An id mine lists twice is configErrors whose pointers are into mine (no
// merged document exists yet); one the base lists twice is a refusal that
// names the base, at no line of the operator's text.
//
// taken is what merged takes from the store alone (D224), each
// shaped as a conflict, in the order conflicts come: a field the store
// changed since base and mine left as base has it (Mine base's value, Store
// the store's), and, with Field "", an item the store added (Store its
// value). A local plan makes a conflict of one that a new grant of the edit
// runs on (grantConflicts).
func mergeDocs(base, mine, store *configDoc) (merged configDoc, conflicts, taken []configConflict, err error) {
	b, err := itemsOf(base)
	if ces, ok := errors.AsType[configErrors](err); ok {
		// Its pointers are into the base, not the operator's text: no line.
		return configDoc{}, nil, nil, refuse("the base document: %s", ces.Error())
	} else if err != nil {
		return configDoc{}, nil, nil, err
	}
	m, err := itemsOf(mine) // an id listed twice: configErrors into mine
	if err != nil {
		return configDoc{}, nil, nil, err
	}
	s, err := itemsOf(store)
	if ces, ok := errors.AsType[configErrors](err); ok {
		return configDoc{}, nil, nil, fmt.Errorf("config merge: the store's document: %s", ces.Error())
	} else if err != nil {
		return configDoc{}, nil, nil, err
	}
	for _, d := range []struct {
		which string
		items *docItems
	}{{"the base", b}, {"the store's document", s}} {
		if d.items.fresh != "" {
			return configDoc{}, nil, nil, fmt.Errorf("config merge: in %s, %s: only the edited document holds new entries", d.which, d.items.fresh)
		}
	}
	out := &docItems{version: m.version, sets: make([]itemSet, len(docKinds))}
	for i, k := range docKinds {
		cs, ts := k.merge(&out.sets[i], &b.sets[i], &m.sets[i], &s.sets[i])
		conflicts, taken = append(conflicts, cs...), append(taken, ts...)
	}
	if merged, err = out.doc(); err != nil {
		return configDoc{}, nil, nil, err
	}
	return merged, conflicts, taken, nil
}

// merge fills out with the kind's merged items and returns its conflicts and
// what it took from the store alone (mergeDocs's taken). A list's keys are
// walked in mine's order, then base's, then the store's: an item of base that
// mine lacks never stays, so out holds mine's entries in mine's order and
// then the store's additions in the store's. A named kind's keys are sorted,
// as the document's maps are.
func (k docKind) merge(out, b, m, s *itemSet) (conflicts, taken []configConflict) {
	out.items = map[string]*docItem{}
	keys := slices.Concat(m.keys, b.keys, s.keys)
	if k.shape == shapeNamedText || k.shape == shapeNamedObject {
		slices.Sort(keys)
	}
	done := map[string]bool{}
	for _, key := range keys {
		if done[key] {
			continue
		}
		done[key] = true
		it, cs, ts := k.mergeItem(key, b.items[key], m.items[key], s.items[key])
		conflicts, taken = append(conflicts, cs...), append(taken, ts...)
		if it != nil {
			out.add(key, it)
		}
	}
	return conflicts, taken
}

// mergeItem is one item's merge: nil when it goes, its conflicts, and what it
// took from the store alone.
func (k docKind) mergeItem(key string, b, m, s *docItem) (*docItem, []configConflict, []configConflict) {
	switch {
	case m == nil && s == nil:
		return nil, nil, nil
	case m == nil && b == nil: // the store added it
		return s, nil, []configConflict{{Kind: k.name, Key: key, Label: s.label, Store: k.value(s)}}
	case s == nil && b == nil: // mine added it
		return m, nil, nil
	case b == nil: // both sides added it: one item when they agree, else mine's
		if maps.Equal(m.fields, s.fields) {
			return m, nil, nil
		}
		return m, []configConflict{{Kind: k.name, Key: key, Label: m.label, Mine: k.value(m), Store: k.value(s)}}, nil
	case m == nil: // mine removed it
		if maps.Equal(b.fields, s.fields) {
			return nil, nil, nil
		}
		return nil, []configConflict{{Kind: k.name, Key: key, Label: s.label, Store: k.value(s)}}, nil
	case s == nil: // the store removed it
		if maps.Equal(b.fields, m.fields) {
			return nil, nil, nil
		}
		return m, []configConflict{{Kind: k.name, Key: key, Label: m.label, Mine: k.value(m)}}, nil
	}
	out := &docItem{id: m.id, label: m.label, fields: map[string]string{}}
	var conflicts, taken []configConflict
	for _, name := range k.fields {
		was, v, theirs := b.fields[name], m.fields[name], s.fields[name]
		switch {
		case v == theirs, theirs == was: // one value, or only mine changed it
		case v == was: // only the store changed it
			taken = append(taken, configConflict{Kind: k.name, Key: key, Field: name, Mine: v, Store: theirs})
			v = theirs
		default:
			conflicts = append(conflicts, configConflict{Kind: k.name, Key: key, Field: name, Mine: v, Store: theirs})
		}
		if v != "" {
			out.fields[name] = v
		}
	}
	if k.shape == shapeList {
		out.label = k.labelOf(out.fields)
	}
	for _, cs := range [][]configConflict{conflicts, taken} {
		for i := range cs {
			cs[i].Label = out.label
		}
	}
	return out, conflicts, taken
}

// withMine is doc with the field of each of cs set back to mine's value
// (Mine, absent when ""): a conflict keeps mine's value in the merged
// document (mergedYAML), the store's in its note. An item whole (Field "")
// is left as doc has it: one the store added stays, so an edit resumed on the
// merged text never deletes what the operator did not see.
func withMine(doc *configDoc, cs []configConflict) (configDoc, error) {
	d, err := itemsOf(doc)
	if err != nil {
		return configDoc{}, err
	}
	for _, c := range cs {
		ki := slices.IndexFunc(docKinds, func(k docKind) bool { return k.name == c.Kind })
		if ki < 0 || c.Field == "" {
			continue
		}
		it := d.sets[ki].items[c.Key]
		switch {
		case it == nil:
		case c.Mine == "":
			delete(it.fields, c.Field)
		default:
			it.fields[c.Field] = c.Mine
		}
	}
	return d.doc()
}

// diffDocs lists what changes from from to to, in apply order: the removals
// of feeds, then of branches, first (they run first, each in sessions of
// their own, so a name they free can be taken in the same edit); then the
// additions and changes of the dedup default, transforms, recipes, watch
// rules, the profile, branches (depth first), feeds and the tree's sources;
// and last the removals of watch rules, recipes and transforms, after the
// updates that free them, a recipe before the transforms its pipe may name.
// A removed branch whose ancestor is removed too is not listed: the
// ancestor's removal takes its whole subtree (DeleteCategoryBatch), so its
// line covers the branch and the subtree's cost is counted once. Only to may
// hold new entries.
func diffDocs(from, to *configDoc) ([]configChange, error) {
	f, err := itemsOf(from)
	if err != nil {
		return nil, err
	}
	if f.fresh != "" {
		return nil, fmt.Errorf("config diff: in the document diffed from, %s: only the edited document holds new entries", f.fresh)
	}
	t, err := itemsOf(to)
	if err != nil {
		return nil, err
	}
	var changes []configChange
	removed := make([][]configChange, len(docKinds))
	for i, k := range docKinds {
		was, now := &f.sets[i], &t.sets[i]
		keys := now.keys
		if k.name == "category" {
			keys = depthFirst(now)
		}
		for _, key := range keys {
			c := configChange{Op: '~', Kind: k.name, Key: key, Label: now.items[key].label}
			before := was.items[key]
			if before == nil {
				c.Op, before = '+', &docItem{}
			}
			if c.Fields = k.changed(before, now.items[key]); c.Op == '+' || len(c.Fields) > 0 {
				changes = append(changes, c)
			}
		}
		var parents map[string]string
		if k.name == "category" {
			parents = branchParents(was)
		}
		for _, key := range was.keys {
			if now.items[key] != nil {
				continue
			}
			covered := false
			for p, ok := parents[key]; ok && !covered; p, ok = parents[p] {
				covered = now.items[p] == nil
			}
			if !covered {
				removed[i] = append(removed[i], configChange{Op: '-', Kind: k.name, Key: key, Label: was.items[key].label})
			}
		}
	}
	// Removals in reverse apply order: feeds then branches first, and watch
	// rules, recipes then transforms last.
	var first, last []configChange
	for i := len(docKinds) - 1; i >= 0; i-- {
		if docKinds[i].shape == shapeList {
			first = append(first, removed[i]...)
		} else {
			last = append(last, removed[i]...)
		}
	}
	return slices.Concat(first, changes, last), nil
}

// changed is the fields whose values differ between was and now, in the
// document's order.
func (k docKind) changed(was, now *docItem) []fieldChange {
	var fc []fieldChange
	for _, name := range k.fields {
		if before, after := was.fields[name], now.fields[name]; before != after {
			fc = append(fc, fieldChange{Name: name, Before: before, After: after})
		}
	}
	return fc
}

// branchParents maps a list of branches' keys to their parents' keys. A
// branch's parent is the entry whose path is its path's parent, matched as
// the store matches names (categoryPathKey); a top-level branch, or one whose
// parent the list lacks, has none. A parent's path is shorter than its
// child's, so following parents always ends.
func branchParents(set *itemSet) map[string]string {
	byPath := map[string]string{}
	for _, key := range set.keys {
		p := categoryPathKey(set.items[key].label)
		if _, ok := byPath[p]; !ok {
			byPath[p] = key
		}
	}
	parents := map[string]string{}
	for _, key := range set.keys {
		if parent, _, child := splitParent(set.items[key].label); child {
			if p, ok := byPath[categoryPathKey(parent)]; ok {
				parents[key] = p
			}
		}
	}
	return parents
}

// depthFirst is a list of branches' keys with every branch after its parent
// (branchParents), siblings in the list's order: the order a new branch must
// be added in. A branch with no parent in the list keeps its place among the
// top-level ones.
func depthFirst(set *itemSet) []string {
	parents := branchParents(set)
	var roots []string
	children := map[string][]string{}
	for _, key := range set.keys {
		if p, ok := parents[key]; ok {
			children[p] = append(children[p], key)
		} else {
			roots = append(roots, key)
		}
	}
	out := make([]string, 0, len(set.keys))
	var walk func([]string)
	walk = func(keys []string) {
		for _, key := range keys {
			out = append(out, key)
			walk(children[key])
		}
	}
	walk(roots)
	return out
}
