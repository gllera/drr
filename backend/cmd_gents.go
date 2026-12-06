package main

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/mod"
)

// GenTSCmd emits frontend/src/js/format.gen.ts from live Go declarations, so a
// wire shape the frontend reads has exactly one source (D19): the article
// member, the read API's DTOs (api_dto.go) and the API's bounds — and so has a
// rule the reader keeps equal to the backend's: #sanitize's URL schemes and
// drr_feed_health's thresholds (D115). The static
// engine's constants, pack-name grammar, manifest types and binary layouts
// lived in a hand-kept frontend/src/js/format.legacy.ts until the static reader
// was deleted.
//
// It also emits frontend/src/js/config-schema.gen.ts, the configuration
// document's schema the configuration editor reads (config_schema.go,
// D214).
//
// Hidden dev tooling: run via `make generate`
// (`DRR_CONFIG_INLINE='{}' go run . gen-ts`);
// `make verify` runs `--check` so a stale file fails loudly.
type GenTSCmd struct {
	Out       string `default:"../frontend/src/js/format.gen.ts" help:"TypeScript output path (default is relative to backend/)."`
	SchemaOut string `default:"../frontend/src/js/config-schema.gen.ts" help:"The configuration schema's output path (default is relative to backend/)."`
	Check     bool   `help:"Verify the output files match what would be generated; non-zero exit on drift."`
}

// tsTypes lists the Go structs whose JSON encodings the frontend reads,
// in emission order. Nested struct fields resolve through this same
// table, so a struct reachable from here must also be listed.
var tsTypes = []struct {
	name string
	doc  string
	typ  reflect.Type
}{
	{"IArticleWire", "one article member: the body's gzip member and an article listing record (backend ArticleData)", reflect.TypeFor[engine.ArticleData]()},
	{"IStateFeedWire", "one feed in GET /api/state (backend stateFeedWire)", reflect.TypeFor[stateFeedWire]()},
	{"IWatchStateWire", "one watch rule in GET /api/state (backend watchStateWire)", reflect.TypeFor[watchStateWire]()},
	{"ICountsWire", "a total, an unread count and its tier buckets: \"No category\" in the state (backend countsWire)", reflect.TypeFor[countsWire]()},
	{"ICategoryStateWire", "one live category branch in GET /api/state (backend categoryStateWire)", reflect.TypeFor[categoryStateWire]()},
	{"IStateWire", "GET /api/state's body (backend stateWire)", reflect.TypeFor[stateWire]()},
	{"ICardWire", "one list row (backend cardWire)", reflect.TypeFor[cardWire]()},
	{"IListAtWire", "an ordered lane's at= page (backend listAtWire)", reflect.TypeFor[listAtWire]()},
	{"IListPageWire", "an ordered lane's before= or after= page (backend listPageWire)", reflect.TypeFor[listPageWire]()},
	{"ISetLaneWire", "the saved and search lanes' answer (backend setLaneWire)", reflect.TypeFor[setLaneWire]()},
	{"IMarkWire", "POST /api/read's and /api/read/lane's answer (backend markWire)", reflect.TypeFor[markWire]()},
	{"ISavedWire", "POST /api/saved's answer (backend savedWire)", reflect.TypeFor[savedWire]()},
	{"IErrorWire", "every JSON error body (backend errorWire)", reflect.TypeFor[errorWire]()},
	{"IReadReq", "POST /api/read's body (backend readReq)", reflect.TypeFor[readReq]()},
	{"ILaneReadReq", "POST /api/read/lane's body (backend laneReadReq)", reflect.TypeFor[laneReadReq]()},
	{"ISavedReq", "POST /api/saved's body (backend savedReq)", reflect.TypeFor[savedReq]()},
}

// tsConsts are the backend's constants the reader compiles against, emitted in
// this order as `export const NAME = <value> // doc`: the read API's bounds,
// then the rules the reader shares with the writer (D115). A value is an
// integer constant or a string (tsLiteral).
var tsConsts = []struct {
	name, doc string
	value     any
}{
	{"API_VERSION", "GET /api/state's v: the read API's version (spec §4.4)", apiVersion},
	{"MAX_PAGE_LIMIT", "an ordered-lane page's largest limit (spec §4.1)", engine.MaxPageLimit},
	{"NEWER_UNREAD_CAP", "newer_unread's cap (spec §4.2)", engine.NewerUnreadCap},
	{"SAVED_CAP", "how many saves the saved lane returns (spec §4.2)", engine.SavedCap},
	{"SEARCH_MIN_RUNES", "the 3-letter rule, in code points of a folded word (spec §4.3)", engine.SearchMinRunes},
	{"URL_SCHEMES", "the URL schemes #sanitize keeps, space-separated (backend mod.URLSchemes)", strings.Join(mod.URLSchemes(), " ")},
	{"MAP_NAME_RE", "the one name #sanitize keeps on a <map>, a RegExp source for the u flag (backend mod.MapNamePattern, D199)", mod.MapNamePattern},
	{"FAIL_STREAK_CRIT", "failed fetches in a row that grade a feed crit (backend healthFailStreak)", healthFailStreak},
	{"STALE_AFTER_SEC", "seconds without a successful fetch that grade a feed stale, warn (backend healthStaleAfter)", healthStaleAfter},
	{"STALE_CRIT_SEC", "seconds without a successful fetch that grade a feed stale, crit (backend healthStaleCrit)", healthStaleCrit},
}

// tsLiteral renders one tsConsts value as TypeScript: an integer as its digits,
// a string as a JSON string literal (valid TypeScript). Anything else is
// refused rather than printed as Go would print it.
func tsLiteral(v any) (string, error) {
	switch v := v.(type) {
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case string:
		b, err := jsonx.Marshal(v)
		return string(b), err
	default:
		return "", fmt.Errorf("unsupported constant type %T", v)
	}
}

func (o *GenTSCmd) Run() error {
	for _, f := range []struct {
		path string
		gen  func() ([]byte, error)
	}{{o.Out, generateTS}, {o.SchemaOut, configSchemaTS}} {
		ts, err := f.gen()
		if err != nil {
			return err
		}
		if !o.Check {
			if err := os.WriteFile(f.path, ts, 0o644); err != nil {
				return err
			}
			continue
		}
		disk, err := os.ReadFile(f.path)
		if err != nil {
			return fmt.Errorf("read %s: %w (run `make generate`)", f.path, err)
		}
		if !bytes.Equal(disk, ts) {
			return fmt.Errorf("%s is stale relative to the Go declarations: run `make generate`", f.path)
		}
	}
	return nil
}

func generateTS() ([]byte, error) {
	var b strings.Builder
	b.WriteString(`// Code generated by drr gen-ts (backend/cmd_gents.go); DO NOT EDIT.
//
// The Go declarations in backend/ are the single source of truth for the wire
// shapes listed here. Regenerate with ` + "`make generate`; `make verify` fails when" + `
// this file is stale.
//
// Wire-type conventions: ` + "`?`" + ` = json omitempty or omitzero (key absent at the
// Go zero value); ` + "`| null`" + ` = a Go nil map/slice/pointer serialized while the
// key is present. A map, slice or pointer tagged ts:"nonnull" in Go is one the
// server never sends as null, so it carries no ` + "`| null`" + `.
`)

	b.WriteString("\n// The read API's bounds (backend apiVersion and drr/engine's constants), #sanitize's\n" +
		"// URL schemes and drr_feed_health's thresholds.\n")
	for _, c := range tsConsts {
		lit, err := tsLiteral(c.value)
		if err != nil {
			return nil, fmt.Errorf("tsConsts %s: %w", c.name, err)
		}
		fmt.Fprintf(&b, "export const %s = %s // %s\n", c.name, lit, c.doc)
	}

	wireNames := map[reflect.Type]string{}
	for _, t := range tsTypes {
		wireNames[t.typ] = t.name
	}

	for _, t := range tsTypes {
		fmt.Fprintf(&b, "\n// Wire shape of %s.\nexport interface %s {\n", t.doc, t.name)
		if err := emitFields(&b, t.typ, t.typ, wireNames); err != nil {
			return nil, err
		}
		b.WriteString("}\n")
	}
	return []byte(b.String()), nil
}

// emitFields writes one struct's TS members, recursing through EMBEDDED
// (anonymous, untagged) struct fields the way encoding/json/v2 does — their
// exported fields are promoted into the outer object, so the wire shape is flat
// even when a Go declaration groups its fields, and the grouping never leaks
// into the contract the reader parses. `owner` is only used for error framing
// so a bad field names the type it was declared on.
func emitFields(b *strings.Builder, owner, typ reflect.Type, wireNames map[reflect.Type]string) error {
	for f := range typ.Fields() {
		if f.PkgPath != "" { // unexported: never serialized
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous {
			if name != "" {
				// A tagged embedded field is a NAMED object to encoding/json/v2,
				// not a promotion. Nothing in the contract does that today, and
				// silently flattening one would emit a wrong shape.
				return fmt.Errorf("%s.%s: a json-tagged embedded field is not supported", owner.Name(), f.Name)
			}
			et := f.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() != reflect.Struct {
				return fmt.Errorf("%s.%s: embedded non-struct fields are not supported", owner.Name(), f.Name)
			}
			if err := emitFields(b, et, et, wireNames); err != nil {
				return err
			}
			continue
		}
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name // encoding/json/v2 falls back to the Go field name
		}
		tsT, nilable, err := tsType(f.Type, wireNames)
		if err != nil {
			return fmt.Errorf("%s.%s: %w", owner.Name(), f.Name, err)
		}
		// ts:"nonnull" says the server never sends this map, slice or pointer
		// as null; on a type that can never be null it is a mistake.
		switch tag := f.Tag.Get("ts"); tag {
		case "":
		case "nonnull":
			if !nilable {
				return fmt.Errorf("%s.%s: ts:\"nonnull\" on %s, which is never null", owner.Name(), f.Name, f.Type)
			}
			nilable = false
		default:
			return fmt.Errorf("%s.%s: unknown ts tag %q", owner.Name(), f.Name, tag)
		}
		switch {
		case strings.Contains(","+opts+",", ",omitempty,"), strings.Contains(","+opts+",", ",omitzero,"):
			fmt.Fprintf(b, "   %s?: %s // %s\n", name, tsT, f.Name)
		case nilable:
			fmt.Fprintf(b, "   %s: %s | null // %s\n", name, tsT, f.Name)
		default:
			fmt.Fprintf(b, "   %s: %s // %s\n", name, tsT, f.Name)
		}
	}
	return nil
}

// tsType maps a Go type to its TypeScript wire type. nilable reports
// whether the Go zero value serializes as JSON null (map/slice/pointer).
func tsType(t reflect.Type, wireNames map[reflect.Type]string) (ts string, nilable bool, err error) {
	switch t.Kind() {
	case reflect.Pointer:
		ts, _, err = tsType(t.Elem(), wireNames)
		return ts, true, err
	case reflect.Slice:
		ts, _, err = tsType(t.Elem(), wireNames)
		return ts + "[]", true, err
	case reflect.Array:
		// A fixed-length array is a tuple of its length: the tier buckets
		// (D189) are [number, number, number, number, number].
		ts, _, err = tsType(t.Elem(), wireNames)
		return "[" + strings.Repeat(ts+", ", t.Len()-1) + ts + "]", false, err
	case reflect.Map:
		var key string
		switch t.Key().Kind() {
		case reflect.String:
			key = "string"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			key = "number"
		default:
			return "", false, fmt.Errorf("unsupported map key type %s", t.Key())
		}
		ts, _, err = tsType(t.Elem(), wireNames)
		return fmt.Sprintf("Record<%s, %s>", key, ts), true, err
	case reflect.Struct:
		name, ok := wireNames[t]
		if !ok {
			return "", false, fmt.Errorf("struct %s not listed in tsTypes", t)
		}
		return name, false, nil
	case reflect.String:
		return "string", false, nil
	case reflect.Bool:
		return "boolean", false, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number", false, nil
	default:
		return "", false, fmt.Errorf("unsupported type %s", t)
	}
}
