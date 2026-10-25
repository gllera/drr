package main

import (
	"bytes"
	"encoding/json/jsontext"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"drr/engine"
	"drr/internal/jsonx"
)

// jsonTags collects the json member names a struct marshals: its tagged
// fields' (first tag segment; "-" and untagged fields skipped) and, inlined,
// those of each struct it embeds without a json name.
func jsonTags(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	for field := range t.Fields() {
		tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case field.Anonymous && tag == "" && field.Type.Kind() == reflect.Struct:
			maps.Copy(out, jsonTags(field.Type))
		case tag != "" && tag != "-":
			out[tag] = true
		}
	}
	return out
}

// TestWritableFeedFieldsRouteEverywhere pins the hand-declared feed shapes
// against feedConfig, the one declaration of the writable set (D107).
// engine.FeedConfig and the export document's feed are feedConfig, and
// feedView (feed ls/show/apply/edit) embeds its two parts, so the compiler
// checks them; these it cannot: the MCP tools' addFeedIn / updateFeedIn, and
// the members feedView declares beside those parts. A knob missing from an
// MCP input is silently WIPED by a save through that surface, the bug class
// the TestServeFeedSave…RoundTrips* pins each caught once, one field at a
// time; a knob declared on feedView itself is decoded and then dropped, since
// a save applies only feedView.config. (feedListView, the admin GUI's
// full-replace shape, embeds feedView, so it carries them by construction.)
func TestWritableFeedFieldsRouteEverywhere(t *testing.T) {
	writable := jsonTags(reflect.TypeFor[feedConfig]())
	exact := func(name string, tags map[string]bool, extras ...string) {
		t.Helper()
		for _, e := range extras {
			if !tags[e] {
				t.Fatalf("%s lost its %q field; update this test if that was deliberate", name, e)
			}
			delete(tags, e)
		}
		for f := range writable {
			if !tags[f] {
				t.Errorf("%s is missing writable feed field %q — a save through that surface silently wipes it", name, f)
			}
		}
		for f := range tags {
			if !writable[f] {
				t.Errorf("%s carries field %q that feedConfig does not know — it cannot be saved or exported", name, f)
			}
		}
	}
	exact("addFeedIn", jsonTags(reflect.TypeFor[addFeedIn]()))
	exact("updateFeedIn", jsonTags(reflect.TypeFor[updateFeedIn]()), "id")
	// Beside the writable set, feedView's members are its identity and the
	// server-owned read-only ones, reported and never applied back. A new
	// read-only member must be added here.
	exact("feedView", jsonTags(reflect.TypeFor[feedView]()), "id", "error", "content_bytes", "asset_bytes")
}

// TestFeedConfigEdgesRoundTrip nets the ASSIGNMENTS between feedConfig and
// Feed, the one type that does not share it, which the test above does not: a
// field can be present in both structs and still be dropped by one of the
// hand-written copies, and the result is a silent zero-write rather than a
// compile error. Each round trip must be identity:
//
//	feedConfig -> Feed -> feedConfig              (setConfig / config)
//	feedConfig -> Feed -> feedView -> feedConfig  (viewOf / feedView.config)
//
// The config is filled by REFLECTION, so a newly added field is exercised
// without anyone remembering to extend a literal here. writeConfig, the edit
// path, keeps D92's reset: a changed URL zeroes the fetch state, an unchanged
// one keeps it.
func TestFeedConfigEdgesRoundTrip(t *testing.T) {
	var want feedConfig
	rv := reflect.ValueOf(&want).Elem()
	for i, sf := range reflect.VisibleFields(rv.Type()) {
		if sf.Anonymous {
			continue // a part: its fields follow it
		}
		if !setDistinct(rv.FieldByIndex(sf.Index), i) {
			t.Fatalf("feedConfig.%s has kind %s this test cannot fill — extend setDistinct", sf.Name, sf.Type.Kind())
		}
	}

	var ch Feed
	ch.setConfig(want)
	if got := ch.config(); !reflect.DeepEqual(got, want) {
		t.Errorf("feedConfig -> Feed -> feedConfig lost a field:\n got %+v\nwant %+v", got, want)
	}
	if got := viewOf(&ch).config(); !reflect.DeepEqual(got, want) {
		t.Errorf("feedConfig -> Feed -> feedView -> feedConfig lost a field:\n got %+v\nwant %+v", got, want)
	}

	state := engine.FetchState{ETag: "e", LastModified: "m", Watermark: 1, FetchError: "x", LastOK: 2, FailStreak: 3, LastNew: 4}
	kept := &Feed{URL: want.URL, FetchState: state}
	writeConfig(kept, want)
	if kept.FetchState != state || !reflect.DeepEqual(kept.config(), want) {
		t.Errorf("writeConfig on the same URL = %+v, want the fetch state kept and the config applied", kept)
	}
	moved := &Feed{URL: "https://example.com/old", FetchState: state}
	writeConfig(moved, want)
	if moved.FetchState != (engine.FetchState{}) || moved.URL != want.URL {
		t.Errorf("writeConfig onto a new URL = %+v, want the fetch state zeroed (D92)", moved)
	}
}

// TestFeedShapesKeepTheirMemberOrder pins the member order of every feed shape
// drr prints: feedView as `feed ls/show/edit` writes it (JSON and YAML), the
// admin rows and MCP's feed (feedListView), and a feed of the export document,
// whose byte-stable order is what makes successive backups diffable. The
// order follows the Go declarations: feedView embeds feedConfig's two parts
// (D107) with its read-only `error` between them, right after `url`, where
// it has always printed. Moving a field moves a member, and this test says so.
func TestFeedShapesKeepTheirMemberOrder(t *testing.T) {
	ch := &Feed{
		id: 4, Title: "T", URL: "https://example.com/f", Tag: "g", Recipe: "r", Ingest: "#feed",
		Pipe: []string{"#minify"}, Secrets: []string{"s"}, NoTitle: true, ExpireDays: 3,
		DedupDays: 5, DedupTitle: true, CheckMinutes: 9, Summarize: true, ContentBytes: 7, AssetBytes: 8,
		FetchError: "e", FailStreak: 1, LastOK: 2, LastNew: 3, Total: 4, Saved: 5,
	}
	view := []string{"id", "title", "url", "error", "tag", "recipe", "ingest", "pipe", "secrets",
		"no_title", "expire_days", "dedup_days", "dedup_title", "check_minutes", "summarize", "content_bytes", "asset_bytes"}

	js, err := jsonEncode(viewOf(ch))
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonMembers(t, js); !slices.Equal(got, view) {
		t.Errorf("feedView JSON members = %v\nwant %v", got, view)
	}
	ys, err := yaml.Marshal(viewOf(ch))
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(ys, &doc); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for i, n := range doc.Content[0].Content {
		if i%2 == 0 {
			keys = append(keys, n.Value)
		}
	}
	if !slices.Equal(keys, view) {
		t.Errorf("feedView YAML keys = %v\nwant %v", keys, view)
	}

	lv, err := jsonx.Marshal(listViewOf(ch))
	if err != nil {
		t.Fatal(err)
	}
	list := append(slices.Clone(view[1:]), "id", "fail_streak", "last_ok", "last_new", "total", "saved")
	if got := jsonMembers(t, lv); !slices.Equal(got, list) {
		t.Errorf("feedListView JSON members = %v\nwant %v", got, list)
	}

	// The export document's feed, through the real verbs: every knob set by an
	// import, then exported.
	setupEmptyDB(t)
	in := `{"version":1,"recipes":{"r":{"pipe":["#minify"]}},"feeds":[{"check_minutes":9,"summarize":true,"dedup_title":true,"dedup_days":5,
		"expire_days":3,"no_title":true,"secrets":["s"],"pipe":["#minify"],"ingest":"#feed","recipe":"r",
		"tag":"g","url":"https://example.com/f","title":"T"}]}`
	if err := (&ImportAllCmd{in: strings.NewReader(in)}).Run(); err != nil {
		t.Fatalf("store import: %v", err)
	}
	out := captureCmdStdout(t)
	if err := (&ExportAllCmd{}).Run(); err != nil {
		t.Fatalf("store export: %v", err)
	}
	var exported struct{ Feeds []jsontext.Value }
	if err := jsonx.Unmarshal(out.Bytes(), &exported); err != nil || len(exported.Feeds) != 1 {
		t.Fatalf("export = %v, %s", err, out)
	}
	feed := []string{"title", "url", "tag", "recipe", "ingest", "pipe", "secrets",
		"no_title", "expire_days", "dedup_days", "dedup_title", "check_minutes", "summarize"}
	if got := jsonMembers(t, exported.Feeds[0]); !slices.Equal(got, feed) {
		t.Errorf("export feed members = %v\nwant %v", got, feed)
	}
}

// jsonMembers lists a JSON object's member names in document order.
func jsonMembers(t *testing.T, data []byte) []string {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		t.Fatalf("not an object: %v %s", err, data)
	}
	var names []string
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name.String())
		if err := dec.SkipValue(); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// D26: `expired` is gone from every feed view — feed ls/show/edit, the admin
// rows and MCP — and srr's all-time `total_art` with it; the admin row and the
// MCP feeds carry the stored count `total` and the ★ Saved count `saved`.
//
// The structural half is the load-bearing one for the CLI: feedView's
// `expired` was omitempty and the fixture expires nothing, so the printed
// show/ls/edit JSON would omit it even if the field survived. The output half
// pins MCP, whose `total_art`/`last_id` are not omitempty.
func TestFeedViewsCarryNoExpired(t *testing.T) {
	view, list := jsonTags(reflect.TypeFor[feedView]()), jsonTags(reflect.TypeFor[feedListView]())
	for _, gone := range []string{"expired", "total_art"} {
		if view[gone] {
			t.Errorf("feedView (feed ls/show/edit, admin rows) still declares %q", gone)
		}
		if list[gone] {
			t.Errorf("feedListView (admin rows, MCP feeds) still declares %q", gone)
		}
	}
	for _, want := range []string{"total", "saved"} {
		if !list[want] {
			t.Errorf("feedListView lacks %q", want)
		}
	}

	setupFeedsTestDB(t)

	out := captureCmdStdout(t)
	if err := (&ShowCmd{ID: 0, Format: "json"}).Run(); err != nil {
		t.Fatalf("feed show: %v", err)
	}
	if err := (&LsCmd{Format: "json"}).Run(); err != nil {
		t.Fatalf("feed ls: %v", err)
	}
	fv, err := loadFeedView(0) // what `feed edit` writes to its tempfile
	if err != nil {
		t.Fatalf("loadFeedView: %v", err)
	}
	edit, err := jsonx.Marshal(fv)
	if err != nil {
		t.Fatal(err)
	}
	_, ov, err := mcpOverview(ctx, nil, struct{}{})
	if err != nil {
		t.Fatalf("mcpOverview: %v", err)
	}
	mcpJSON, err := jsonx.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{"show+ls": out.String(), "edit": string(edit), "mcp": string(mcpJSON)} {
		for _, gone := range []string{`"expired"`, `"total_art"`} {
			if strings.Contains(doc, gone) {
				t.Errorf("%s output still carries %s:\n%s", name, gone, doc)
			}
		}
	}
	for _, want := range []string{`"total":0`, `"saved":0`, `"last_id":-1`} {
		if !strings.Contains(string(mcpJSON), want) {
			t.Errorf("MCP overview lacks %s:\n%s", want, mcpJSON)
		}
	}
}
