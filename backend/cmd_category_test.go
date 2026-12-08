package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gopkg.in/yaml.v3"

	"drr/engine"
	"drr/internal/jsonx"
)

// `drr category` and its validation (D136, the categories design
// §6.2): what the verbs store and print. The engine's structure rules are
// engine/categories_test.go's; the sorter's rounds are sorter_test.go's.

func TestValidateCategory(t *testing.T) {
	long := strings.Repeat("é", 33) // 66 bytes, 33 characters
	for _, tc := range []struct {
		name, desc string
		want       string // "" = accepted
	}{
		{"ai-coding", "", ""},
		{"tv audio", "TV and audio gear", ""},
		{strings.Repeat("a", 64), strings.Repeat("é", 600), ""},
		{"", "d", "category name is required"},
		{"   ", "d", "category name is required"},
		{strings.Repeat("a", 65), "d", "longer than 64 bytes"},
		{long, "d", "longer than 64 bytes"},
		{"a/b", "d", `category name "a/b" must not contain "/"`},
		{"a\x07b", "d", "control characters"},
		{"a\nb", "d", "control characters"},
		{"ok", strings.Repeat("x", 601), "at most 600"},
		{"ok", strings.Repeat("é", 601), "at most 600"},
	} {
		err := validateCategory(tc.name, tc.desc)
		if tc.want == "" {
			if err != nil {
				t.Errorf("validateCategory(%q, %d chars) = %v, want accepted", tc.name, len(tc.desc), err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("validateCategory(%q, %d chars) = %v, want %q", tc.name, len(tc.desc), err, tc.want)
		}
	}
}

// runCategory parses args as main() would and runs the command, returning
// what it printed.
func runCategory(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out := captureCmdStdout(t)
	// parseCLI points the globals at a fresh CLI, so the data dir the test set
	// up is named again.
	store := globals.Store
	_, kctx, err := parseCLI(t, append([]string{"-o", store, "category"}, args...)...)
	if err != nil {
		return "", err
	}
	err = kctx.Run()
	return out.String(), err
}

func categoryLs(t *testing.T) []categoryLsView {
	t.Helper()
	out, err := runCategory(t, "ls", "-f", "json")
	if err != nil {
		t.Fatalf("category ls: %v", err)
	}
	var v []categoryLsView
	if err := jsonx.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("decode category ls %q: %v", out, err)
	}
	return v
}

func TestCategoryVerbsRoundTrip(t *testing.T) {
	setupTestDB(t)
	out, err := runCategory(t, "add", "science", "Research", "and", "discoveries")
	if err != nil || out != "0\n" {
		t.Fatalf("add science = %q, %v; want its id 0", out, err)
	}
	out, err = runCategory(t, "add", "--parent", "0", "space", "Rockets and telescopes")
	if err != nil || out != "1\n" {
		t.Fatalf("add space = %q, %v; want its id 1", out, err)
	}
	if _, err := runCategory(t, "add", "sport"); err != nil { // no description
		t.Fatal(err)
	}
	got := categoryLs(t)
	if len(got) != 3 || got[0].Path != "science" || got[1].Path != "science/space" || got[2].Path != "sport" {
		t.Fatalf("ls = %+v, want science, science/space, sport depth first", got)
	}
	if got[0].Description != "Research and discoveries" || got[1].Parent != 0 || got[0].Parent != engine.TopLevel {
		t.Fatalf("ls fields = %+v", got)
	}

	if _, err := runCategory(t, "set", "1", "--name", "astronomy", "--description", "Stars"); err != nil {
		t.Fatal(err)
	}
	// There is no --pos (D139): siblings are alphabetical.
	got = categoryLs(t)
	if got[0].Path != "science" || got[1].Path != "science/astronomy" || got[1].Description != "Stars" || got[2].Path != "sport" ||
		got[0].Pos != 0 || got[2].Pos != 1 {
		t.Fatalf("after set, ls = %+v", got)
	}
	_, err = runCategory(t, "set", "1")
	wantErr(t, err, "nothing to change")
	_, err = runCategory(t, "set", "1", "--name", "a/b")
	wantErr(t, err, `must not contain "/"`)
	_, err = runCategory(t, "set", "9", "--name", "x")
	wantErr(t, err, "category 9")
	_, err = runCategory(t, "add", "Sport")
	wantErr(t, err, "already exists")
	_, err = runCategory(t, "add", "--parent", "7", "x")
	wantErr(t, err, "category parent 7")

	out, err = runCategory(t, "rm", "0")
	if err != nil || out != "deleted category 0 and 0 hits\n" {
		t.Fatalf("rm = %q, %v", out, err)
	}
	if got = categoryLs(t); len(got) != 1 || got[0].Path != "sport" {
		t.Fatalf("after rm, ls = %+v, want sport alone (the subtree went too)", got)
	}
	_, err = runCategory(t, "rm", "0")
	wantErr(t, err, "category 0")
	// --pos is gone (D139): an unknown flag.
	_, err = runCategory(t, "set", "1", "--pos", "2")
	wantErr(t, err, "pos")
}

func TestCategoryRmReportsHits(t *testing.T) {
	_, br := sortFixture(t, 5, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	if _, err := newTestSorter(t, fake.srv.URL, 10).round(ctx, 0, math.MaxInt64, 10); err != nil {
		t.Fatal(err)
	}
	out, err := runCategory(t, "rm", "0")
	if br["offers"] != 0 || err != nil || out != "deleted category 0 and 5 hits\n" {
		t.Fatalf("rm = %q, %v; want 5 hits", out, err)
	}
}

// set and rm of a negative id refuse it with the words HTTP and MCP use,
// before the store is touched, and the refusal is a validation error (exit 4);
// until D145 set answered not-found and rm an untyped failure.
func TestCategorySetAndRmRefuseANegativeID(t *testing.T) {
	sortFixture(t, 0, "offers")
	for _, args := range [][]string{
		{"set", "--name", "renamed", "--", "-1"},
		{"rm", "--", "-1"},
	} {
		_, err := runCategory(t, args...)
		var br badRequest
		if err == nil || !errors.As(err, &br) || !strings.Contains(err.Error(), msgNegativeCategoryID) {
			t.Errorf("category %v: err = %v, want the negative-id refusal", args, err)
		}
	}
	if got := categoryLs(t); len(got) != 1 || got[0].Name != "offers" {
		t.Errorf("the tree changed: %+v", got)
	}
}

func TestCategorySortSortsItsRange(t *testing.T) {
	sortFixture(t, 5, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	cmd := &CategorySortCmd{Since: "1h", Categorize: testCategorizeFlags(t, fake.srv.URL)}
	out := captureCmdStdout(t)
	if err := cmd.Run(); err != nil {
		t.Fatalf("category sort: %v", err)
	}
	if out.String() != "sorted 5 articles\n" {
		t.Fatalf("printed %q", out)
	}
	wantSorted(t, 4, 3, 2, 1, 0)

	// Everything is settled now: a second run makes no call.
	before := len(fake.requests())
	out.Reset()
	if err := cmd.Run(); err != nil || out.String() != "sorted 0 articles\n" {
		t.Fatalf("second run = %q, %v", out, err)
	}
	if n := len(fake.requests()); n != before {
		t.Fatalf("second run made %d calls", n-before)
	}
}

func TestCategorySortDrainsMoreThanOneRound(t *testing.T) {
	sortFixture(t, 250, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	f := testCategorizeFlags(t, fake.srv.URL)
	cmd := &CategorySortCmd{Since: "1h", Calls: 3, Categorize: f}
	out := captureCmdStdout(t)
	if err := cmd.Run(); err != nil || out.String() != "sorted 250 articles\n" {
		t.Fatalf("category sort = %q, %v; want all 250", out, err)
	}
	if n := len(fake.requests()); n != 3 {
		t.Fatalf("%d calls, want 3 batches", n)
	}
	// --calls below the minimum is refused, with no call.
	err := (&CategorySortCmd{Since: "1h", Calls: 2, Categorize: f}).Run()
	wantErr(t, err, "--calls 2")
}

// seedSortStates gives the fixture's articles 4, 1 and 0 the verdict
// "offers", makes 3 unsortable (three misses) and 2 pending (one miss),
// all under the current tree.
func seedSortStates(t *testing.T, offers int64) {
	t.Helper()
	tv := treeVersion(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		vs := []engine.SortVerdict{{ID: 4, Categories: []int64{offers}}, {ID: 1, Categories: []int64{offers}}, {ID: 0, Categories: []int64{offers}}}
		if _, stale, err := db.Tx().ApplySorts(ctx, tv, vs); err != nil || stale {
			return fmt.Errorf("apply: stale %v, %w", stale, err)
		}
		for _, ids := range [][]int64{{3, 2}, {3}, {3}} {
			if _, _, stale, err := db.Tx().RecordMisses(ctx, tv, ids, nil, nil); err != nil || stale {
				return fmt.Errorf("misses: stale %v, %w", stale, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows := sortRows(t)
	want := map[int64]sortRow{4: {tv, 1, 0}, 3: {tv, 2, 3}, 2: {tv, 0, 1}, 1: {tv, 1, 0}, 0: {tv, 1, 0}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("seeded sorts rows = %v, want %v", rows, want)
	}
}

// Without --again a range run sends only the articles not settled under the
// current tree (here the pending one); with it every article in the range is
// sent once, whatever its sorting says, and gets a fresh verdict under the
// current tree, the unsortable one included (the categories design §4 and §5.4,
// D136).
func TestCategorySortAgainResortsTheRange(t *testing.T) {
	_, br := sortFixture(t, 5, "offers", "misc")
	seedSortStates(t, br["offers"])
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("misc")))
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	if err := (&CategorySortCmd{Since: "1h", Categorize: f}).Run(); err != nil || out.String() != "sorted 1 articles\n" {
		t.Fatalf("category sort = %q, %v; want the pending article alone", out, err)
	}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, [][]int64{{2}}) {
		t.Fatalf("without --again: batches = %v, want only the pending article", got)
	}
	hits := catHits(t)
	if r := sortRows(t)[3]; r.state != 2 || len(hits[3]) != 0 || !slices.Equal(hits[4], []int64{br["offers"]}) {
		t.Fatalf("without --again: unsortable 3 = %+v with hits %v, sorted 4's hits %v; want them as they were", r, hits[3], hits[4])
	}

	before := len(fake.requests())
	out.Reset()
	if err := (&CategorySortCmd{Since: "1h", Again: true, Categorize: f}).Run(); err != nil || out.String() != "sorted 5 articles\n" {
		t.Fatalf("category sort --again = %q, %v; want all 5 re-sorted", out, err)
	}
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{desc(4, 0)}) {
		t.Fatalf("--again: batches = %v, want every article once", got)
	}
	tv := treeVersion(t)
	for id, r := range sortRows(t) {
		if r != (sortRow{tv: tv, state: 1}) {
			t.Errorf("article %d after --again: %+v, want sorted under the current tree %d", id, r, tv)
		}
	}
	for id := range int64(5) {
		if got := catHits(t)[id]; !slices.Equal(got, []int64{br["misc"]}) {
			t.Errorf("article %d after --again: hits %v, want the fresh verdict misc", id, got)
		}
	}
	if n := unsortableCount(t); n != 0 {
		t.Errorf("unsortable after --again = %d, want 0", n)
	}
}

// --again gives every article of its range SortMissLimit chances in the run,
// counted from zero, whatever it held before (D136): an article
// left out of an answer is sent again, as in any run, until it is sorted or
// reaches the limit. 3 was unsortable (three misses): left out twice and then
// answered, it is sorted. 2 was pending (one miss): left out every time, it
// is sent three times and ends unsortable. The run ends either way.
func TestCategorySortAgainGivesEachArticleFreshChances(t *testing.T) {
	_, br := sortFixture(t, 5, "offers", "misc")
	seedSortStates(t, br["offers"])
	var mu sync.Mutex
	sends := map[int64]int{}
	fake := newFakeMessages(t, sortAnswer(t, func(a sortArticle) []string {
		mu.Lock()
		defer mu.Unlock()
		sends[a.ID]++
		switch {
		case a.ID == 2, a.ID == 3 && sends[a.ID] <= 2:
			return nil // left out of the answer
		}
		return []string{"misc"}
	}))
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	if err := (&CategorySortCmd{Since: "1h", Again: true, Categorize: f}).Run(); err != nil || out.String() != "sorted 4 articles\n" {
		t.Fatalf("category sort --again = %q, %v; want 4, 3 among them", out, err)
	}
	if got, want := sentBatches(t, fake), [][]int64{desc(4, 0), {3, 2}, {3, 2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want %v: the missed articles sent again until settled", got, want)
	}
	tv := treeVersion(t)
	rows, hits := sortRows(t), catHits(t)
	if rows[3] != (sortRow{tv, 1, 0}) || !slices.Equal(hits[3], []int64{br["misc"]}) {
		t.Errorf("article 3: %+v with hits %v, want sorted into misc on its third try", rows[3], hits[3])
	}
	if rows[2] != (sortRow{tv, 2, engine.SortMissLimit}) || len(hits[2]) != 0 {
		t.Errorf("article 2: %+v with hits %v, want unsortable after %d misses of this run", rows[2], hits[2], engine.SortMissLimit)
	}
	if n := unsortableCount(t); n != 1 {
		t.Errorf("unsortable = %d, want 1", n)
	}
}

// --again over more articles than a round's budget: the rounds go down the
// range, each article is sent exactly once, and the command ends
// (D136).
func TestCategorySortAgainSendsEachArticleOnce(t *testing.T) {
	sortFixture(t, 350, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Categorize: f}).Run(); err != nil || out.String() != "sorted 350 articles\n" {
		t.Fatalf("category sort = %q, %v", out, err)
	}
	before := len(fake.requests())
	out.Reset()
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Again: true, Categorize: f}).Run(); err != nil || out.String() != "sorted 350 articles\n" {
		t.Fatalf("category sort --again = %q, %v; want all 350 re-sorted", out, err)
	}
	got := sentBatches(t, fake)[before:]
	want := [][]int64{desc(349, 250), desc(249, 150), desc(149, 50), desc(49, 0)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("--again: %d batches, want %d of every article once, newest first", len(got), len(want))
	}
}

// An again run carries what a budget-cut isolation left, as any run does,
// though the carried articles were sorted before it: the next round goes on
// with them and the run ends only once they have fresh verdicts too
// (D136).
func TestCategorySortAgainFinishesWhatItCarries(t *testing.T) {
	_, br := sortFixture(t, 8, "offers", "misc")
	var again atomic.Bool
	first := sortAnswer(t, everyArticle("offers"))
	// Under --again, a batch of more than two articles holding 7 is refused.
	refuse := refusing(t, []int64{7}, "misc")
	resort := sortAnswer(t, everyArticle("misc"))
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		switch {
		case !again.Load():
			first(w, r)
		case len(requestBatch(t, body)) > 2:
			refuse(w, r)
		default:
			resort(w, r)
		}
	})
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	if err := (&CategorySortCmd{Since: "1h", Categorize: f}).Run(); err != nil || out.String() != "sorted 8 articles\n" {
		t.Fatalf("category sort = %q, %v", out, err)
	}
	again.Store(true)
	before := len(fake.requests())
	out.Reset()
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Again: true, Categorize: f}).Run(); err != nil || out.String() != "sorted 8 articles\n" {
		t.Fatalf("category sort --again = %q, %v; want all 8 re-sorted", out, err)
	}
	// The batch fails, its good half is sorted and the budget leaves the
	// failing half for a second round, which splits it.
	want := [][]int64{desc(7, 0), desc(7, 4), desc(3, 0), {7, 6}, {5, 4}}
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("--again: batches = %v, want %v", got, want)
	}
	for id := range int64(8) {
		if got := catHits(t)[id]; !slices.Equal(got, []int64{br["misc"]}) {
			t.Errorf("article %d after --again: hits %v, want the fresh verdict misc", id, got)
		}
	}
}

// unsortableCount is the store's count of unsortable articles.
func unsortableCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		n, err = db.Tx().UnsortableCount(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCategorySortRangeBounds(t *testing.T) {
	sortFixture(t, 3, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	// Every article was fetched now, after --until.
	if err := (&CategorySortCmd{Since: "2h", Until: "1h", Categorize: f}).Run(); err != nil || out.String() != "sorted 0 articles\n" {
		t.Fatalf("a range before the articles = %q, %v", out, err)
	}
	// An empty window (--until before --since) is refused.
	out.Reset()
	if err := (&CategorySortCmd{Since: "1h", Until: "2h", Categorize: f}).Run(); err == nil {
		t.Fatal("an empty window must be refused")
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d calls for empty ranges", n)
	}
	err := (&CategorySortCmd{Since: "nonsense", Categorize: f}).Run()
	wantErr(t, err, "--since")
}

func TestCategorySortNeedsAKeyFile(t *testing.T) {
	sortFixture(t, 1, "offers")
	err := (&CategorySortCmd{Since: "1h"}).Run()
	wantErr(t, err, "--categorize-key-file")
	_, err = runCategory(t, "sort", "--since", "1h")
	wantErr(t, err, "--categorize-key-file")
	// --again parses, and needs the key file too.
	_, err = runCategory(t, "sort", "--since", "1h", "--again")
	wantErr(t, err, "--categorize-key-file")
}

func TestCategorySortStopsOnAFailedRound(t *testing.T) {
	sortFixture(t, 3, "offers")
	fake := newFakeMessages(t, refusing(t, []int64{0, 1, 2}, "offers"))
	out := captureCmdStdout(t)
	err := (&CategorySortCmd{Since: "1h", Categorize: testCategorizeFlags(t, fake.srv.URL)}).Run()
	if err == nil {
		t.Fatalf("a round that failed must fail the command; printed %q", out)
	}
	if !strings.Contains(out.String(), "sorted 0 articles") {
		t.Fatalf("printed %q", out)
	}
}

func TestConfigPrintsTheCategorizeFlagsNotTheKey(t *testing.T) {
	setupTestDB(t)
	keyFile := writeTokenFile(t, testAPIKey+"\n", 0o600)
	cmd := &ConfigCmd{Categorize: categorizeFlags{CategorizeKeyFile: keyFile, CategorizeModel: "claude-haiku-5-5", CategorizeEffort: "low", CategorizeCalls: 10}}
	out := captureStdout(t, func() {
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"categorize-key-file: " + keyFile, "categorize-model: claude-haiku-5-5", "categorize-calls: 10"} {
		if !strings.Contains(out, want) {
			t.Errorf("drr config lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, testAPIKey) {
		t.Errorf("drr config printed the key:\n%s", out)
	}
	cmd.Key = "categorize-model"
	if out := captureStdout(t, func() { _ = cmd.Run() }); out != "claude-haiku-5-5\n" {
		t.Errorf("config categorize-model = %q", out)
	}
}

// D189: --tier takes a name on add and set; ls shows it after
// closed, and "none" clears it.
func TestCategoryTierFlag(t *testing.T) {
	setupTestDB(t)
	if _, err := runCategory(t, "add", "deals", "--tier", "maybe"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCategory(t, "add", "news", "--tier", "none"); err != nil {
		t.Fatal(err)
	}
	got := categoryLs(t)
	if len(got) != 2 || got[0].Tier == nil || *got[0].Tier != "maybe" || got[1].Tier != nil {
		t.Fatalf("ls = %+v", got)
	}
	if _, err := runCategory(t, "set", "0", "--closed", "--tier", "skip"); err != nil {
		t.Fatal(err)
	}
	if got = categoryLs(t); got[0].Tier == nil || *got[0].Tier != "skip" {
		t.Fatalf("tier 0 (skip) is a value: %+v", got[0])
	}
	out, err := runCategory(t, "ls")
	if err != nil || !strings.Contains(out, `"closed":true`) || !strings.Contains(out, `"tier":"skip"`) {
		t.Fatalf("ls text = %q, %v", out, err)
	}
	_, err = runCategory(t, "set", "0", "--tier", "urgent")
	wantErr(t, err, "tier must be skip, maybe, read, must or none")
	if _, err := runCategory(t, "set", "0", "--tier", "none"); err != nil {
		t.Fatal(err)
	}
	if got = categoryLs(t); got[0].Tier != nil {
		t.Fatalf("after none, tier = %v", *got[0].Tier)
	}
}

// D189: `drr category ls` prints the relevance line on stderr,
// after its document, in every format; stdout stays the bare document.
func TestCategoryLsRelevanceLine(t *testing.T) {
	sortFixture(t, 4, "science")
	errOut := captureCmdStderr(t)
	ls := func(format string) string {
		t.Helper()
		errOut.Reset()
		out, err := runCategory(t, "ls", "-f", format)
		if err != nil {
			t.Fatalf("category ls -f %s: %v", format, err)
		}
		var v []categoryLsView
		if format == "json" {
			err = jsonx.Unmarshal([]byte(out), &v)
		} else {
			err = yaml.Unmarshal([]byte(out), &v)
		}
		if err != nil || len(v) != 1 || v[0].Name != "science" {
			t.Fatalf("ls -f %s stdout = %q (%v), want the one-branch document", format, out, err)
		}
		return errOut.String()
	}
	want := func(line string) {
		t.Helper()
		for _, f := range []string{"json", "yaml"} {
			if got := ls(f); got != line+"\n" {
				t.Fatalf("ls -f %s stderr = %q, want %q", f, got, line+"\n")
			}
		}
	}
	want("relevance: no profile")
	if _, err := runCategory(t, "profile", "set", "I", "follow", "example", "things."); err != nil {
		t.Fatal(err)
	}
	want("relevance: 4 unscored") // nothing scored: the unscored count alone
	other, conn := lockConn(t)
	for id, tier := range map[int]any{0: 0, 1: 3, 2: 3} {
		if _, err := conn.ExecContext(ctx, `UPDATE articles SET tier = ? WHERE id = ?`, tier, id); err != nil {
			t.Fatal(err)
		}
	}
	want("relevance: must 67 % · read 0 % · maybe 0 % · skip 33 % · 1 unscored")
	if _, err := conn.ExecContext(ctx, `UPDATE articles SET tier = 2 WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	other.Close()
	want("relevance: must 50 % · read 25 % · maybe 0 % · skip 25 %") // no unscored: no tail
}

func TestCategoryProfileCmd(t *testing.T) {
	setupTestDB(t)
	out, err := runCategory(t, "profile")
	if err != nil || out != "(none)\n" {
		t.Fatalf("profile = %q, %v; want (none)", out, err)
	}
	if _, err := runCategory(t, "profile", "set", "I", "follow", "Go."); err != nil {
		t.Fatal(err)
	}
	if out, err = runCategory(t, "profile"); err != nil || out != "I follow Go.\n" {
		t.Fatalf("profile = %q, %v", out, err)
	}
	file := filepath.Join(t.TempDir(), "p.txt")
	if err := os.WriteFile(file, []byte("From a file.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCategory(t, "profile", "set", "--file", file); err != nil {
		t.Fatal(err)
	}
	if out, _ = runCategory(t, "profile"); out != "From a file.\n" {
		t.Fatalf("profile = %q", out)
	}
	_, err = runCategory(t, "profile", "set", strings.Repeat("x", 2001))
	wantErr(t, err, "profile is over 2000 characters")
	_, err = runCategory(t, "profile", "set")
	wantErr(t, err, "give the profile text")
	if _, err := runCategory(t, "profile", "--clear"); err != nil {
		t.Fatal(err)
	}
	if out, _ = runCategory(t, "profile"); out != "(none)\n" {
		t.Fatalf("after --clear, profile = %q", out)
	}
}
