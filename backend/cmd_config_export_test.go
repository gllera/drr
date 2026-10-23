package main

import (
	"slices"
	"strings"
	"testing"
)

// The whole point of these verbs: OPML drops everything but title+url, so a
// restore from it silently fetches the wrong content. Configure a store with
// every writable field set, export it, import into a FRESH store, and require
// the configuration to come back identical.
func TestConfigExportImportRoundTrip(t *testing.T) {
	setupEmptyDB(t)
	mustRun := func(c interface{ Run() error }) {
		t.Helper()
		if err := c.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	// The secret-scope grants (SEC5) ride BOTH halves of the split — a recipe's
	// and a feed-level override — because they are fail-closed: no grant means
	// no drr.yaml secret reaches the feed's external ingest/pipe commands. A
	// restore that drops the field therefore raises no error at all; it just
	// revokes every credential and the next fetch cycle quietly stops
	// authenticating. That is the one loss this round trip must not tolerate.
	mustRun(&RecipeSetCmd{Name: "read", Pipe: []string{"#readability", "#default"}, Secrets: []string{"telegram"}})
	mustRun(&DedupCmd{Days: new(45)})
	mustRun(&AddCmd{
		Title: "Alpha", URL: "https://a.example.com/feed",
		Tag: "news", Recipe: "read",
		Ingest: "#feed", Pipe: []string{"#minify"}, Secrets: []string{"telegram"},
		Expire: 30, DedupDays: 7, DedupTitle: true, CheckMinutes: 360,
	})
	mustRun(&AddCmd{Title: "Beta", URL: "https://b.example.com/feed"})

	out := captureCmdStdout(t)
	mustRun(&ExportAllCmd{})
	doc := out.String()
	for _, want := range []string{
		`"dedup_days": 45`, `"recipe": "read"`, `"#readability"`, `"expire_days": 30`,
		`"dedup_title": true`, `"check_minutes": 360`, `"tag": "news"`, `"telegram"`,
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("export missing %s:\n%s", want, doc)
		}
	}
	// Counted, not Contains: the recipe half and the feed half each emit their
	// own "secrets" key, so a bare Contains would still pass with one of the
	// two projections dropped — exactly the half-loss this pins.
	if n := strings.Count(doc, `"secrets"`); n != 2 {
		t.Fatalf("export carries %d secret grant(s), want 2 (recipe read's and Alpha's):\n%s", n, doc)
	}
	// Fetch state is bookkeeping, not config — it must NOT ride along.
	for _, never := range []string{`"wm"`, `"etag"`, `"add_idx"`, `"expired"`, `"content_bytes"`, `"out"`} {
		if strings.Contains(doc, never) {
			t.Errorf("export leaked fetch state %s", never)
		}
	}

	// Restore into a fresh store and compare the configuration.
	setupEmptyDB(t)
	if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
		t.Fatalf("ImportAllCmd: %v", err)
	}
	db := reopenDB(t)

	if db.DedupDays() != 45 {
		t.Errorf("store dedup default = %d, want 45", db.DedupDays())
	}
	if r := db.Recipes()["read"]; len(r.Pipe) != 2 || r.Pipe[0] != "#readability" ||
		!slices.Equal(r.Secrets, []string{"telegram"}) {
		t.Errorf("recipe read = %+v, want the exported pipe and secret grant", r)
	}
	var alpha *Feed
	alphaID := -1
	for id, ch := range db.Feeds() {
		if ch.URL == "https://a.example.com/feed" {
			alpha, alphaID = ch, id
		}
	}
	if alpha == nil {
		t.Fatal("Alpha not restored")
	}
	if alpha.Title != "Alpha" || alpha.Tag != "news" || alpha.Recipe != "read" ||
		alpha.Ingest != "#feed" || len(alpha.Pipe) != 1 || alpha.Pipe[0] != "#minify" ||
		alpha.ExpireDays != 30 || alpha.DedupDays != 7 || !alpha.DedupTitle || alpha.CheckMinutes != 360 {
		t.Errorf("Alpha restored lossily: %+v", alpha)
	}
	// Called out separately from the field sweep above: a missing grant is the
	// one lossy restore that stays silent at every layer (fail-closed ⇒ the
	// feed's external commands simply see no credentials).
	if !slices.Equal(alpha.Secrets, []string{"telegram"}) {
		t.Errorf("Alpha secret grant = %v, want [telegram] — a restore must not revoke credentials", alpha.Secrets)
	}

	// Idempotent: importing the same document again updates in place (matched
	// by url) instead of duplicating the feeds. Revoking Alpha's grant first
	// aims that same re-import at the UPDATE branch (writeConfig, the
	// full-replace path a restore onto a LIVE store takes) with a field whose
	// stored value differs from the document's — without that difference,
	// "carries the grant across" and "leaves the field untouched" look
	// identical, and a restore reporting "1 updated" while the feed stays
	// revoked would pass.
	before := len(db.Feeds())
	mustRun(&UpdCmd{ID: alphaID, Secrets: []string{""}}) // lone --secrets "" clears
	if revoked := reopenDB(t).Feeds()[alphaID]; revoked == nil || len(revoked.Secrets) != 0 {
		t.Fatalf("setup: revoke left Alpha as %+v, want its secret grant cleared", revoked)
	}
	if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
		t.Fatalf("second import: %v", err)
	}
	db2 := reopenDB(t)
	if len(db2.Feeds()) != before {
		t.Errorf("re-import changed feed count %d → %d, want idempotent", before, len(db2.Feeds()))
	}
	alpha2 := db2.Feeds()[alphaID]
	if alpha2 == nil {
		t.Fatalf("Alpha (id %d) missing after the re-import", alphaID)
	}
	if !slices.Equal(alpha2.Secrets, []string{"telegram"}) {
		t.Errorf("re-import left Alpha's secret grant %v, want [telegram] restored", alpha2.Secrets)
	}
}

// A document that fails validation must leave the store completely untouched —
// the whole import is staged behind the validation pass.
func TestConfigImportRejectsInvalidDocumentAtomically(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "Keep", URL: "https://keep.example.com/feed"}).Run(); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, doc, want string }{
		{"unknown recipe", `{"version":1,"feeds":[{"title":"X","url":"https://x.example.com/f","recipe":"nope"}]}`, "recipe"},
		{"bad url", `{"version":1,"feeds":[{"title":"X","url":"not-a-url"}]}`, "invalid url"},
		{"duplicate url", `{"version":1,"feeds":[{"title":"X","url":"https://x.example.com/f"},{"title":"Y","url":"https://x.example.com/f"}]}`, "duplicate"},
		{"negative store dedup", `{"version":1,"dedup_days":-1,"feeds":[]}`, "dedup_days"},
		{"future version", `{"version":99,"feeds":[]}`, "newer than this drr"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := (&ImportAllCmd{in: strings.NewReader(c.doc)}).Run()
			if err == nil {
				t.Fatal("import accepted an invalid document")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want it to mention %q", err, c.want)
			}
			if n := len(reopenDB(t).Feeds()); n != 1 {
				t.Errorf("store mutated by a rejected import: %d feeds, want 1", n)
			}
		})
	}
}

// An srr export may carry syndication slots ("out"). drr has no syndication:
// the import keeps everything else, ignores the slots with exactly one
// warning, and a re-export never writes the member.
func TestConfigImportIgnoresOutWithWarning(t *testing.T) {
	setupEmptyDB(t)
	logs := captureLogs(t)
	captureCmdStdout(t)
	doc := `{"version":1,"out":[{"name":"news","format":"rss","tags":["news"],"limit":20}],` +
		`"feeds":[{"title":"A","url":"https://a.example.com/feed","tag":"news"}]}`
	if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
		t.Fatalf("import of an srr export carrying out: %v", err)
	}
	if n := strings.Count(logs.String(), "syndication"); n != 1 {
		t.Errorf("syndication warnings = %d, want exactly 1:\n%s", n, logs)
	}
	if n := len(reopenDB(t).Feeds()); n != 1 {
		t.Fatalf("feeds after import = %d, want 1", n)
	}
	out := captureCmdStdout(t)
	if err := (&ExportAllCmd{}).Run(); err != nil {
		t.Fatalf("export: %v", err)
	}
	if strings.Contains(out.String(), `"out"`) {
		t.Errorf("re-export carries an out member:\n%s", out)
	}
	// An absent, null or empty out member is not a warning.
	for _, empty := range []string{``, `"out":null,`, `"out":[],`} {
		logs.Reset()
		d := `{"version":1,` + empty + `"feeds":[]}`
		if err := (&ImportAllCmd{in: strings.NewReader(d)}).Run(); err != nil {
			t.Fatalf("import %s: %v", d, err)
		}
		if strings.Contains(logs.String(), "syndication") {
			t.Errorf("import %s warned: %s", d, logs)
		}
	}
}
