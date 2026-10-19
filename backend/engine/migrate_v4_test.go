package engine

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// oldRow is one article of a hand-built schema-2 or schema-3 store: its id,
// read flag, ★ Saved sequence (0: not saved) and record.
type oldRow struct {
	id    int64
	read  bool
	saved int64
	ad    ArticleData
}

// buildOldStore writes, by hand, the drr.db a schema-2 or schema-3 drr left
// in dir (D74, D76): schemaV1 with the pack columns dropped, isize and body
// on the articles row — body first when bodyFirst, the order a pre-fd6c41d
// build left (the production-size snapshot has it), isize first otherwise —
// article_assets, and at version 3 the two covering indexes. Feeds
// 0..feeds-1; the watch rule "news" with a hit per row whose title holds
// "news"; per row its FTS row, counters (cb by isize), article_assets rows
// and asset_refs (size 0, owned by the first referrer); the articles sequence
// at lastID (no row when lastID is -1). No migration code runs, so migration
// 4 is tested against the shape the old schemas really had. It returns each
// row's member.
func buildOldStore(t *testing.T, dir string, version int, bodyFirst bool, feeds int, rows []oldRow, lastID int64) map[int64][]byte {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(schemaV1 + dropV1Refs)
	cols := []string{
		`ALTER TABLE articles ADD COLUMN isize INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE articles ADD COLUMN body BLOB NOT NULL DEFAULT x''`,
	}
	if bodyFirst {
		slices.Reverse(cols)
	}
	for _, q := range cols {
		exec(q)
	}
	exec(`CREATE TABLE article_assets(article_id INTEGER NOT NULL, key TEXT NOT NULL,
  PRIMARY KEY(article_id, key)) WITHOUT ROWID`)
	if version >= 3 {
		exec(schemaV3)
	}
	exec(fmt.Sprintf("PRAGMA application_id = %d", ApplicationID))
	for f := range feeds {
		exec(`INSERT INTO feeds(id, url, title) VALUES (?, ?, ?)`, f, fmt.Sprintf("https://old.example/%d", f), fmt.Sprint("feed ", f))
	}
	exec(`INSERT INTO watch_rules(name, spec, since) VALUES ('news', 'title=/news/i', 0)`)
	members := map[int64][]byte{}
	var fetched int64
	for _, r := range rows {
		p := prepT(t, r.ad)
		members[r.id] = p.Member
		exec(`INSERT INTO articles(id, feed_id, fetched_at, published, title, lang, read, saved, isize, body)
VALUES (?, ?, ?, nullif(?, 0), ?, nullif(?, ''), ?, nullif(?, 0), ?, ?)`,
			r.id, r.ad.FeedID, r.ad.FetchedAt, r.ad.Published, r.ad.Title, r.ad.Lang, boolInt(r.read), r.saved, p.ISize, p.Member)
		exec(`INSERT INTO articles_fts(rowid, tf) VALUES (?, ?)`, r.id, Fold(r.ad.Title))
		exec(`UPDATE feeds SET total = total + 1, unread = unread + ?, cb = cb + ? WHERE id = ?`,
			boolInt(!r.read), p.ISize, r.ad.FeedID)
		if strings.Contains(strings.ToLower(r.ad.Title), "news") {
			exec(`INSERT INTO watch_hits(article_id, rule, read) VALUES (?, 'news', ?)`, r.id, boolInt(r.read))
			exec(`UPDATE watch_rules SET total = total + 1, unread = unread + ? WHERE name = 'news'`, boolInt(!r.read))
		}
		for _, k := range p.Keys {
			exec(`INSERT INTO article_assets(article_id, key) VALUES (?, ?)`, r.id, k)
			exec(`INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, ?, 0)
ON CONFLICT(key) DO UPDATE SET n = n + 1`, k, r.ad.FeedID)
		}
		fetched = max(fetched, r.ad.FetchedAt)
	}
	exec(`DELETE FROM sqlite_sequence WHERE name = 'articles'`)
	if lastID >= 0 {
		exec(`INSERT INTO sqlite_sequence(name, seq) VALUES ('articles', ?)`, lastID)
	}
	exec(`INSERT INTO settings(key, value) VALUES ('instance', '0123456789abcdef0123456789abcdef'),
		('gen', 0), ('rgen', 0), ('fetched_at', ?)`, fetched)
	exec(fmt.Sprintf("PRAGMA user_version = %d", version))
	return members
}

// incompressible is n bytes of hex digits from a SHA-256 chain: content whose
// gzip member is over a 4 KiB page at n ≳ 9,000, so its row spills to an
// overflow chain.
func incompressible(n int) string {
	var b strings.Builder
	sum := sha256.Sum256([]byte("drr"))
	for b.Len() < n {
		b.WriteString(hex.EncodeToString(sum[:]))
		sum = sha256.Sum256(sum[:])
	}
	return b.String()[:n]
}

// oldFixture is two feeds' rows: id 0 references two keys (one shared with id
// 1), id 1 is read, id 2 is saved and has a body over a page (an overflow
// chain), id 5 is empty. Ids 3 and 4 are freed below the top; with lastID 7,
// so are 6 and 7 above it, which only the sequence remembers.
func oldFixture() []oldRow {
	k1, k2 := assetKey(1), assetKey(2)
	return []oldRow{
		{id: 0, ad: ArticleData{FeedID: 0, FetchedAt: 1000, Title: "zero news", Content: img(k1, k2)}},
		{id: 1, read: true, ad: ArticleData{FeedID: 1, FetchedAt: 1000, Title: "one", Content: img(k1)}},
		{id: 2, saved: 1, ad: ArticleData{FeedID: 0, FetchedAt: 1000, Published: 900, Title: "two News", Lang: "en",
			Link: "https://old.example/2", Content: "<p>" + incompressible(20_000) + "</p>"}},
		{id: 5, ad: ArticleData{FeedID: 1, FetchedAt: 2000, Title: "five"}},
	}
}

// articlesIndexSQL is each index of the articles table as sqlite_schema
// holds it, by name: what a schema-3 store has, and what migration 4 must
// leave.
var articlesIndexSQL = map[string]string{
	"articles_feed":         "CREATE INDEX articles_feed      ON articles(feed_id, id)",
	"articles_unread":       "CREATE INDEX articles_unread    ON articles(feed_id, id) WHERE read = 0",
	"articles_unread_id":    "CREATE INDEX articles_unread_id ON articles(id) WHERE read = 0",
	"articles_saved":        "CREATE INDEX articles_saved     ON articles(saved) WHERE saved IS NOT NULL",
	"articles_feed_fetched": "CREATE INDEX articles_feed_fetched ON articles(feed_id, fetched_at)",
	"articles_id_feed":      "CREATE INDEX articles_id_feed ON articles(id, feed_id)",
}

// rawStrings runs a one-column text query on dir's drr.db through a read-only
// connection of its own: it reads a store no Open has migrated (or one a
// failed Open left).
func rawStrings(t *testing.T, dir, q string, args ...any) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The dumps a migration must leave unchanged: every article column but the
// body, the hits, the asset rows, the FTS rowids, the feeds' counters.
const (
	dumpArticlesSQL = `SELECT id || ' ' || feed_id || ' ' || fetched_at || ' ' || coalesce(published, '-') || ' ' ||
coalesce(title, '-') || ' ' || coalesce(lang, '-') || ' ' || read || ' ' || coalesce(saved, '-') || ' ' || isize
FROM articles ORDER BY id`
	dumpHitsSQL     = `SELECT article_id || ' ' || rule || ' ' || read FROM watch_hits ORDER BY article_id, rule`
	dumpAssetsSQL   = `SELECT article_id || ' ' || key FROM article_assets ORDER BY article_id, key`
	dumpFTSSQL      = `SELECT rowid FROM articles_fts ORDER BY rowid`
	dumpCountersSQL = `SELECT id || ' ' || total || ' ' || unread || ' ' || cb || ' ' || ab FROM feeds ORDER BY id`
	dumpIndexesSQL  = `SELECT name || ': ' || sql FROM sqlite_schema WHERE type = 'index' AND tbl_name = 'articles' ORDER BY name`
	dumpBodiesV3SQL = `SELECT id || ' ' || hex(body) FROM articles ORDER BY id`
)

// D77, Review Focus 5: migration 4 moves every body, byte for byte, from its
// articles row to its own bodies row, in one transaction: from a schema-3
// store (isize before body, production's order) and from a schema-2 store
// (body before isize, the order a pre-fd6c41d build left; migrations 3 and 4
// both run). The articles table is rebuilt without body, column for column
// in the old order otherwise; the six indexes are recreated exactly; the
// articles sequence keeps its value although the highest ids are gone (ids
// are never reused, D42); and every other table is untouched. The store is
// clean, integrity_check included, serves every body and takes appends above
// the sequence.
func TestMigrateV4CarriesEveryBody(t *testing.T) {
	for _, tc := range []struct {
		name      string
		version   int
		bodyFirst bool
		logs      []string
	}{
		{"from schema 3", 3, false, []string{`msg="migrating drr.db" from=3 to=4`}},
		{"from schema 2, body before isize", 2, true, []string{`msg="migrating drr.db" from=2 to=3`, `msg="migrating drr.db" from=3 to=4`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			members := buildOldStore(t, dir, tc.version, tc.bodyFirst, 2, oldFixture(), 7)
			before := map[string][]string{}
			for _, q := range []string{dumpArticlesSQL, dumpHitsSQL, dumpAssetsSQL, dumpFTSSQL, dumpCountersSQL, dumpIndexesSQL, dumpBodiesV3SQL} {
				before[q] = rawStrings(t, dir, q)
			}
			logs := captureSlog(t)
			s := openAt(t, dir, Options{Mode: Migrate})
			for _, want := range tc.logs {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the migration did not log %q:\n%s", want, logs.String())
				}
			}
			if v := queryInt(t, s, `PRAGMA user_version`); v != 4 {
				t.Errorf("user_version = %d, want 4", v)
			}
			if cols := queryStrings(t, s, `SELECT name FROM pragma_table_info('articles') ORDER BY cid`); !slices.Equal(cols,
				[]string{"id", "feed_id", "fetched_at", "published", "title", "lang", "read", "saved", "isize"}) {
				t.Errorf("articles columns = %q", cols)
			}
			if got := queryStrings(t, s, `SELECT sql FROM sqlite_schema WHERE name = 'bodies'`); !slices.Equal(got,
				[]string{"CREATE TABLE bodies(id INTEGER PRIMARY KEY, body BLOB NOT NULL)"}) {
				t.Errorf("bodies = %q", got)
			}
			if n := queryInt(t, s, `SELECT count(*) FROM sqlite_schema WHERE name LIKE 'articles_new%'`); n != 0 {
				t.Errorf("%d leftovers of the rebuild in sqlite_schema", n)
			}
			// Every index, by its exact definition: the six of a schema-3
			// store, which a schema-3 store had before and keeps.
			var wantIdx []string
			for name, q := range articlesIndexSQL {
				wantIdx = append(wantIdx, name+": "+q)
			}
			slices.Sort(wantIdx)
			if got := queryStrings(t, s, dumpIndexesSQL); !slices.Equal(got, wantIdx) {
				t.Errorf("articles indexes:\n got %q\nwant %q", got, wantIdx)
			}
			if tc.version == 3 && !slices.Equal(before[dumpIndexesSQL], wantIdx) {
				t.Errorf("premise: the schema-3 store's indexes are %q", before[dumpIndexesSQL])
			}
			for _, q := range []string{dumpArticlesSQL, dumpHitsSQL, dumpAssetsSQL, dumpFTSSQL, dumpCountersSQL} {
				if got := queryStrings(t, s, q); !slices.Equal(got, before[q]) {
					t.Errorf("%s changed:\n got %q\nwant %q", q, got, before[q])
				}
			}
			// The body bytes, compared as stored before and after.
			if got := queryStrings(t, s, `SELECT id || ' ' || hex(body) FROM bodies ORDER BY id`); !slices.Equal(got, before[dumpBodiesV3SQL]) {
				t.Errorf("bodies differ from the schema-3 rows' bodies")
			}
			if l := len(members[2]); l <= 4096 {
				t.Fatalf("premise: id 2's member is %d bytes, not over a page", l)
			}
			for _, r := range oldFixture() {
				if b, l := body(t, s, r.id); l != Found || !bytes.Equal(b, members[r.id]) {
					t.Errorf("Body(%d) = %d bytes, %d; want Found with its member", r.id, len(b), l)
				}
				mustRead(t, s, func(tx *Tx) error {
					if ad, ok, err := tx.Article(ctx, r.id); !ok || err != nil || ad != r.ad {
						t.Errorf("Article(%d) = %+v, %v, %v; want %+v", r.id, ad, ok, err, r.ad)
					}
					return nil
				})
			}
			var last int64
			mustRead(t, s, func(tx *Tx) (err error) { last, err = tx.LastID(ctx); return err })
			if last != 7 {
				t.Errorf("LastID = %d after the rebuild, want the sequence's 7 (max(id) is 5)", last)
			}
			for id, want := range map[int64]Located{3: Gone, 4: Gone, 6: Gone, 7: Gone, 8: Missing} {
				if _, l := body(t, s, id); l != want {
					t.Errorf("Body(%d) = %d, want %d", id, l, want)
				}
			}
			if got := queryStrings(t, s, `PRAGMA integrity_check`); !slices.Equal(got, []string{"ok"}) {
				t.Errorf("integrity_check = %q", got)
			}
			requireClean(t, s)
			if r := phase(t, s, 3000, 1, "after news"); !slices.Equal(r.IDs, []int64{8}) {
				t.Errorf("first Append after the migration allocated %v, want [8]", r.IDs)
			}
			requireClean(t, s)
		})
	}
}

// The articles sequence survives the rebuild in each of its states: a store
// whose every article was deleted keeps its sequence (the DROP TABLE deletes
// the row, and the new table, empty, would create none), and a store that
// never had an article gets none (its first article is still id 0).
func TestMigrateV4KeepsTheArticlesSequence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lastID   int64
		wantNext int64
	}{
		{"every article deleted", 4, 5},
		{"never an article", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			buildOldStore(t, dir, 3, false, 1, nil, tc.lastID)
			s := openAt(t, dir, Options{Mode: Migrate})
			var last int64
			mustRead(t, s, func(tx *Tx) (err error) { last, err = tx.LastID(ctx); return err })
			if last != tc.lastID {
				t.Errorf("LastID = %d, want %d", last, tc.lastID)
			}
			if tc.lastID >= 0 {
				if _, l := body(t, s, tc.lastID); l != Gone {
					t.Errorf("Body(%d) = %d, want Gone", tc.lastID, l)
				}
			}
			requireClean(t, s)
			if r := phase(t, s, 3000, 0, "first"); !slices.Equal(r.IDs, []int64{tc.wantNext}) {
				t.Errorf("first Append allocated %v, want [%d]", r.IDs, tc.wantNext)
			}
		})
	}
}

// Migration 4 is a table rebuild (spec §3.4): it runs under foreign_keys=OFF
// and checks foreign_key_check before its COMMIT. An article whose feed does
// not exist (written while the pragma was off) fails it, and the
// transaction rolls back: the store stays at version 3 with its bodies in
// the articles rows and no bodies table.
func TestMigrateV4RefusesAForeignKeyViolation(t *testing.T) {
	dir := t.TempDir()
	buildOldStore(t, dir, 3, false, 2, oldFixture(), 7)
	rawExec(t, dir, `UPDATE articles SET feed_id = 99 WHERE id = 5`)
	bodiesBefore := rawStrings(t, dir, dumpBodiesV3SQL)
	s, err := Open(ctx, dir, Options{Mode: Migrate})
	if err == nil {
		_ = s.Close()
		t.Fatal("Open(Migrate) over a dangling feed_id succeeded")
	}
	if !strings.Contains(err.Error(), "migration 4: foreign key violation after migration: articles row 5 references a missing feeds") {
		t.Errorf("Open(Migrate) = %v, want migration 4's foreign key violation naming articles row 5", err)
	}
	if got := rawStrings(t, dir, `SELECT CAST(user_version AS TEXT) FROM pragma_user_version`); !slices.Equal(got, []string{"3"}) {
		t.Errorf("user_version after the failed migration = %q, want 3", got)
	}
	if got := rawStrings(t, dir, `SELECT name FROM sqlite_schema WHERE name IN ('bodies', 'articles_new')`); len(got) != 0 {
		t.Errorf("the rolled-back migration left %q", got)
	}
	if got := rawStrings(t, dir, dumpBodiesV3SQL); !slices.Equal(got, bodiesBefore) {
		t.Error("the rolled-back migration changed the articles rows' bodies")
	}
}

// Migration 4 logs its progress at Info as migration 2 does: a line every
// migrateProgressEvery bodies and one for the last body when the count is
// not a multiple of it, each with the total, in order. A store with no
// article logs none.
func TestMigrateV4LogsItsProgress(t *testing.T) {
	for _, tc := range []struct {
		every int
		rows  []oldRow
		want  []string
	}{
		{3, oldFixture(), []string{"done=3 of=4", "done=4 of=4"}},
		{2, oldFixture(), []string{"done=2 of=4", "done=4 of=4"}},
		{10_000, oldFixture(), []string{"done=4 of=4"}},
		{10_000, nil, nil},
	} {
		t.Run(fmt.Sprintf("every %d, %d rows", tc.every, len(tc.rows)), func(t *testing.T) {
			prev := migrateProgressEvery
			migrateProgressEvery = tc.every
			t.Cleanup(func() { migrateProgressEvery = prev })
			dir := t.TempDir()
			buildOldStore(t, dir, 3, false, 2, tc.rows, 7)
			logs := captureSlog(t)
			openAt(t, dir, Options{Mode: Migrate})
			var got []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if _, rest, ok := strings.Cut(line, `msg="migrating bodies" `); ok {
					got = append(got, rest)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("progress lines = %q, want %q:\n%s", got, tc.want, logs.String())
			}
		})
	}
}

// Migration 4's statements over the old articles table read it by rowid, in
// id order, and never through a temp b-tree: the id list walks the covering
// articles_id_feed, the copy of the other columns is one walk of the table,
// and each body slice is a rowid range, moved and then deleted. EXPLAINed on
// a schema-3 store before the migration runs.
func TestPlanMigrateV4(t *testing.T) {
	dir := t.TempDir()
	buildOldStore(t, dir, 3, false, 2, oldFixture(), 7)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	plan := func(q string, args ...any) []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, detail)
		}
		return lines
	}
	for _, r := range []planRow{
		{"migration 4's id list", migrateV4IDsSQL, nil, wantPlan(`SCAN articles USING COVERING INDEX articles_id_feed`)},
		{"migration 4's body slice", migrateV4BodiesSQL, []any{0, 9}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid>\? AND rowid<\?\)`)},
		{"migration 4's slice delete", migrateV4FreeSQL, []any{0, 9}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid>\? AND rowid<\?\)`)},
		{"migration 4's row copy", migrateV4RowsSQL, nil, wantPlan(`SCAN articles`)},
	} {
		assertPlan(t, r.name, plan(r.sql, r.args...), r.want)
	}
}
