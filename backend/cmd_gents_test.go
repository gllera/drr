package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"drr/mod"
)

// gen-ts emits what Go owns (D19): the article member, the read API's DTOs
// (api_dto.go, step-3 design §5.2) and the API's bounds. srr's static
// contract, frozen in format.legacy.ts until the static reader was deleted, is
// not named any more.
func TestGenerateTSEmitsTheAPIContract(t *testing.T) {
	ts, err := generateTS()
	if err != nil {
		t.Fatalf("generateTS: %v", err)
	}
	src := string(ts)
	var exports []string
	for line := range strings.SplitSeq(src, "\n") {
		if strings.HasPrefix(line, "export ") {
			name, _, _ := strings.Cut(line, " = ")
			exports = append(exports, strings.TrimSuffix(name, " {"))
		}
	}
	want := []string{
		"export const API_VERSION", "export const MAX_PAGE_LIMIT", "export const NEWER_UNREAD_CAP",
		"export const SAVED_CAP", "export const SEARCH_MIN_RUNES",
		"export const URL_SCHEMES", "export const MAP_NAME_RE", "export const FAIL_STREAK_CRIT", "export const STALE_AFTER_SEC",
		"export const STALE_CRIT_SEC",
		"export interface IArticleWire", "export interface IStateFeedWire", "export interface IWatchStateWire",
		"export interface ICountsWire", "export interface ICategoryStateWire",
		"export interface IStateWire", "export interface ICardWire", "export interface IListAtWire",
		"export interface IListPageWire", "export interface ISetLaneWire", "export interface IMarkWire",
		"export interface ISavedWire", "export interface IErrorWire", "export interface IReadReq",
		"export interface ILaneReadReq", "export interface ISavedReq",
	}
	if !reflect.DeepEqual(exports, want) {
		t.Fatalf("exports =\n%q\nwant\n%q", exports, want)
	}
	for _, line := range []string{
		// The article member keeps its omitempty keys.
		"   f: number // FeedID", "   c: string // Content", "   g?: string // Lang",
		// D56: every feed and card field is always present, so none is optional.
		"   ferr: string // FetchError", "   fail_streak: number // FailStreak", "   t: string // Title",
		// ts:"nonnull": no `| null` on what the server never sends as null.
		"   feeds: Record<number, IStateFeedWire> // Feeds", "   saved: number[] // Saved",
		"   cards: ICardWire[] // Cards", "   changed: number[] // Changed",
		"   unread: Record<number, number> // Unread", "   ids: number[] // IDs", "   upto: number // Upto",
		// at= always carries at, an object or null; after= alone carries newer_unread.
		"   at: ICardWire | null // At", "   newer_unread: number // NewerUnread", "   newer_unread?: number // NewerUnread",
		"export const API_VERSION = 2 // ", "export const SEARCH_MIN_RUNES = 3 // ",
		// D189: a card's tier is null when unscored; the buckets are a
		// five-tuple, by key in a mark; a lane mark's tier is optional.
		"   tier: number | null // Tier", "   ut: [number, number, number, number, number] // UT",
		"   ut: Record<number, [number, number, number, number, number]> // UT",
		"   wut: Record<string, [number, number, number, number, number]> // WatchUT",
		"   rprof: boolean // RProf", "   tier?: number // Tier",
	} {
		if !strings.Contains(src, "\n"+line) {
			t.Errorf("the generated contract lacks the line %q", line)
		}
	}
	// D115: the rules the reader keeps equal to the writer's are emitted from
	// the writer's own declarations — #sanitize's URL schemes and drr_feed_health's
	// thresholds — not kept equal by a comment on each side.
	for _, line := range []string{
		`export const URL_SCHEMES = "` + strings.Join(mod.URLSchemes(), " ") + `" // `,
		`export const MAP_NAME_RE = "^[\\p{L}\\p{N}_-]+$" // `,
		fmt.Sprintf("export const FAIL_STREAK_CRIT = %d // ", healthFailStreak),
		fmt.Sprintf("export const STALE_AFTER_SEC = %d // ", healthStaleAfter),
		fmt.Sprintf("export const STALE_CRIT_SEC = %d // ", healthStaleCrit),
	} {
		if !strings.Contains(src, "\n"+line) {
			t.Errorf("the generated constants lack the line %q", line)
		}
	}
	if strings.Contains(src, "| null // Cards") || strings.Contains(src, "?: string // FetchError") {
		t.Error("a nonnull slice or an always-present feed field is emitted as nullable or optional")
	}
	if strings.Contains(src, "format.legacy") {
		t.Error("the generated header still points at format.legacy.ts, which no longer exists")
	}
	if _, ok := reflect.TypeFor[GenTSCmd]().FieldByName("OutGo"); ok {
		t.Error("gen-ts still has the Go layout output (--out-go)")
	}
}

// ts:"nonnull" is only for a map, slice or pointer: on a field that can never
// be null it is a mistake, and so is a misspelt ts tag.
func TestGenTSNonnullRejectsNonNilable(t *testing.T) {
	for _, c := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[struct {
			N int `json:"n" ts:"nonnull"`
		}](), `ts:"nonnull" on int, which is never null`},
		{reflect.TypeFor[struct {
			S []int `json:"s" ts:"nonull"`
		}](), `unknown ts tag "nonull"`},
	} {
		var b strings.Builder
		err := emitFields(&b, c.typ, c.typ, map[reflect.Type]string{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("emitFields(%s) = %v, want an error containing %q", c.typ, err, c.want)
		}
	}
	var b strings.Builder
	ok := reflect.TypeFor[struct {
		M map[string]int `json:"m" ts:"nonnull"`
		P *int           `json:"p" ts:"nonnull"`
		Q *int           `json:"q"`
	}]()
	if err := emitFields(&b, ok, ok, map[reflect.Type]string{}); err != nil {
		t.Fatal(err)
	}
	if want := "   m: Record<string, number> // M\n   p: number // P\n   q: number | null // Q\n"; b.String() != want {
		t.Errorf("emitFields = %q, want %q", b.String(), want)
	}
}

// tsLiteral is tsConsts' value arms: an integer constant prints as a number, a
// string as a quoted literal (the URL schemes, D115), and anything else is
// refused rather than printed as Go would.
func TestGenTSLiteral(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{3, "3"},
		{int64(1209600), "1209600"},
		{"mailto http", `"mailto http"`},
		{`a"b\c`, `"a\"b\\c"`},
	} {
		got, err := tsLiteral(c.in)
		if err != nil || got != c.want {
			t.Errorf("tsLiteral(%#v) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if got, err := tsLiteral(1.5); err == nil {
		t.Errorf("tsLiteral(1.5) = %q, want an error", got)
	}
}
