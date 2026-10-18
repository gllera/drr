package engine

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// v1Row is one article of a hand-built schema-1 store: its id, the pack its
// member was appended to, its read flag and its record.
type v1Row struct {
	id   int64
	pack int64
	read bool
	ad   ArticleData
}

// v1Placed is where buildV1Store put a row's member, and the member itself.
type v1Placed struct {
	v1Row
	off  int64
	prep *Prepared
}

// buildV1Store writes, by hand, the data dir a schema-1 drr left in dir:
// drr.db with schemaV1, the v1 settings rows (pack and pack_size included),
// application_id and user_version 1, feeds 0..feeds-1, each row with its
// pack/off/len, FTS row and counters (cb by ISIZE, asset_refs of size 0 owned
// by the first referrer), the articles sequence at lastID, and packs/<n>.gz
// holding the members in rows' order. No migration code is involved, so the
// migration is tested against the shape schema 1 really had.
func buildV1Store(t *testing.T, dir string, feeds int, rows []v1Row, lastID int64) []v1Placed {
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
	exec(schemaV1)
	exec(fmt.Sprintf("PRAGMA application_id = %d", ApplicationID))
	for f := range feeds {
		exec(`INSERT INTO feeds(id, url, title) VALUES (?, ?, ?)`, f, fmt.Sprintf("https://v1.example/%d", f), fmt.Sprint("feed ", f))
	}
	packs := map[int64][]byte{}
	var (
		out      []v1Placed
		lastPack int64
		fetched  int64
	)
	for _, r := range rows {
		p := prepT(t, r.ad)
		off := int64(len(packs[r.pack]))
		packs[r.pack] = append(packs[r.pack], p.Member...)
		exec(`INSERT INTO articles(id, feed_id, fetched_at, published, title, lang, pack, off, len, read)
VALUES (?, ?, ?, nullif(?, 0), ?, nullif(?, ''), ?, ?, ?, ?)`,
			r.id, r.ad.FeedID, r.ad.FetchedAt, r.ad.Published, r.ad.Title, r.ad.Lang, r.pack, off, len(p.Member), boolInt(r.read))
		exec(`INSERT INTO articles_fts(rowid, tf) VALUES (?, ?)`, r.id, Fold(r.ad.Title))
		exec(`UPDATE feeds SET total = total + 1, unread = unread + ?, cb = cb + ? WHERE id = ?`,
			boolInt(!r.read), p.ISize, r.ad.FeedID)
		for _, k := range p.Keys {
			exec(`INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, ?, 0)
ON CONFLICT(key) DO UPDATE SET n = n + 1`, k, r.ad.FeedID)
		}
		lastPack, fetched = max(lastPack, r.pack), max(fetched, r.ad.FetchedAt)
		out = append(out, v1Placed{v1Row: r, off: off, prep: p})
	}
	exec(`UPDATE sqlite_sequence SET seq = ? WHERE name = 'articles'`, lastID)
	exec(`INSERT INTO settings(key, value) VALUES ('instance', '0123456789abcdef0123456789abcdef'),
		('gen', 0), ('rgen', 0), ('fetched_at', ?), ('pack', ?), ('pack_size', ?)`, fetched, lastPack, len(packs[lastPack]))
	exec(`PRAGMA user_version = 1`)
	if err := os.MkdirAll(filepath.Join(dir, "packs"), 0o750); err != nil {
		t.Fatal(err)
	}
	for n, b := range packs {
		if err := os.WriteFile(v1PackPath(dir, n), b, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func v1PackPath(dir string, pack int64) string {
	return filepath.Join(dir, "packs", fmt.Sprintf("%d.gz", pack))
}

// v1Fixture is three feeds' rows across packs/0.gz and packs/1.gz, in the
// order they were appended (not id order: the migration must not rely on
// either). Id 3 ends exactly at 0.gz's end; id 1 starts 1.gz at offset 0;
// ids 0 and 1 share assetKey(1); ids 2 and 5 reference nothing; ids 4 and 6
// are freed (the sequence is at 6).
func v1Fixture() []v1Row {
	k1, k2, k3 := assetKey(1), assetKey(2), assetKey(3)
	return []v1Row{
		{id: 0, pack: 0, ad: ArticleData{FeedID: 0, FetchedAt: 1000, Title: "zero", Content: img(k1, k2)}},
		{id: 3, pack: 0, ad: ArticleData{FeedID: 0, FetchedAt: 1000, Title: "three", Content: img(k3, k3)}},
		{id: 1, pack: 1, read: true, ad: ArticleData{FeedID: 1, FetchedAt: 1000, Title: "one", Content: img(k1)}},
		{id: 2, pack: 1, ad: ArticleData{FeedID: 2, FetchedAt: 1000, Title: "two", Content: "<p>no media</p>"}},
		{id: 5, pack: 1, ad: ArticleData{FeedID: 1, FetchedAt: 2000, Published: 1500, Title: "five", Lang: "en",
			Link: "https://v1.example/5", Content: "<p>five</p>"}},
	}
}

// queryStrings runs a one-column text query in a read transaction.
func queryStrings(t *testing.T, s *Store, q string, args ...any) []string {
	t.Helper()
	var out []string
	mustRead(t, s, func(tx *Tx) (err error) {
		out, err = queryAll(ctx, tx.tx, func(r *sql.Rows, v *string) error { return r.Scan(v) }, q, args...)
		return err
	})
	return out
}

// D74, the storage-collapse spec §2.3: migration 2 copies every member out of
// the packs into its row, byte for byte, with its ISIZE and its asset keys,
// drops the pack columns and settings; migrations run to the latest, so the
// store ends at version 3 (D76).
func TestMigrateV2CarriesEveryMember(t *testing.T) {
	dir := t.TempDir()
	placed := buildV1Store(t, dir, 3, v1Fixture(), 6)
	if st, err := os.Stat(v1PackPath(dir, 0)); err != nil || st.Size() != placed[1].off+int64(len(placed[1].prep.Member)) {
		t.Fatalf("premise: id 3 ends packs/0.gz exactly (%v, %v)", st, err)
	}
	packsBefore := readTree(t, filepath.Join(dir, "packs"))
	if len(packsBefore) != 2 {
		t.Fatalf("premise: packs/ holds %d files, want 0.gz and 1.gz", len(packsBefore))
	}
	logs := captureSlog(t)
	s := openAt(t, dir, Options{Mode: Migrate})
	if want := `msg="migrating drr.db" from=1 to=2`; !strings.Contains(logs.String(), want) {
		t.Errorf("the migration did not log %q:\n%s", want, logs.String())
	}
	if n := strings.Count(logs.String(), "once a backup exists"); n != 1 ||
		!strings.Contains(logs.String(), "remove "+filepath.Join(dir, "packs")+" once a backup exists") {
		t.Errorf("logged %d packs/ notes, want one naming %s/packs:\n%s", n, dir, logs.String())
	}
	if packsAfter := readTree(t, filepath.Join(dir, "packs")); !maps.EqualFunc(packsBefore, packsAfter, bytes.Equal) {
		t.Errorf("the migration changed packs/: %d files before, %d after, or their bytes", len(packsBefore), len(packsAfter))
	}

	if v := queryInt(t, s, `PRAGMA user_version`); v != 3 {
		t.Errorf("user_version = %d, want 3", v)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND name IN ('articles_feed_fetched', 'articles_id_feed')`); n != 2 {
		t.Errorf("%d of the 2 migration-3 indexes exist, want 2", n)
	}
	cols := queryStrings(t, s, `SELECT name FROM pragma_table_info('articles')`)
	for _, c := range []string{"body", "isize"} {
		if !slices.Contains(cols, c) {
			t.Errorf("articles has no %s column: %v", c, cols)
		}
	}
	for _, c := range []string{"pack", "off", "len"} {
		if slices.Contains(cols, c) {
			t.Errorf("articles still has the %s column: %v", c, cols)
		}
	}
	requireIsizeBeforeBody(t, s)
	type bodyRow struct {
		id    int64
		body  []byte
		isize int64
	}
	var rows []bodyRow
	mustRead(t, s, func(tx *Tx) (err error) {
		rows, err = queryAll(ctx, tx.tx, func(r *sql.Rows, b *bodyRow) error { return r.Scan(&b.id, &b.body, &b.isize) },
			`SELECT id, body, isize FROM articles ORDER BY id`)
		return err
	})
	byID := map[int64]v1Placed{}
	for _, p := range placed {
		byID[p.id] = p
	}
	if len(rows) != len(placed) {
		t.Fatalf("%d rows after the migration, want %d", len(rows), len(placed))
	}
	for _, r := range rows {
		p := byID[r.id]
		raw, _ := EncodeMember(p.ad)
		if !bytes.Equal(r.body, p.prep.Member) {
			t.Errorf("article %d: body is not its member's bytes", r.id)
		}
		if r.isize != int64(len(raw)) {
			t.Errorf("article %d: isize %d, want len(EncodeMember) %d", r.id, r.isize, len(raw))
		}
	}
	got := queryStrings(t, s, `SELECT article_id || ' ' || key FROM article_assets ORDER BY article_id, key`)
	want := []string{"0 " + assetKey(1), "0 " + assetKey(2), "1 " + assetKey(1), "3 " + assetKey(3)}
	if !slices.Equal(got, want) {
		t.Errorf("article_assets = %q, want %q", got, want)
	}
	if keys := queryStrings(t, s, `SELECT key FROM settings WHERE key IN ('pack', 'pack_size')`); len(keys) != 0 {
		t.Errorf("settings still holds %v", keys)
	}
	for _, p := range placed {
		if b, l := body(t, s, p.id); l != Found || !bytes.Equal(b, p.prep.Member) {
			t.Errorf("Body(%d) = %d bytes, %d; want Found with its member", p.id, len(b), l)
		}
		mustRead(t, s, func(tx *Tx) error {
			if ad, ok, err := tx.Article(ctx, p.id); !ok || err != nil || ad != p.ad {
				t.Errorf("Article(%d) = %+v, %v, %v; want %+v", p.id, ad, ok, err, p.ad)
			}
			return nil
		})
	}
	for id, want := range map[int64]Located{4: Gone, 6: Gone, 7: Missing} {
		if _, l := body(t, s, id); l != want {
			t.Errorf("Body(%d) = %d, want %d", id, l, want)
		}
	}
	requireClean(t, s)
	// The migrated store takes appends: ids continue above the sequence.
	if r := phase(t, s, 3000, 2, "after"); !slices.Equal(r.IDs, []int64{7}) {
		t.Errorf("first Append after the migration allocated %v, want [7]", r.IDs)
	}
	requireClean(t, s)
}

// A member the migration cannot read or inflate fails it with an error naming
// the article; the transaction rolls back and the store stays at version 1,
// pack columns and all.
func TestMigrateV2RefusesAnUnreadableMember(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, dir string, placed []v1Placed)
		want   string
	}{
		{"pack truncated under its last row", func(t *testing.T, dir string, placed []v1Placed) {
			fi, err := os.Stat(v1PackPath(dir, 0))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(v1PackPath(dir, 0), fi.Size()-5); err != nil {
				t.Fatal(err)
			}
		}, fmt.Sprintf("article 3: member at pack 0 offset %d: length %d ends past the file's end (%d bytes)",
			v1Fixture3Off(t), v1FixtureLen(t, 1), v1Fixture3Off(t)+v1FixtureLen(t, 1)-5)},
		{"row length past its pack's end", func(t *testing.T, dir string, placed []v1Placed) {
			// A damaged len must be refused before it sizes a buffer.
			rawExec(t, dir, `UPDATE articles SET len = ? WHERE id = 2`, int64(1)<<62)
		}, fmt.Sprintf("article 2: member at pack 1 offset %d: length %d ends past the file's end (%d bytes)",
			v1FixtureLen(t, 2), int64(1)<<62, v1FixtureLen(t, 2)+v1FixtureLen(t, 3)+v1FixtureLen(t, 4))},
		{"member that does not inflate", func(t *testing.T, dir string, placed []v1Placed) {
			b, err := os.ReadFile(v1PackPath(dir, 1))
			if err != nil {
				t.Fatal(err)
			}
			p := placed[3] // id 2, the middle of 1.gz
			copy(b[p.off+10:], "garbage!")
			if err := os.WriteFile(v1PackPath(dir, 1), b, 0o640); err != nil {
				t.Fatal(err)
			}
		}, "article 2: member at pack 1 offset "},
		{"pack missing", func(t *testing.T, dir string, placed []v1Placed) {
			if err := os.Remove(v1PackPath(dir, 1)); err != nil {
				t.Fatal(err)
			}
		}, "article 1: member at pack 1 offset 0: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			placed := buildV1Store(t, dir, 3, v1Fixture(), 6)
			tc.damage(t, dir, placed)
			logs := captureSlog(t)
			s, err := Open(ctx, dir, Options{Mode: Migrate})
			if err == nil {
				_ = s.Close()
				t.Fatal("Open(Migrate) over a damaged member succeeded")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Open(Migrate) = %v, want an error containing %q", err, tc.want)
			}
			if strings.Contains(logs.String(), "once a backup exists") {
				t.Errorf("a migration that rolled back logged the packs/ note:\n%s", logs.String())
			}
			raw, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName)+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			var uv, packCol, assets int
			if err := raw.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&uv); err != nil {
				t.Fatal(err)
			}
			if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('articles') WHERE name = 'pack'`).Scan(&packCol); err != nil {
				t.Fatal(err)
			}
			if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = 'article_assets'`).Scan(&assets); err != nil {
				t.Fatal(err)
			}
			if uv != 1 || packCol != 1 || assets != 0 {
				t.Errorf("after the failed migration: user_version %d, pack column %d, article_assets %d; want 1, 1, 0", uv, packCol, assets)
			}
		})
	}
}

// The packs/ note is migration 2's, logged by the process that applied it:
// a later migration on a store already at version 2 does not repeat it, even
// while packs/ is still there.
func TestPacksNoteOnlyWhenMigrationTwoApplies(t *testing.T) {
	dir := t.TempDir()
	buildV1Store(t, dir, 3, v1Fixture(), 6)
	logs := captureSlog(t)
	s, err := Open(ctx, dir, Options{Mode: Migrate})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if n := strings.Count(logs.String(), "once a backup exists"); n != 1 {
		t.Fatalf("premise: migration 2 logged %d packs/ notes, want 1:\n%s", n, logs.String())
	}
	withMigration(t, migration{version: SchemaVersion + 1, up: func(context.Context, *sql.Tx, string) error { return nil }})
	logs.Reset()
	openAt(t, dir, Options{Mode: Migrate})
	if strings.Contains(logs.String(), "once a backup exists") {
		t.Errorf("migration %d repeated migration 2's packs/ note:\n%s", SchemaVersion+1, logs.String())
	}
}

// v1FixtureLen is the member length buildV1Store gives v1Fixture()[i].
func v1FixtureLen(t *testing.T, i int) int64 {
	t.Helper()
	return int64(len(prepT(t, v1Fixture()[i].ad).Member))
}

// rawExec runs q on the data dir's drr.db through a connection of its own:
// it damages a hand-built schema-1 store before any Open sees it.
func rawExec(t *testing.T, dir, q string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// readTree returns every regular file under dir by its path relative to dir.
func readTree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	tree := os.DirFS(dir)
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out[p], err = fs.ReadFile(tree, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// v1Fixture3Off is the offset buildV1Store gives id 3 in packs/0.gz: right
// after id 0's member.
func v1Fixture3Off(t *testing.T) int64 {
	t.Helper()
	return int64(len(prepT(t, v1Fixture()[0].ad).Member))
}

// A fresh store runs migrations 1 to 3 on empty tables: version 3, the
// article_assets table, isize before body, and no packs/ directory. It logs
// no "migrating drr.db" line, which is for existing data (D74), and no
// progress: there is no article to migrate.
func TestFreshStoreIsSchemaThree(t *testing.T) {
	logs := captureSlog(t)
	s := openT(t, Options{})
	for _, unwanted := range []string{"migrating drr.db", "migrating articles"} {
		if strings.Contains(logs.String(), unwanted) {
			t.Errorf("opening a fresh store logged %q:\n%s", unwanted, logs.String())
		}
	}
	if v := queryInt(t, s, `PRAGMA user_version`); v != 3 {
		t.Errorf("user_version = %d, want 3", v)
	}
	requireIsizeBeforeBody(t, s)
	if n := queryInt(t, s, `SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'article_assets'`); n != 1 {
		t.Error("a fresh store has no article_assets table")
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), "packs")); !os.IsNotExist(err) {
		t.Errorf("a fresh store has a packs/ directory: %v", err)
	}
}

// requireIsizeBeforeBody fails unless articles stores isize before body
// (D74): SQLite reads a row's columns in order, so an isize after the blob
// would walk the body's overflow chain in every statement that reads it.
func requireIsizeBeforeBody(t *testing.T, s *Store) {
	t.Helper()
	const q = `SELECT cid FROM pragma_table_info('articles') WHERE name = ?`
	if isize, body := queryInt(t, s, q, "isize"), queryInt(t, s, q, "body"); isize >= body {
		t.Errorf("articles has isize at column %d and body at %d, want isize first", isize, body)
	}
}

// Migration 2 logs its progress at Info: a line every migrateProgressEvery
// articles and one for the last article when the count is not a multiple of
// it, each with the total, in order. A count that is a multiple ends on its
// last regular line, logged once.
func TestMigrateV2LogsItsProgress(t *testing.T) {
	for _, tc := range []struct {
		every int
		want  []string
	}{
		{2, []string{"done=2 of=5", "done=4 of=5", "done=5 of=5"}},
		{5, []string{"done=5 of=5"}},
		{10_000, []string{"done=5 of=5"}},
	} {
		t.Run(fmt.Sprint("every ", tc.every), func(t *testing.T) {
			prev := migrateProgressEvery
			migrateProgressEvery = tc.every
			t.Cleanup(func() { migrateProgressEvery = prev })
			dir := t.TempDir()
			buildV1Store(t, dir, 3, v1Fixture(), 6)
			logs := captureSlog(t)
			openAt(t, dir, Options{Mode: Migrate})
			var got []string
			for _, line := range strings.Split(logs.String(), "\n") {
				if _, rest, ok := strings.Cut(line, `msg="migrating articles" `); ok {
					got = append(got, rest)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("progress lines = %q, want %q:\n%s", got, tc.want, logs.String())
			}
		})
	}
}
