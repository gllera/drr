package trace

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"drr/mod"
)

func openW(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(context.Background(), dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func rec(feed int, at int64, bodies ...string) *Recording {
	r := &Recording{Feed: feed, At: at, Version: "v1", URL: "https://example.com/feed", Ingest: "#feed",
		Pipe: []string{"#default"}, Lang: "en"}
	for _, b := range bodies {
		r.Inputs = append(r.Inputs, Input{Kind: "http", Key: "GET https://example.com/" + b, Meta: map[string]any{"status": float64(200)}, Body: []byte(b)})
	}
	return r
}

func item(guid uint32, until int64, why string) ItemRec {
	return ItemRec{GUID: guid, Title: "t", Link: "https://example.com/a", Item: []byte(`{"id":1}`),
		Notes: []mod.Note{}, Hash: "h", Why: why, Until: until}
}

// write stores r and fails the test on an error.
func write(t *testing.T, s *Store, r *Recording) int64 {
	t.Helper()
	id, err := s.Write(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func get(t *testing.T, s *Store, id int64) *Recording {
	t.Helper()
	r, err := s.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func count(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWriteAndGet(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(7, 1000, "same", "same")
	r.Items = []ItemRec{item(5, 2000, "")}
	r.Items[0].Notes = []mod.Note{{Step: "#readability", Kind: "excerpt", Reason: "short"}}
	r.Items[0].Report = []byte("report")
	cov := 0.5
	r.Items[0].Coverage = &cov
	id := write(t, s, r)
	// the two inputs share one body; the item and the report add two blobs
	if n := count(t, s, "blobs"); n != 3 {
		t.Fatalf("blobs = %d, want 3", n)
	}
	got := get(t, s, id)
	if len(got.Inputs) != 2 || !bytes.Equal(got.Inputs[0].Body, []byte("same")) || !bytes.Equal(got.Inputs[1].Body, []byte("same")) {
		t.Fatalf("inputs = %+v", got.Inputs)
	}
	if got.Feed != 7 || got.At != 1000 || got.Pipe[0] != "#default" || got.Inputs[0].Meta["status"] != float64(200) {
		t.Fatalf("recording = %+v", got)
	}
	it := got.Items[0]
	if string(it.Item) != `{"id":1}` || string(it.Report) != "report" || *it.Coverage != 0.5 || it.Notes[0].Kind != "excerpt" {
		t.Fatalf("item = %+v", it)
	}
	if _, err := s.Get(ctx, id+100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing = %v", err)
	}
	if feed, err := s.FeedOf(ctx, id); err != nil || feed != 7 {
		t.Fatalf("FeedOf = %d, %v; want 7", feed, err)
	}
	if _, err := s.FeedOf(ctx, id+100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FeedOf missing = %v", err)
	}
}

func TestAddReference(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 10, "feed")
	r.Items = []ItemRec{item(9, 100, "sample")}
	id := write(t, s, r)
	cov := 0.9
	if err := s.AddReference(ctx, id, 9, Input{Key: "GET https://example.com/page", Body: []byte("page")}, &cov, []byte("rep")); err != nil {
		t.Fatal(err)
	}
	got := get(t, s, id)
	if len(got.Inputs) != 2 || got.Inputs[1].Kind != "reference" || got.Inputs[1].GUID != 9 || string(got.Inputs[1].Body) != "page" {
		t.Fatalf("inputs = %+v", got.Inputs)
	}
	rows, err := s.CoverageSince(ctx, 1, 0)
	if err != nil || len(rows) != 0 {
		t.Fatalf("no article, no coverage row: %v %v", rows, err)
	}
	a := int64(0)
	r2 := rec(1, 20, "x")
	r2.Items = []ItemRec{item(1, 100, "sample")}
	r2.Items[0].Article = &a
	id2 := write(t, s, r2)
	if err := s.AddReference(ctx, id2, 1, Input{Key: "k"}, &cov, []byte("rep")); err != nil {
		t.Fatal(err)
	}
	rows, err = s.CoverageSince(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Article != 0 || rows[0].Share != 0.9 || string(rows[0].Report) != "rep" {
		t.Fatalf("rows = %+v", rows)
	}
	if err := s.AddReference(ctx, id2, 99, Input{Key: "k"}, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown item = %v", err)
	}
}

// A reference added with no coverage or report leaves the stored ones.
func TestAddReferenceKeepsStored(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	a, cov := int64(3), 0.4
	r := rec(1, 10, "feed")
	r.Items = []ItemRec{item(1, 100, "sample")}
	r.Items[0].Article, r.Items[0].Coverage, r.Items[0].Report = &a, &cov, []byte("first")
	id := write(t, s, r)
	if err := s.AddReference(ctx, id, 1, Input{Key: "k"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.AddReference(ctx, id, 1, Input{Key: "k2"}, nil, []byte("second")); err != nil {
		t.Fatal(err)
	}
	it := get(t, s, id).Items[0]
	if *it.Coverage != 0.4 || string(it.Report) != "second" {
		t.Fatalf("item = %+v (coverage kept, report replaced)", it)
	}
	if err := s.AddReference(ctx, id, 1, Input{Key: "k3"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if it := get(t, s, id).Items[0]; string(it.Report) != "second" {
		t.Fatalf("a nil report replaced the stored one: %q", it.Report)
	}
}

func TestPruneKeepsSampled(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	a := rec(1, 10, "shared", "onlyA")
	a.Items = []ItemRec{item(1, 50, ""), item(2, 500, "sample")}
	b := rec(1, 11, "onlyB")
	b.Items = []ItemRec{item(3, 50, "")}
	b.Items[0].Item = []byte("b-item")
	ida := write(t, s, a)
	idb := write(t, s, b)
	write(t, s, rec(1, 12, "shared")) // no items: goes with the prune
	n, err := s.Prune(ctx, 100, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("pruned items = %d, want 2", n)
	}
	if count(t, s, "items") != 1 || count(t, s, "fetches") != 1 {
		t.Fatalf("items %d fetches %d", count(t, s, "items"), count(t, s, "fetches"))
	}
	if _, err := s.Get(ctx, idb); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fetch b should be gone: %v", err)
	}
	got := get(t, s, ida)
	if len(got.Items) != 1 || got.Items[0].GUID != 2 || string(got.Inputs[0].Body) != "shared" || string(got.Inputs[1].Body) != "onlyA" {
		t.Fatalf("kept = %+v", got)
	}
	// blobs: shared, onlyA and the item blob; onlyB and b-item are unreferenced and gone
	if n := count(t, s, "blobs"); n != 3 {
		t.Fatalf("blobs = %d, want 3", n)
	}
}

// Prune's blob delete runs under the write lock: it must search the sha
// indexes, never scan inputs or items.
func TestPruneBlobsUsesIndexes(t *testing.T) {
	s, _ := openW(t)
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+pruneBlobsSQL, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "\n")
	for _, bad := range []string{"SCAN inputs", "SCAN items"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("plan has %q:\n%s", bad, joined)
		}
	}
	for _, want := range []string{"inputs_blob", "items_item", "items_report"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("plan does not use %s:\n%s", want, joined)
		}
	}
}

func TestTracesDBSetAside(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	sqliteFile := func(t *testing.T, path, ddl string) {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		why  string // the reason the WARN gives
		mk   func(t *testing.T, path string)
	}{
		{"garbage", "not a database", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(strings.Repeat("not a database ", 500)), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"foreign application id", "application_id", func(t *testing.T, path string) {
			sqliteFile(t, path, "CREATE TABLE x(a); PRAGMA application_id = 0")
		}},
		{"newer version", "schema version", func(t *testing.T, path string) {
			sqliteFile(t, path, fmt.Sprintf("CREATE TABLE x(a); PRAGMA application_id = %d; PRAGMA user_version = %d", ApplicationID, SchemaVersion+1))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logs.Reset()
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			c.mk(t, path)
			// a stale -wal and -shm travel with the file
			for _, sfx := range []string{"-wal", "-shm"} {
				if err := os.WriteFile(path+sfx, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// a read-only open refuses and leaves it alone
			if _, err := Open(ctx, dir, false); err == nil {
				t.Fatal("read-only open of a foreign file succeeded")
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("read-only open moved the file: %v", err)
			}
			s, err := Open(ctx, dir, true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			write(t, s, rec(1, 1, "x"))
			broken, _ := filepath.Glob(filepath.Join(dir, FileName+".broken-*"))
			var main, wal, shm bool
			for _, b := range broken {
				main = main || !strings.HasSuffix(b, "-wal") && !strings.HasSuffix(b, "-shm")
				wal = wal || strings.HasSuffix(b, "-wal")
				shm = shm || strings.HasSuffix(b, "-shm")
			}
			if len(broken) != 3 || !main || !wal || !shm {
				t.Fatalf("set-aside files = %v", broken)
			}
			out := logs.String()
			if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "traces.db") || !strings.Contains(out, c.why) {
				t.Fatalf("WARN lacks %q: %q", c.why, out)
			}
		})
	}
}

// A file the probe cannot open for a reason other than NOTADB or CORRUPT is
// not set aside: the error goes back to the caller.
func TestOpenErrorIsNotSetAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.Mkdir(path, 0o700); err != nil { // a directory named traces.db
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), dir, true); err == nil {
		t.Fatal("Open of a directory named traces.db succeeded")
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		t.Fatalf("the path was moved or replaced: %v", err)
	}
	if broken, _ := filepath.Glob(path + ".broken-*"); len(broken) != 0 {
		t.Fatalf("set aside: %v", broken)
	}
}

func TestReadOnlyMissing(t *testing.T) {
	dir := t.TempDir()
	_, err := Open(context.Background(), dir, false)
	if !errors.Is(err, ErrNoTraces) {
		t.Fatalf("err = %v", err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("read-only open created %v", ents)
	}
}

func TestReadOnlyReads(t *testing.T) {
	ctx := context.Background()
	s, dir := openW(t)
	r := rec(3, 10, "x")
	r.Items = []ItemRec{item(1, 50, "")}
	write(t, s, r)
	ro, err := Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	rows, err := ro.List(ctx, ListQuery{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %v %v", rows, err)
	}
	if _, err := ro.Write(ctx, rec(3, 11, "y")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Write = %v", err)
	}
	if err := ro.AddDropped(ctx, "2026-10-26", 1); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AddDropped = %v", err)
	}
	if err := ro.Keep(ctx, 3, 1); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Keep = %v", err)
	}
	if _, err := ro.Prune(ctx, 1, 10); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Prune = %v", err)
	}
}

func TestKeep(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	if err := s.Keep(ctx, 4, 2); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, true, false} {
		got, err := s.TakeKeep(ctx, 4)
		if err != nil || got != want {
			t.Fatalf("take %d = %v %v, want %v", i, got, err, want)
		}
	}
	if ok, err := s.TakeKeep(ctx, 5); err != nil || ok {
		t.Fatalf("a feed with no request took one: %v %v", ok, err)
	}
	if err := s.Keep(ctx, 4, 0); err == nil {
		t.Fatal("Keep(0) accepted")
	}
	if err := s.Keep(ctx, 4, 3); err != nil {
		t.Fatal(err)
	}
	st, err := s.Stats(ctx)
	if err != nil || st.Kept != 3 {
		t.Fatalf("kept = %d %v", st.Kept, err)
	}
}

func TestListAndQueries(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r1 := rec(1, 100, "a")
	r1.Items = []ItemRec{item(2, 900, "sample"), item(1, 900, "")}
	r1.Items[0].Notes = []mod.Note{{Step: "#ai", Kind: "ai-failed", Reason: "r"}}
	r2 := rec(2, 200, "b")
	r2.Items = []ItemRec{item(1, 900, "note")}
	r3 := rec(1, 300, "c")
	r3.Items = []ItemRec{item(7, 900, "")}
	for _, r := range []*Recording{r1, r2, r3} {
		write(t, s, r)
	}
	list := func(q ListQuery) []ItemRow {
		t.Helper()
		rows, err := s.List(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := list(ListQuery{})
	if len(rows) != 4 {
		t.Fatalf("rows = %v", rows)
	}
	if rows[0].At != 300 || rows[1].At != 200 || rows[2].GUID != 1 || rows[3].GUID != 2 {
		t.Fatalf("order = %+v", rows)
	}
	if rows[3].Notes[0].Kind != "ai-failed" {
		t.Fatalf("notes = %+v", rows[3].Notes)
	}
	if rows = list(ListQuery{Feeds: []int{2}}); len(rows) != 1 || rows[0].Feed != 2 {
		t.Fatalf("feed filter = %+v", rows)
	}
	if rows = list(ListQuery{Since: 150, Until: 300}); len(rows) != 1 || rows[0].At != 200 {
		t.Fatalf("window = %+v", rows)
	}
	if rows = list(ListQuery{Why: "sample"}); len(rows) != 1 {
		t.Fatalf("why = %+v", rows)
	}
	if rows = list(ListQuery{Limit: 2}); len(rows) != 2 {
		t.Fatalf("limit = %+v", rows)
	}
	notes, err := s.NotesSince(ctx, 1, 0)
	if err != nil || len(notes) != 1 || notes[0].Notes[0].Step != "#ai" {
		t.Fatalf("notes = %v %v", notes, err)
	}
}

// Two fetches at the same time list the later-recorded one first.
func TestListTieBreak(t *testing.T) {
	s, _ := openW(t)
	r1, r2 := rec(1, 100, "a"), rec(1, 100, "b")
	r1.Items = []ItemRec{item(1, 900, "")}
	r2.Items = []ItemRec{item(1, 900, "")}
	id1 := write(t, s, r1)
	id2 := write(t, s, r2)
	rows, err := s.List(context.Background(), ListQuery{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %v %v", rows, err)
	}
	if rows[0].FetchID != id2 || rows[1].FetchID != id1 {
		t.Fatalf("order = %d, %d; want %d, %d", rows[0].FetchID, rows[1].FetchID, id2, id1)
	}
}

// An empty why counts every item (the sampling's seven-day count); a named
// one only its own.
func TestCountSinceEmptyWhyIsAny(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 100, "a")
	r.Items = []ItemRec{item(1, 900, ""), item(2, 900, "sample"), item(3, 900, "note")}
	write(t, s, r)
	other := rec(2, 100, "b")
	other.Items = []ItemRec{item(1, 900, "")}
	write(t, s, other)
	for _, c := range []struct {
		since int64
		why   string
		want  int
	}{{0, "", 3}, {0, "sample", 1}, {0, "note", 1}, {101, "", 0}, {101, "sample", 0}} {
		n, err := s.CountSince(ctx, 1, c.since, c.why)
		if err != nil || n != c.want {
			t.Fatalf("CountSince(since %d, %q) = %d %v, want %d", c.since, c.why, n, err, c.want)
		}
	}
}

// D176 (recorder M5): FirstFetch is per feed (feed 0 is a feed, and a
// fetch at 0 is a fetch), false for a feed the file does not hold, and one
// probe of fetches_feed_at.
func TestFirstFetch(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	for _, f := range []struct {
		feed int
		at   int64
	}{{0, 300}, {0, 200}, {2, 100}, {3, 0}} {
		r := rec(f.feed, f.at)
		r.Items = []ItemRec{item(1, 900, "")}
		write(t, s, r)
	}
	for _, c := range []struct {
		feed int
		at   int64
		ok   bool
	}{{0, 200, true}, {1, 0, false}, {2, 100, true}, {3, 0, true}} {
		at, ok, err := s.FirstFetch(ctx, c.feed)
		if err != nil || at != c.at || ok != c.ok {
			t.Errorf("FirstFetch(%d) = %d %v %v, want %d %v", c.feed, at, ok, err, c.at, c.ok)
		}
	}
	var id, parent, unused int
	var detail string
	if err := s.db.QueryRowContext(ctx, "EXPLAIN QUERY PLAN "+firstFetchSQL, 0).Scan(&id, &parent, &unused, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "SEARCH fetches USING COVERING INDEX fetches_feed_at") {
		t.Fatalf("plan = %q, want a search of fetches_feed_at", detail)
	}
}

func TestStatsAndDropped(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 100, "a")
	r.Items = []ItemRec{item(1, 900, "")}
	write(t, s, r)
	for _, d := range []struct {
		day string
		n   int64
	}{{"2026-10-26", 2}, {"2026-10-26", 3}, {"2026-10-27", 1}} {
		if err := s.AddDropped(ctx, d.day, d.n); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Fetches != 1 || st.Items != 1 || st.Oldest != 100 || st.Bytes <= 0 || st.DroppedByDay["2026-10-26"] != 5 || st.DroppedByDay["2026-10-27"] != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

// D177: what #strip removed is stored with the item and listed for
// the stripped check; only a stored, undropped item is listed.
func TestStrippedRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 100, "a")
	kept, dropped, unstored := item(1, 900, ""), item(2, 900, ""), item(3, 900, "")
	kept.Article, dropped.Article = new(int64(10)), new(int64(11))
	kept.Title = "Kept"
	kept.Stripped = []string{`<div class="ad">buy now</div>`, "<p>x</p>"}
	dropped.Dropped = "#filter"
	dropped.Stripped = []string{"<p>gone</p>"}
	unstored.Stripped = []string{"<p>unstored</p>"}
	r.Items = []ItemRec{kept, dropped, unstored, item(4, 900, "")}
	id := write(t, s, r)

	got := get(t, s, id)
	if !slices.Equal(got.Items[0].Stripped, kept.Stripped) || len(got.Items[3].Stripped) != 0 {
		t.Fatalf("Get stripped = %q / %q", got.Items[0].Stripped, got.Items[3].Stripped)
	}
	rows, err := s.StrippedSince(ctx, 1, 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("StrippedSince = %+v %v", rows, err)
	}
	if rows[0].Article != 10 || rows[0].Title != "Kept" || !slices.Equal(rows[0].Stripped, kept.Stripped) {
		t.Fatalf("row = %+v", rows[0])
	}
	if rows, err = s.StrippedSince(ctx, 2, 0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("other feed = %+v %v", rows, err)
	}
}

// StrippedSince reads at most limit rows, the newest (D177): the
// window's other rows are never read or parsed.
func TestStrippedSinceLimit(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	for i, at := range []int64{100, 200} {
		r := rec(1, at, "a")
		it := item(uint32(i+1), 900, "")
		it.Article = new(int64(i + 1))
		it.Stripped = []string{"<p>x</p>"}
		r.Items = []ItemRec{it}
		write(t, s, r)
	}
	rows, err := s.StrippedSince(ctx, 1, 0, 1)
	if err != nil || len(rows) != 1 || rows[0].Article != 2 {
		t.Fatalf("rows = %+v %v, want only the newest (article 2)", rows, err)
	}
}

func TestStrippedSinceSkipsABadRow(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 100, "a")
	a, b := item(1, 900, ""), item(2, 900, "")
	a.Article, b.Article = new(int64(1)), new(int64(2))
	a.Stripped, b.Stripped = []string{"<p>a</p>"}, []string{"<p>b</p>"}
	r.Items = []ItemRec{a, b}
	write(t, s, r)
	if _, err := s.db.Exec("UPDATE items SET stripped='{' WHERE guid = 1"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.StrippedSince(ctx, 1, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Article != 2 {
		t.Fatalf("rows = %+v %v", rows, err)
	}
}

// A row whose notes do not parse is skipped, never an error: one bad row must
// not blind the doctor to the rest.
func TestNotesSinceSkipsABadRow(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 100, "a")
	a, b := item(1, 900, ""), item(2, 900, "")
	a.Article = new(int64(5))
	a.Notes = []mod.Note{{Step: "#x", Kind: "k", Reason: "r"}}
	b.Notes = []mod.Note{{Step: "#y", Kind: "k", Reason: "r"}}
	r.Items = []ItemRec{a, b}
	write(t, s, r)
	if _, err := s.db.Exec("UPDATE items SET notes='{' WHERE guid = 2"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.NotesSince(ctx, 1, 0)
	if err != nil || len(rows) != 1 || rows[0].Notes[0].Step != "#x" || rows[0].Article == nil || *rows[0].Article != 5 {
		t.Fatalf("rows = %+v %v", rows, err)
	}
}

func TestCoverageSinceSkipsABadReport(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	r := rec(1, 100, "a")
	a, b := item(1, 900, ""), item(2, 900, "")
	cov := 0.5
	for _, x := range []*ItemRec{&a, &b} {
		x.Coverage = &cov
	}
	a.Report, b.Report = []byte(`{"missing":[]}`), []byte(`{"missing":["m"]}`)
	a.Article, b.Article = new(int64(1)), new(int64(2))
	r.Items = []ItemRec{a, b}
	write(t, s, r)
	if _, err := s.db.Exec("UPDATE blobs SET data = x'00' WHERE sha = (SELECT report FROM items WHERE guid = 2)"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.CoverageSince(ctx, 1, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %+v %v", rows, err)
	}
	for _, c := range rows {
		if (c.Article == 2) != (c.Report == nil) {
			t.Fatalf("row = %+v, want a nil report only for article 2", c)
		}
	}
}

func TestStatsNewest(t *testing.T) {
	ctx := context.Background()
	s, _ := openW(t)
	st, err := s.Stats(ctx)
	if err != nil || st.Newest != 0 {
		t.Fatalf("empty stats = %+v %v", st, err)
	}
	for _, at := range []int64{300, 100, 200} {
		r := rec(1, at, "a")
		r.Items = []ItemRec{item(1, 900, "")}
		write(t, s, r)
	}
	if st, err = s.Stats(ctx); err != nil || st.Newest != 300 || st.Oldest != 100 {
		t.Fatalf("stats = %+v %v", st, err)
	}
}

// damagedFile writes 20 recordings into a traces.db in a new dir, closes it
// (the WAL folded into the main file) and overwrites pages from..to (1-based,
// 4 KiB) with junk, keeping page 1: the header and the schema stay sound, so
// a write open admits the file (recorder I1's probe).
func damagedFile(t *testing.T, from, to int) string {
	t.Helper()
	s, dir := openW(t)
	body := bytes.Repeat([]byte("abcdefghij"), 20000)
	for i := range 20 {
		r := rec(1, int64(1000+i))
		r.Inputs = []Input{{Kind: "http", Key: "GET https://example.com/a", Meta: map[string]any{"status": float64(200)}, Body: append(body, byte(i))}}
		r.Items = []ItemRec{item(uint32(i), 1<<40, "")}
		write(t, s, r)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, FileName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xA5}, 4096*(to-from+1)), int64(4096*(from-1))); err != nil {
		t.Fatal(err)
	}
	return dir
}

// D176 (recorder I1): a file whose header is sound but whose table
// pages are damaged passes a write open; QuickCheck finds the damage, and a
// statement that touches it fails with an error Corrupt reports.
func TestQuickCheckFindsDamage(t *testing.T) {
	ctx := context.Background()
	sound, dir := openW(t)
	r := rec(1, 10, "x")
	r.Items = []ItemRec{item(1, 100, "")}
	write(t, sound, r)
	if err := sound.QuickCheck(ctx); err != nil {
		t.Fatalf("a sound file: %v", err)
	}
	ro, err := Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	if err := ro.QuickCheck(ctx); err != nil {
		t.Fatalf("a sound file, read-only: %v", err)
	}

	s, err := Open(ctx, damagedFile(t, 2, 6), true)
	if err != nil {
		t.Fatalf("the write open refused a file with a sound header: %v", err)
	}
	defer func() { _ = s.Close() }()
	if err := s.QuickCheck(ctx); err == nil || !Corrupt(err) {
		t.Fatalf("QuickCheck = %v, want an error Corrupt reports", err)
	}
	_, err = s.CountSince(ctx, 1, 0, "")
	if err == nil || !Corrupt(err) || !Corrupt(fmt.Errorf("counts: %w", err)) {
		t.Fatalf("CountSince = %v, want an error Corrupt reports, wrapped or not", err)
	}
}

func TestCorrupt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(strings.Repeat("not a database ", 500)), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	notADB := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n)
	if notADB == nil {
		t.Fatal("a garbage file read as a database")
	}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"not a database", notADB, true},
		{"not a database, wrapped", fmt.Errorf("open: %w", notADB), true},
		{"no traces.db", ErrNoTraces, false},
		{"a refused file", errRefused, false},
		{"the same words, not SQLite's", errors.New("database disk image is malformed"), false},
	} {
		if got := Corrupt(c.err); got != c.want {
			t.Errorf("%s: Corrupt(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}
