package engine

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// D42: a fresh store's first article is id 0; ids are contiguous from the
// sequence, in input order, across phases.
func TestAppendAllocatesContiguousIDsFromZero(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	if r := phase(t, s, 1000, feed, "a", "b", "c"); !slices.Equal(r.IDs, []int64{0, 1, 2}) || r.Stamp != 1000 {
		t.Fatalf("first phase = %+v, want ids 0..2 at 1000", r)
	}
	if r := phase(t, s, 2000, feed, "d", "e"); !slices.Equal(r.IDs, []int64{3, 4}) {
		t.Fatalf("second phase ids = %v, want [3 4]", r.IDs)
	}
	rows := articleRows(t, s)
	titles := []string{"a", "b", "c", "d", "e"}
	for i, r := range rows {
		if r.ID != int64(i) || r.Title.String != titles[i] {
			t.Errorf("row %d = id %d %q, want id %d %q (input order)", i, r.ID, r.Title.String, i, titles[i])
		}
	}
	mustRead(t, s, func(tx *Tx) error {
		if last, err := tx.LastID(ctx); last != 4 || err != nil {
			t.Errorf("LastID = %d, %v; want 4", last, err)
		}
		return nil
	})
}

// Every field round-trips through the member, and the row holds the SQL half
// (published NULL for 0, lang NULL for "", title as given) — srr's
// PutArticlesBasic/MultipleFeeds/EmptyTitleAndLink/LangRoundTrip.
func TestAppendRowsAndMembersRoundTrip(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	in := []ArticleData{
		{FeedID: a, FetchedAt: 500, Published: 400, Title: "Full <b>&</b>", Link: "https://a.example/1", Content: "<p>x</p>", Lang: "es"},
		{FeedID: b, FetchedAt: 500, Content: "<p>sparse: no title, link, date or lang</p>"},
		{FeedID: a, FetchedAt: 500, Published: -86400, Title: "pre-1970", Content: ""},
	}
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) {
		arts := make([]*Prepared, len(in))
		for i, ad := range in {
			arts[i] = prepT(t, ad)
		}
		r, err = tx.Append(ctx, 500, arts, nil)
		return err
	})
	mustRead(t, s, func(tx *Tx) error {
		for i, id := range r.IDs {
			got, ok, err := tx.Article(ctx, id)
			if err != nil || !ok || !reflect.DeepEqual(got, in[i]) {
				t.Errorf("Article(%d) = %+v, %v, %v; want %+v", id, got, ok, err, in[i])
			}
		}
		if _, ok, err := tx.Article(ctx, 99); ok || err != nil {
			t.Errorf("Article(99) = ok %v, %v; want no row", ok, err)
		}
		return nil
	})
	rows := articleRows(t, s)
	if rows[0].Published.Int64 != 400 || rows[0].Lang.String != "es" || rows[0].Feed != a {
		t.Errorf("row 0 = %+v", rows[0])
	}
	if rows[1].Published.Valid || rows[1].Lang.Valid || rows[1].Title.String != "" || rows[1].Feed != b {
		t.Errorf("sparse row 1 = %+v, want published and lang NULL, title ''", rows[1])
	}
	if rows[2].Published.Int64 != -86400 {
		t.Errorf("a negative published was not kept: %+v", rows[2])
	}
}

// A reopened store appends after its last id, and both articles read back
// (srr's PutArticlesResumption).
func TestAppendResumesAfterReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(ctx, dir, Options{Mode: Migrate})
	if err != nil {
		t.Fatal(err)
	}
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "first")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, dir, Options{})
	phase(t, s, 2000, feed, "second")
	if got := ids(t, s); !slices.Equal(got, []int64{0, 1}) {
		t.Fatalf("ids = %v, want [0 1]", got)
	}
	mustRead(t, s, func(tx *Tx) error {
		for _, id := range []int64{0, 1} {
			if _, ok, err := tx.Article(ctx, id); !ok || err != nil {
				t.Errorf("Article(%d) after reopen: %v, %v", id, ok, err)
			}
		}
		return nil
	})
}

// An empty append still sets fetched_at, writes no row, and allocates no id
// (srr's PutArticlesEmpty).
func TestAppendEmptySetsFetchedAtOnly(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error {
		r, err := tx.Append(ctx, 1000, nil, nil)
		if r.Stamp != 1000 || len(r.IDs) != 0 {
			t.Errorf("empty Append = %+v", r)
		}
		return err
	})
	st := settingsOf(t, s)
	if st.FetchedAt != 1000 || st.Gen != 0 {
		t.Errorf("settings after an empty append = %+v, want fetched_at 1000 and nothing else", st)
	}
	mustRead(t, s, func(tx *Tx) error {
		if last, err := tx.LastID(ctx); last != -1 || err != nil {
			t.Errorf("LastID after an empty append = %d, %v; want -1", last, err)
		}
		return nil
	})
	if rows := articleRows(t, s); len(rows) != 0 {
		t.Errorf("an empty append wrote %d rows", len(rows))
	}
}

// D1: a peer that committed a later fetched_at after this phase prepared its
// members forces the in-transaction stamp, and the members are re-encoded with
// it, so fetched_at stays non-decreasing in id.
func TestAppendReencodesWithAPeersLaterStamp(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "before")
	arts := []*Prepared{
		prepT(t, ArticleData{FeedID: feed, FetchedAt: 1500, Title: "x", Content: "<p>x</p>"}),
		prepT(t, ArticleData{FeedID: feed, FetchedAt: 1500, Title: "y", Content: "<p>y</p>"}),
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 2000) }) // the peer's commit
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, 1500, arts, nil); return err })
	if r.Stamp != 2000 {
		t.Fatalf("Append stamp = %d, want the peer's 2000", r.Stamp)
	}
	rows := articleRows(t, s)
	for i, row := range rows {
		if i > 0 && row.FetchedAt < rows[i-1].FetchedAt {
			t.Errorf("fetched_at decreases at id %d", row.ID)
		}
	}
	mustRead(t, s, func(tx *Tx) error {
		for _, id := range r.IDs {
			ad, _, err := tx.Article(ctx, id)
			if err != nil || ad.FetchedAt != 2000 {
				t.Errorf("member %d carries a = %d (%v), want the re-encoded 2000", id, ad.FetchedAt, err)
			}
		}
		return nil
	})
	if arts[0].Article.FetchedAt != 1500 {
		t.Error("Append mutated the caller's Prepared")
	}
	if st := settingsOf(t, s); st.FetchedAt != 2000 {
		t.Errorf("fetched_at = %d, want 2000", st.FetchedAt)
	}
}

// D1: the re-encode can change the member's length (999 → 1000 adds a
// digit); cb, the row's isize and its body must all follow the re-encoded
// member, not the prepared one.
func TestAppendReencodeChangesTheMemberLength(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	p := prepT(t, ArticleData{FeedID: feed, FetchedAt: 999, Title: "t", Content: "<p>c</p>"})
	mustWrite(t, s, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 1000) })
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.Append(ctx, 999, []*Prepared{p}, nil); return err })
	want, _ := EncodeMember(ArticleData{FeedID: feed, FetchedAt: 1000, Title: "t", Content: "<p>c</p>"})
	if int64(len(want)) != p.ISize+1 {
		t.Fatalf("test premise: re-encoded length %d, prepared %d", len(want), p.ISize)
	}
	f := feedRow(t, s, feed)
	if f.ContentBytes != int64(len(want)) {
		t.Errorf("cb = %d, want the re-encoded ISIZE %d", f.ContentBytes, len(want))
	}
	row := articleRows(t, s)[0]
	m, _ := body(t, s, row.ID)
	ad, isize, err := DecodeMember(m)
	if err != nil || ad.FetchedAt != 1000 || isize != int64(len(want)) {
		t.Errorf("stored member = %+v, isize %d, %v", ad, isize, err)
	}
	if row.ISize != int64(len(want)) {
		t.Errorf("row isize = %d, want the re-encoded member's %d", row.ISize, len(want))
	}
	requireClean(t, s)
}

// D1's "every differing stamp" rule from the other side: the stored
// fetched_at is below the append's stamp, yet a Prepared carries an older
// FetchedAt (prepared before the stamp was picked). It is re-encoded to the
// stamp all the same, and the re-encode reuses the Prepared's Keys rather
// than parse the content again. The Keys are a sentinel that differs from the
// content's own key, so asset_refs tells the two sources apart (the store is
// left inconsistent on purpose: no store check here).
func TestAppendReencodesAnOlderPreparedStamp(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "before")
	k, sentinel := assetKey(7), assetKey(8)
	p := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1500, Title: "x", Content: img(k)})
	p.Keys = []string{sentinel}
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, 2000, []*Prepared{p}, nil); return err })
	if r.Stamp != 2000 {
		t.Fatalf("Append stamp = %d, want 2000 (the stored 1000 is older)", r.Stamp)
	}
	mustRead(t, s, func(tx *Tx) error {
		ad, _, err := tx.Article(ctx, r.IDs[0])
		if err != nil || ad.FetchedAt != 2000 {
			t.Errorf("member carries a = %d (%v), want the re-encoded 2000", ad.FetchedAt, err)
		}
		return nil
	})
	if row := articleRows(t, s)[1]; row.FetchedAt != 2000 {
		t.Errorf("row fetched_at = %d, want 2000", row.FetchedAt)
	}
	if refs := assetRefs(t, s); refs[sentinel].N != 1 || refs[k].N != 0 {
		t.Errorf("asset_refs n: the Prepared's key %d, the content's key %d; want 1 and 0 (the re-encode reuses p.Keys)",
			refs[sentinel].N, refs[k].N)
	}
	if p.Article.FetchedAt != 1500 || len(p.Keys) != 1 || p.Keys[0] != sentinel {
		t.Error("Append mutated the caller's Prepared")
	}
}

// D43: a phase whose stamp equals the stored fetched_at bumps gen even with
// nothing to insert; a later stamp alone does not (fetched_at moves the ETag).
func TestAppendSameSecondBumpsGen(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "a")
	gen := settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.Append(ctx, 1000, nil, nil); return err })
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("same-second empty phase: gen %d → %d, want +1", gen, got)
	}
	gen = settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.Append(ctx, 2000, nil, nil); return err })
	if st := settingsOf(t, s); st.Gen != gen || st.FetchedAt != 2000 {
		t.Errorf("later empty phase: gen %d → %d, fetched_at %d; want gen unchanged, 2000", gen, st.Gen, st.FetchedAt)
	}
	gen = settingsOf(t, s).Gen
	phase(t, s, 2000, feed, "b") // same second, with an article: still one bump
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("same-second phase with an article: gen %d → %d, want +1", gen, got)
	}
}

// D74, the storage-collapse spec §2.2: the row holds the Prepared's member as
// its body and its ISize, and article_assets one row per Prepared.Keys entry
// (sorted, unique: a key twice in the content is one row).
func TestInsertWritesBodyISizeAndAssetRows(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	k1, k2 := assetKey(1), assetKey(2)
	arts := []*Prepared{
		prepT(t, ArticleData{FeedID: feed, FetchedAt: 1000, Title: "two keys", Content: img(k2, k1, k2)}),
		prepT(t, ArticleData{FeedID: feed, FetchedAt: 1000, Title: "none", Content: "<p>text</p>"}),
		prepT(t, ArticleData{FeedID: feed, FetchedAt: 1000, Title: "shared", Content: img(k1)}),
	}
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, 1000, arts, nil); return err })
	var want []string
	for i, id := range r.IDs {
		var (
			b     []byte
			isize int64
		)
		mustRead(t, s, func(tx *Tx) error {
			return tx.tx.QueryRowContext(ctx, `SELECT b.body, a.isize FROM articles a JOIN bodies b ON b.id = a.id WHERE a.id = ?`, id).Scan(&b, &isize)
		})
		if !bytes.Equal(b, arts[i].Member) || isize != arts[i].ISize {
			t.Errorf("article %d: body %d bytes, isize %d; want the Prepared's %d bytes and %d", id, len(b), isize,
				len(arts[i].Member), arts[i].ISize)
		}
		for _, k := range arts[i].Keys {
			want = append(want, fmt.Sprint(id, " ", k))
		}
	}
	if !slices.Equal(arts[0].Keys, []string{k1, k2}) {
		t.Fatalf("premise: Keys = %v, want sorted and unique", arts[0].Keys)
	}
	if got := articleAssets(t, s); !slices.Equal(got, want) {
		t.Errorf("article_assets = %q, want %q", got, want)
	}
	if refs := assetRefs(t, s); refs[k1].N != 2 || refs[k2].N != 1 {
		t.Errorf("asset_refs n = %d, %d; want 2, 1", refs[k1].N, refs[k2].N)
	}
}

// Every article gets an FTS row holding its folded title, an empty title
// included.
func TestInsertWritesAnFTSRowPerArticle(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "Café Éclair", "", "other")
	if n := queryInt(t, s, `SELECT count(*) FROM articles_fts`); n != 3 {
		t.Errorf("%d FTS rows, want 3", n)
	}
	if id := queryInt(t, s, `SELECT rowid FROM articles_fts WHERE articles_fts MATCH ?`, `"cafe" "eclair"`); id != r.IDs[0] {
		t.Errorf("the folded title matched rowid %d, want %d", id, r.IDs[0])
	}
}

// Hits are computed at insert for every rule the article matches, carry the
// article's read flag and move the rules' counters.
func TestInsertComputesWatchHits(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "ai", `title=/\bAI\b/`, 1)
	setRule(t, s, "es", "lang=es", 1)
	mustWrite(t, s, func(tx *Tx) error {
		return tx.InsertArticles(ctx, []NewArticle{
			{ID: 0, Prep: prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "AI news", Lang: "es"})},
			{ID: 1, Prep: prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "AI weekly"}), Read: true},
			{ID: 2, Prep: prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "nothing", Lang: "es"})},
			{ID: 3, Prep: prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "AI again", Lang: "es"})},
		}, nil)
	})
	type hit struct {
		id   int64
		rule string
		read bool
	}
	var hits []hit
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT article_id, rule, read FROM watch_hits ORDER BY article_id, rule`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h hit
			if err := rows.Scan(&h.id, &h.rule, &h.read); err != nil {
				return err
			}
			hits = append(hits, h)
		}
		return rows.Err()
	})
	want := []hit{{0, "ai", false}, {0, "es", false}, {1, "ai", true}, {2, "es", false}, {3, "ai", false}, {3, "es", false}}
	if !slices.Equal(hits, want) {
		t.Errorf("hits = %v\nwant %v", hits, want)
	}
	if ai, _ := watchRule(t, s, "ai"); ai.Total != 3 || ai.Unread != 2 {
		t.Errorf("ai counters = %d/%d, want 3/2", ai.Total, ai.Unread)
	}
	if es, _ := watchRule(t, s, "es"); es.Total != 3 || es.Unread != 3 {
		t.Errorf("es counters = %d/%d, want 3/3", es.Total, es.Unread)
	}
}

// total/unread/cb follow every insert (cb = Σ ISIZE, which has no newline)
// and persist (srr's CountsContentBytes/ByteCountersPersistAcrossReload).
func TestInsertMaintainsFeedCounters(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(ctx, dir, Options{Mode: Migrate})
	if err != nil {
		t.Fatal(err)
	}
	feed := addFeed(t, s, "https://a.example/f")
	a := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "one", Content: "<p>1</p>"})
	b := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "two", Content: "<p>22</p>"})
	mustWrite(t, s, func(tx *Tx) error {
		return tx.InsertArticles(ctx, []NewArticle{{ID: 0, Prep: a}, {ID: 1, Prep: b, Read: true}}, nil)
	})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openAt(t, dir, Options{})
	f := feedRow(t, s, feed)
	raw, _ := EncodeMember(a.Article)
	if f.Total != 2 || f.Unread != 1 || f.ContentBytes != a.ISize+b.ISize || a.ISize != int64(len(raw)) {
		t.Errorf("feed = total %d unread %d cb %d; want 2, 1, %d", f.Total, f.Unread, f.ContentBytes, a.ISize+b.ISize)
	}
}

// D189: an unread insert moves its tier's bucket with unread, on
// its feed and on every rule it hits; a read one moves neither. The tier is
// stored (nil as NULL, unscored), survives Append's re-encode under a later
// stamp (D1), and the state carries the buckets.
func TestAppendMovesTierBuckets(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "x", "title=/x/", 1)
	// Prepared at 900 and appended at 1000: Append re-encodes both.
	scored := prepT(t, ArticleData{FeedID: feed, FetchedAt: 900, Title: "x scored"})
	scored.Tier = tierOf(TierRead)
	unscored := prepT(t, ArticleData{FeedID: feed, FetchedAt: 900, Title: "x unscored"})
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.Append(ctx, 1000, []*Prepared{scored, unscored}, nil)
		return err
	})
	if got := queryStrings(t, s, `SELECT coalesce(tier, 'null') FROM articles ORDER BY id`); !slices.Equal(got, []string{"2", "null"}) {
		t.Errorf("stored tiers = %v, want [2 null]", got)
	}
	want := Buckets{1, 0, 0, 1, 0}
	buckets := func(when string) {
		t.Helper()
		for _, row := range []struct {
			table string
			key   any
		}{{"feeds", feed}, {"watch_rules", "x"}} {
			if ut, unread := utOf(t, s, row.table, row.key); ut != want || unread != 2 {
				t.Errorf("%s: %s ut = %v, unread %d; want %v, 2", when, row.table, ut, unread, want)
			}
		}
	}
	buckets("after the unread inserts")
	st := stateOf(t, s)
	if st.Feeds[0].UT != want || st.Watch[0].UT != want {
		t.Errorf("state ut = feed %v, rule %v; want %v", st.Feeds[0].UT, st.Watch[0].UT, want)
	}

	read := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1000, Title: "x read"})
	read.Tier = tierOf(TierMust)
	mustWrite(t, s, func(tx *Tx) error {
		return tx.InsertArticles(ctx, []NewArticle{{ID: 2, Prep: read, Read: true}}, nil)
	})
	buckets("after a read insert")
	requireRecount(t, s, "end")
}

// D189: a tier is 0..3 or nil; any other value is refused before
// anything is written, as a bad id is.
func TestInsertArticlesRefusesATierOffTheScale(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	gen := settingsOf(t, s).Gen
	for _, v := range []int{NoTier, TierMust + 1} {
		p := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "x"})
		p.Tier = tierOf(v)
		if err := s.Write(ctx, func(tx *Tx) error { return tx.InsertArticles(ctx, []NewArticle{{ID: 0, Prep: p}}, nil) }); err == nil {
			t.Errorf("tier %d: InsertArticles succeeded", v)
		}
	}
	if rows := articleRows(t, s); len(rows) != 0 {
		t.Errorf("%d rows after refused inserts, want 0", len(rows))
	}
	if st := settingsOf(t, s); st.Gen != gen {
		t.Errorf("a refused insert moved gen %d → %d", gen, st.Gen)
	}
}

func TestInsertArticlesRefusesBadIDs(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1, feed, "a", "b") // ids 0, 1
	gen := settingsOf(t, s).Gen
	p := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "x", Content: img(assetKey(1))})
	for name, arts := range map[string][]NewArticle{
		"equal to LastID":   {{ID: 1, Prep: p}},
		"below LastID":      {{ID: 0, Prep: p}},
		"not ascending":     {{ID: 5, Prep: p}, {ID: 5, Prep: p}},
		"descending":        {{ID: 7, Prep: p}, {ID: 6, Prep: p}},
		"no prepared entry": {{ID: 9}},
		"unknown feed":      {{ID: 9, Prep: prepT(t, ArticleData{FeedID: 99, FetchedAt: 1})}}, // feed_id's foreign key
	} {
		if err := s.Write(ctx, func(tx *Tx) error { return tx.InsertArticles(ctx, arts, nil) }); err == nil {
			t.Errorf("%s: InsertArticles succeeded", name)
		}
	}
	rows := articleRows(t, s)
	if len(rows) != 2 {
		t.Errorf("%d rows after refused inserts, want 2", len(rows))
	}
	if st := settingsOf(t, s); st.Gen != gen {
		t.Errorf("a refused insert moved gen %d → %d", gen, st.Gen)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM article_assets`); n != 0 {
		t.Errorf("a refused insert left %d article_assets rows", n)
	}
}

// insertWithKeys inserts one article per content in one Write, with sizes as
// the stat gate's result, and returns the ids.
func insertWithKeys(t *testing.T, s *Store, sizes map[string]int64, arts ...ArticleData) []int64 {
	t.Helper()
	var ids []int64
	mustWrite(t, s, func(tx *Tx) error {
		preps := make([]*Prepared, len(arts))
		for i, ad := range arts {
			preps[i] = prepT(t, ad)
		}
		st, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		r, err := tx.Append(ctx, max(st.FetchedAt, 1), preps, sizes)
		ids = r.IDs
		return err
	})
	return ids
}

func img(keys ...string) string {
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(`<img src="` + k + `">`)
	}
	return b.String()
}

// Spec §3.4's ab rules, D3 and D46, one case each.
func TestInsertCountsAssetReferences(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	own, supplied, shared := assetKey(1), assetKey(2), assetKey(3)

	// A new own key: stat'd size, owner a, a's ab. A feed-supplied key nobody
	// stat'd: size 0, owner a (D3). The same key twice in one article counts
	// once.
	insertWithKeys(t, s, map[string]int64{own: 100, shared: 10},
		ArticleData{FeedID: a, Content: img(own, own, supplied)},
		ArticleData{FeedID: a, Content: img(shared)})
	// The shared key from feed b, not stat'd by b: n grows, owner and ab stay.
	insertWithKeys(t, s, nil, ArticleData{FeedID: b, Content: img(shared)})

	refs := assetRefs(t, s)
	check := func(key string, n, size int64, owner int) {
		t.Helper()
		r := refs[key]
		if r.N != n || r.Size != size || !r.Owner.Valid || int(r.Owner.Int64) != owner {
			t.Errorf("%s = %+v, want n %d size %d owner %d", key, r, n, size, owner)
		}
	}
	check(own, 1, 100, a)
	check(supplied, 1, 0, a)
	check(shared, 2, 10, a)
	if fa, fb := feedRow(t, s, a), feedRow(t, s, b); fa.AssetBytes != 110 || fb.AssetBytes != 0 {
		t.Errorf("ab = %d, %d; want 110, 0", fa.AssetBytes, fb.AssetBytes)
	}

	// Raised from n = 0 (its last referrer expired, not yet swept): re-owned
	// by the committing feed, which is charged the row's size when it did not
	// stat the key (D46), or its own stat'd size when it did.
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE asset_refs SET n = 0 WHERE key IN (?, ?)`, own, supplied)
		if err == nil {
			_, err = tx.tx.ExecContext(ctx, `UPDATE feeds SET ab = 10 WHERE id = ?`, a) // own's 100 released
		}
		return err
	})
	insertWithKeys(t, s, map[string]int64{supplied: 70}, ArticleData{FeedID: b, Content: img(own, supplied)})
	refs = assetRefs(t, s)
	check(own, 1, 100, b)
	check(supplied, 1, 70, b)
	if fb := feedRow(t, s, b); fb.AssetBytes != 170 {
		t.Errorf("b's ab after raising two keys = %d, want 100 + 70", fb.AssetBytes)
	}

	// A size-0 row (imported while its file was missing) is repaired by the
	// next stat of that key, charging its owner, not the committing feed.
	zero := assetKey(4)
	insertWithKeys(t, s, nil, ArticleData{FeedID: a, Content: img(zero)})
	insertWithKeys(t, s, map[string]int64{zero: 40}, ArticleData{FeedID: b, Content: img(zero)})
	refs = assetRefs(t, s)
	check(zero, 2, 40, a)
	if fa, fb := feedRow(t, s, a), feedRow(t, s, b); fa.AssetBytes != 50 || fb.AssetBytes != 170 {
		t.Errorf("after the size-0 repair: ab a %d b %d, want 50, 170", fa.AssetBytes, fb.AssetBytes)
	}
}

// Spec §3.4 (ab) and D3: one batch referencing a key from several articles,
// across feeds and repeated within an article: the first article creates the
// row (owner, size, ab once), every later one only counts.
func TestInsertSharedKeyWithinOneBatch(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	k := assetKey(9)
	insertWithKeys(t, s, map[string]int64{k: 100},
		ArticleData{FeedID: a, Content: img(k, k)},
		ArticleData{FeedID: b, Content: img(k)},
		ArticleData{FeedID: a, Content: img(k)})
	r := assetRefs(t, s)[k]
	if r.N != 3 || r.Size != 100 || int(r.Owner.Int64) != a {
		t.Errorf("row = %+v, want n 3, size 100, owner %d", r, a)
	}
	if fa, fb := feedRow(t, s, a), feedRow(t, s, b); fa.AssetBytes != 100 || fb.AssetBytes != 0 {
		t.Errorf("ab = %d, %d; want 100, 0", fa.AssetBytes, fb.AssetBytes)
	}
}

func TestStatAssets(t *testing.T) {
	s := openT(t, Options{})
	present, gone := assetKey(1), assetKey(2)
	writeAsset(t, s, present, []byte("12345"))
	mustWrite(t, s, func(tx *Tx) error {
		sizes, missing, err := tx.StatAssets(ctx, []string{present, gone, present, gone})
		if err != nil {
			return err
		}
		if len(sizes) != 1 || sizes[present] != 5 || !slices.Equal(missing, []string{gone}) {
			t.Errorf("StatAssets = %v, missing %v; want {%s: 5}, [%s]", sizes, missing, present, gone)
		}
		for _, bad := range []string{"drr.db", "assets/../drr.db", "packs/0.gz"} {
			if _, _, err := tx.StatAssets(ctx, []string{bad}); err == nil {
				t.Errorf("StatAssets(%q) succeeded, want a refusal", bad)
			}
		}
		return nil
	})
	mustRead(t, s, func(tx *Tx) error {
		if _, _, err := tx.StatAssets(ctx, []string{present}); err == nil {
			t.Error("StatAssets on a read Tx succeeded: the gate needs the write lock")
		}
		return nil
	})
}

// The import-shaped insert (design §1.7; the shape the srr import left in
// the production store, spec §6): explicit ids with gaps, every article read,
// per-article fetched_at with a decrease, a shared key and a missing key.
func TestImportShapedInsert(t *testing.T) {
	s := openT(t, Options{})
	x := addFeed(t, s, "https://x.example/f", func(f *NewFeed) { f.ID = new(3) })
	y := addFeed(t, s, "https://y.example/f", func(f *NewFeed) { f.ID = new(7) })
	shared, missing := assetKey(1), assetKey(2)
	writeAsset(t, s, shared, make([]byte, 30))
	setRule(t, s, "all", "title=/./", 900)
	mustWrite(t, s, func(tx *Tx) error {
		sizes, gone, err := tx.StatAssets(ctx, []string{shared, missing})
		if err != nil {
			return err
		}
		if !slices.Equal(gone, []string{missing}) {
			t.Errorf("missing = %v", gone)
		}
		if err := tx.InsertArticles(ctx, []NewArticle{
			{ID: 0, Read: true, Prep: prepT(t, ArticleData{FeedID: x, FetchedAt: 100, Title: "zero", Content: img(shared)})},
			{ID: 2, Read: true, Prep: prepT(t, ArticleData{FeedID: y, FetchedAt: 90, Title: "two", Content: img(missing)})},
			{ID: 5, Read: true, Prep: prepT(t, ArticleData{FeedID: y, FetchedAt: 120, Title: "five", Content: img(shared)})},
		}, sizes); err != nil {
			return err
		}
		return tx.SetFetchedAt(ctx, 120)
	})
	rows := articleRows(t, s)
	if len(rows) != 3 || rows[0].ID != 0 || rows[1].ID != 2 || rows[2].ID != 5 || rows[1].FetchedAt != 90 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if !r.Read {
			t.Errorf("imported article %d is unread", r.ID)
		}
	}
	if n := queryInt(t, s, `SELECT count(*) FROM watch_hits WHERE rule = 'all' AND read = 1`); n != 3 ||
		queryInt(t, s, `SELECT count(*) FROM watch_hits`) != 3 {
		t.Errorf("hits: want exactly ids 0, 2 and 5, read")
	}
	if r, _ := watchRule(t, s, "all"); r.Total != 3 || r.Unread != 0 || r.Since != 900 {
		t.Errorf("rule = %+v, want total 3, unread 0, since 900", r)
	}
	fx, fy := feedRow(t, s, x), feedRow(t, s, y)
	if fx.Total != 1 || fx.Unread != 0 || fy.Total != 2 || fy.Unread != 0 {
		t.Errorf("counters x %d/%d y %d/%d", fx.Total, fx.Unread, fy.Total, fy.Unread)
	}
	refs := assetRefs(t, s)
	if r := refs[shared]; r.N != 2 || r.Size != 30 || int(r.Owner.Int64) != x {
		t.Errorf("shared = %+v, want n 2, size 30, owner %d (the lowest id's feed)", r, x)
	}
	if r := refs[missing]; r.N != 1 || r.Size != 0 || int(r.Owner.Int64) != y {
		t.Errorf("missing = %+v, want n 1, size 0, owner %d", r, y)
	}
	if fx.AssetBytes != 30 || fy.AssetBytes != 0 {
		t.Errorf("ab x %d y %d, want 30, 0", fx.AssetBytes, fy.AssetBytes)
	}
	var next AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) {
		next, err = tx.Append(ctx, 200, []*Prepared{prepT(t, ArticleData{FeedID: x, FetchedAt: 200, Title: "new"})}, nil)
		return err
	})
	if !slices.Equal(next.IDs, []int64{6}) {
		t.Errorf("first Append after the explicit ids allocated %v, want [6]", next.IDs)
	}
	requireClean(t, s)
}
