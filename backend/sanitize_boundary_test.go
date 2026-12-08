package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The sanitizer boundary's rule on one stored pipe (D115): what a feed
// stores should have passed #sanitize, and no external step should run after
// it. #default stands for the inherited pipe, which is judged on its own.
func TestSanitizeGap(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pipe      []string
		isDefault bool
		want      string // a substring of the reason; "" = the pipe keeps the boundary
	}{
		{"an empty override inherits", nil, false, ""},
		{"an empty default recipe runs no pipeline", nil, true, "no pipe"},
		{"the seeded default", []string{"#sanitize", "#minify"}, true, ""},
		{"#minify alone", []string{"#minify"}, false, "no #sanitize"},
		{"a recipe replacing the default's pipe", []string{"#readability"}, false, "no #sanitize"},
		{"#default alone", []string{"#default"}, false, ""},
		{"a built-in before #default", []string{"#readability", "#default"}, false, ""},
		{"a built-in after #default", []string{"#default", "#selfhost"}, false, ""},
		{"an external step before #sanitize", []string{"jq .", "#sanitize"}, false, ""},
		{"an external step after #sanitize", []string{"#sanitize", "#minify", "jq ."}, true, `"jq ." runs after #sanitize`},
		{"an external step after #default", []string{"#default", "my-mod --x"}, false, `"my-mod --x" runs after #default`},
		{"sanitized again after the external step", []string{"#sanitize", "jq .", "#sanitize"}, false, ""},
		// #readability replaces the content with the page it fetches: after
		// #sanitize, that page is stored as fetched.
		{"#readability after #default", []string{"#default", "#readability"}, false, "#readability runs after #default"},
		// #ai's card is the model's words over the post (D140).
		{"#ai after #default", []string{"#default", "#ai name=x"}, false, "#ai runs after #default"},
		{"#ai after #sanitize, then sanitized", []string{"#sanitize", "#ai name=x", "#sanitize"}, false, ""},
		{"#readability after #sanitize, then sanitized", []string{"#sanitize", "#readability", "#sanitize"}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeGap(tc.pipe, tc.isDefault)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("sanitizeGap(%q) = %q, want none", tc.pipe, got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("sanitizeGap(%q) = %q, want it to name %q", tc.pipe, got, tc.want)
			}
		})
	}
}

// The rule for a post-sanitize step: WARN, never refuse. The browser suite's
// attack corpus adds a `-p "#minify"` feed so the reader's own sanitizer meets
// raw markup, and a post-sanitize external step is a legitimate pipe.
func TestValidatePipeAcceptsSanitizerGaps(t *testing.T) {
	for _, tc := range []struct {
		pipe         []string
		allowDefault bool
	}{
		{[]string{"#minify"}, true},
		{[]string{"#sanitize", "jq ."}, true},
		{[]string{"#default", "jq ."}, true},
		{[]string{"#minify"}, false},
		{nil, false},
	} {
		if err := validatePipe(tc.pipe, tc.allowDefault); err != nil {
			t.Errorf("validatePipe(%q, %v) = %v, want nil: a gap is a warning", tc.pipe, tc.allowDefault, err)
		}
	}
}

func countGapWarnings(logs string) int {
	return strings.Count(logs, sanitizeGapMsg)
}

// A write that stores a pipe leaving the boundary open logs ONE warning, and
// stores the pipe: the recipe axis (`recipe set`, the default recipe's empty
// pipe included) and the feed axis through the two-phase save, whose
// pre-flight check runs before the write scope's.
func TestWriteWarnsOnceOnASanitizerGap(t *testing.T) {
	setupEmptyDB(t)
	logs := captureLogs(t)
	mustRun := func(c interface{ Run() error }) {
		t.Helper()
		if err := c.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}

	mustRun(&RecipeSetCmd{Name: "clean", Pipe: []string{"#readability", "#default"}})
	mustRun(&AddCmd{Title: "Clean", URL: "https://clean.example.com/feed"})
	if n := countGapWarnings(logs.String()); n != 0 {
		t.Fatalf("clean writes logged %d gap warnings:\n%s", n, logs)
	}

	mustRun(&RecipeSetCmd{Name: "tail", Pipe: []string{"#default", "jq ."}})
	if got := logs.String(); countGapWarnings(got) != 1 || !strings.Contains(got, "recipe=tail") || !strings.Contains(got, "level=WARN") {
		t.Fatalf("recipe set of a post-sanitize external step: want one WARN naming the recipe, got:\n%s", got)
	}
	logs.Reset()

	mustRun(&AddCmd{Title: "Raw", URL: "https://raw.example.com/feed", Pipe: []string{"#minify"}})
	if got := logs.String(); countGapWarnings(got) != 1 || !strings.Contains(got, "https://raw.example.com/feed") {
		t.Fatalf("feed add -p #minify: want one WARN naming the feed, got:\n%s", got)
	}
	logs.Reset()

	mustRun(&RecipeSetCmd{Name: defaultRecipeName})
	if got := logs.String(); countGapWarnings(got) != 1 || !strings.Contains(got, "recipe=default") {
		t.Fatalf("recipe set default with no pipe: want one WARN, got:\n%s", got)
	}

	if got := reopenDB(t).Recipes()["tail"].Pipe; len(got) != 2 {
		t.Errorf("recipe tail's pipe = %q, want it stored", got)
	}
	if raw := feedTitled(t, "Raw"); len(raw.Pipe) != 1 || raw.Pipe[0] != "#minify" {
		t.Errorf("feed Raw's pipe = %q, want it stored as [#minify]", raw.Pipe)
	}
}

// The warning is said at the write that stores the pipe, so a write that
// stores nothing says nothing: a remote recipe set or feed save refused for a
// new command (D114), and a store import whose document fails a later
// check, warn about no pipe.
func TestRefusedWriteWarnsNothing(t *testing.T) {
	setupEmptyDB(t)
	logs := captureLogs(t)
	remote := withRemoteCaller(context.Background())
	if err := withDBCtx(remote, true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, "tail", "", []string{"#default", "jq ."}, nil)
	}); err == nil {
		t.Fatal("a remote recipe set stored a new command")
	}
	if err := withDBCtx(remote, true, func(ctx context.Context, db *DB) error {
		_, err := upsertView(ctx, db, nil, &feedView{Title: "Raw", URL: "https://raw.example.com/feed", Pipe: []string{"jq ."}})
		return err
	}); err == nil {
		t.Fatal("a remote feed save stored a new command")
	}
	doc := &configDoc{
		Version: configExportVersion,
		Recipes: map[string]Recipe{"tail": {Pipe: []string{"#default", "jq ."}}},
		Feeds:   []docFeed{{feedConfig: feedConfig{Title: "Bad", URL: "not-a-url"}}},
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) }); err == nil {
		t.Fatal("an import with an invalid feed applied")
	}
	if n := countGapWarnings(logs.String()); n != 0 {
		t.Errorf("writes that stored nothing logged %d gap warnings:\n%s", n, logs)
	}
}

// feedTitled is the stored feed with this title; the test fails without one.
func feedTitled(t *testing.T, title string) *Feed {
	t.Helper()
	for _, ch := range reopenDB(t).Feeds() {
		if ch.Title == title {
			return ch
		}
	}
	t.Fatalf("no stored feed titled %q", title)
	return nil
}

// At load — the fetch cycle's snapshot, which reads the pipes it is about to
// run — each stored pipe that leaves the boundary open warns once per
// process, so the --interval loop does not repeat it every cycle; a pipe
// edited to another violating one is a new pipe and warns again.
func TestFetchSnapshotWarnsOncePerStoredSanitizerGap(t *testing.T) {
	setupEmptyDB(t)
	if err := (&RecipeSetCmd{Name: "tail", Pipe: []string{"#default", "jq ."}}).Run(); err != nil {
		t.Fatal(err)
	}
	if err := (&AddCmd{Title: "Raw", URL: "https://raw.example.com/feed", Pipe: []string{"#minify"}}).Run(); err != nil {
		t.Fatal(err)
	}
	if err := (&AddCmd{Title: "Clean", URL: "https://clean.example.com/feed"}).Run(); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	o := &FetchCmd{}
	now := time.Now().UTC().Unix()

	for range 3 {
		if _, err := o.snapshot(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	got := logs.String()
	if n := countGapWarnings(got); n != 2 {
		t.Fatalf("three snapshots logged %d gap warnings, want 2 (recipe tail, feed Raw, once each):\n%s", n, got)
	}
	if !strings.Contains(got, "recipe=tail") || !strings.Contains(got, "feed.title=Raw") {
		t.Fatalf("the load warnings do not name recipe tail and feed Raw:\n%s", got)
	}

	if err := (&UpdCmd{ID: feedTitled(t, "Raw").id, Pipe: []string{"#unlazy"}}).Run(); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if _, err := o.snapshot(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); countGapWarnings(got) != 1 || !strings.Contains(got, "feed.title=Raw") {
		t.Fatalf("after the pipe changed to [#unlazy]: want one load warning for feed Raw, got:\n%s", got)
	}
}

// D140: a stored pipe `#ai name=x` with no later #sanitize gets D115's
// WARN at write.
func TestSanitizeGapWarnsForAI(t *testing.T) {
	setupEmptyDB(t)
	logs := captureLogs(t)
	if err := transformSet(t, "x", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	if err := (&RecipeSetCmd{Name: "r", Pipe: []string{"#sanitize", "#ai name=x"}}).Run(); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); countGapWarnings(got) != 1 || !strings.Contains(got, "#ai") {
		t.Fatalf("want one WARN naming #ai, got:\n%s", got)
	}
}

// #ai fetches no page: its reason says what it writes is stored unsanitized,
// while #readability's stays about the page it fetches (D218).
func TestSanitizeGapReasonByStep(t *testing.T) {
	got := sanitizeGap([]string{"#sanitize", "#ai name=x"}, false)
	if want := "#ai runs after #sanitize, so what it writes is stored unsanitized"; got != want {
		t.Errorf("#ai: sanitizeGap = %q, want %q", got, want)
	}
	got = sanitizeGap([]string{"#sanitize", "#readability"}, false)
	if want := "#readability runs after #sanitize, so the page it fetches is stored unsanitized"; got != want {
		t.Errorf("#readability: sanitizeGap = %q, want %q", got, want)
	}
}
