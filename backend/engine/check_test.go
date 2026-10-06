package engine

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkStore is a store exercising every counter the check recounts: two
// feeds across two packs, a watch rule with read and unread hits, own,
// shared and feed-supplied asset keys, a saved article, an expired article
// and a deleted feed.
type checkStore struct {
	s          *Store
	a, b       int
	ids        []int64
	own, plain string // assetKey(1), an own key; assetKey(2), feed-supplied (size 0)
}

func newCheckStore(t *testing.T) checkStore {
	t.Helper()
	s := openT(t, Options{RotateSize: 400})
	c := checkStore{s: s, own: assetKey(1), plain: assetKey(2)}
	c.a = addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	c.b = addFeed(t, s, "https://a.example/b")
	gone := addFeed(t, s, "https://a.example/gone")
	setRule(t, s, "news", "title=/news/i", 1)
	writeAsset(t, s, c.own, make([]byte, 64))
	appendAt(t, s, 1000, map[string]int64{c.own: 64}, ArticleData{FeedID: c.a, Title: "old news", Content: img(c.own)})
	c.ids = appendAt(t, s, 1000+2*day, map[string]int64{c.own: 64},
		ArticleData{FeedID: c.a, Title: "News one", Content: img(c.own, c.plain)},
		ArticleData{FeedID: c.b, Title: "two", Content: img(c.own), Link: "https://b.example/2"},
		ArticleData{FeedID: c.b, Title: "News three", Lang: "en"},
		ArticleData{FeedID: gone, Title: "gone news", Content: img(c.plain)},
		ArticleData{FeedID: c.b, Title: "four " + strings.Repeat("padding ", 30)})
	mustWrite(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, []int64{c.ids[0], c.ids[2]}, true); err != nil {
			return err
		}
		if _, _, err := tx.SetSaved(ctx, c.ids[1], true); err != nil {
			return err
		}
		if _, err := tx.Expire(ctx, 1000+2*day, ExpireBudget); err != nil {
			return err
		}
		_, err := tx.DeleteFeed(ctx, gone)
		return err
	})
	c.ids = []int64{c.ids[0], c.ids[1], c.ids[2], c.ids[4]}
	if st := settingsOf(t, s); st.Pack == 0 {
		t.Fatal("premise: the check store spans more than one pack")
	}
	return c
}

func TestCheckIsCleanOnAStoreThatWentThroughEveryOperation(t *testing.T) {
	c := newCheckStore(t)
	requireClean(t, c.s)
}

// Spec §2.4 (store check's row↔member comparison): a dateless, titleless,
// langless, linkless, empty article — with id 0 — must not read as drift, and
// gets its FTS row.
func TestCheckIsCleanOnSparseArticles(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	ids := appendAt(t, s, 1000, nil,
		ArticleData{FeedID: feed},
		ArticleData{FeedID: feed, Title: "!!!"}, // folds to nothing
		ArticleData{FeedID: feed, Published: 5, Lang: "en", Link: "l"})
	if ids[0] != 0 {
		t.Fatalf("premise: the first id is %d", ids[0])
	}
	requireClean(t, s)
}

// Each check fires on its injected corruption (design §1.4's table).
func TestCheckFindsEachCorruption(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inject func(t *testing.T, c checkStore)
		want   string
	}{
		{"feed total", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET total = total + 1 WHERE id = ?`, c.b)
		}, "total"},
		{"feed unread", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET unread = unread - 1 WHERE id = ?`, c.b)
		}, "unread"},
		{"feed cb", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET cb = cb + 3 WHERE id = ?`, c.a)
		}, "cb"},
		{"missing FTS row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `DELETE FROM articles_fts WHERE rowid = ?`, c.ids[1])
		}, "has no FTS row"},
		{"FTS row with no article", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO articles_fts(rowid, tf) VALUES (999, 'ghost')`)
		}, "FTS row 999 has no article"},
		{"row and member disagree", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE articles SET title = 'other' WHERE id = ?`, c.ids[1])
		}, "disagree"},
		{"row past the file's end", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE articles SET len = len + 100000 WHERE id = ?`, c.ids[3])
		}, "past the file's end"},
		{"row past the current pack's committed size", func(t *testing.T, c checkStore) {
			st := settingsOf(t, c.s)
			rows := articleRows(t, c.s)
			last := rows[len(rows)-1]
			if last.Pack != st.Pack || last.Off+last.Len != st.PackSize {
				t.Fatalf("premise: the last article (%+v) does not end the current pack (%+v)", last, st)
			}
			f, err := os.OpenFile(packPath(c.s.packs.dir, st.Pack), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte("residue")); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			exec(t, c.s, `UPDATE articles SET len = len + 5 WHERE id = ?`, last.ID)
		}, "past the current pack's committed size"},
		{"rule counters", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE watch_rules SET unread = unread + 2`)
		}, "watch rule"},
		{"asset_refs.n", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE asset_refs SET n = n + 1 WHERE key = ?`, c.own)
		}, "asset key " + assetKey(1)},
		{"ab of a feed that owns nothing", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET ab = 5 WHERE id = ?`, c.b)
		}, "ab 5, owner sum 0"},
		{"a hit for a missing rule", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (?, 'ghost', 0)`, c.ids[1])
		}, `rule "ghost"`},
		{"hit read mismatch", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE watch_hits SET read = 1 - read WHERE article_id = ?`, c.ids[2])
		}, "disagree with their article's read flag"},
		{"orphan hit", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (999, 'news', 0)`)
		}, "an article that does not exist"},
		{"invalid key row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES ('drr.db', 0, 0, 1)`)
		}, `"drr.db" is not an asset key`},
		{"row in a pack above the current one", func(t *testing.T, c checkStore) {
			st := settingsOf(t, c.s)
			rows := articleRows(t, c.s)
			last := rows[len(rows)-1]
			m, err := c.s.ReadMember(last.Pack, last.Off, last.Len)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(packPath(c.s.packs.dir, st.Pack+1), m, 0o640); err != nil {
				t.Fatal(err)
			}
			exec(t, c.s, `UPDATE articles SET pack = ?, off = 0 WHERE id = ?`, st.Pack+1, last.ID)
		}, "is above the current pack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCheckStore(t)
			tc.inject(t, c)
			r := checkOf(t, c.s)
			if r.OK() || !strings.Contains(strings.Join(r.Errors, "\n"), tc.want) {
				t.Errorf("errors = %q, want one containing %q", r.Errors, tc.want)
			}
		})
	}
}

// A key referenced by live articles with no row is a warning, never an
// error (§3.5: kept, never unlinked).
func TestCheckWarnsOnAReferencedKeyWithNoRow(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `DELETE FROM asset_refs WHERE key = ?`, c.plain) // size 0: no ab moves
	r := checkOf(t, c.s)
	if !r.OK() || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], c.plain) {
		t.Errorf("report = %+v, want OK with one warning naming %s", r, c.plain)
	}
}

// Crash residue — bytes past pack_size, a pack numbered above pack — is a
// warning, never an error.
func TestCheckReportsResidueAsAWarning(t *testing.T) {
	c := newCheckStore(t)
	st := settingsOf(t, c.s)
	f, err := os.OpenFile(packPath(c.s.packs.dir, st.Pack), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("residue")); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(packPath(c.s.packs.dir, st.Pack+1), []byte("orphan"), 0o640); err != nil {
		t.Fatal(err)
	}
	r := checkOf(t, c.s)
	if !r.OK() || len(r.Warnings) != 2 {
		t.Errorf("report = %+v, want OK with two residue warnings", r)
	}
}

// Repair fixes every repairable drift at once (D44): counters, FTS, the hit
// mirror and orphan hits, asset_refs.n of existing rows (an unreferenced row
// goes to 0 and is swept) and ab; it creates no asset_refs row and bumps gen
// and rgen.
func TestRepairFixesEveryRepairableDrift(t *testing.T) {
	c := newCheckStore(t)
	unref := assetKey(7)
	writeAsset(t, c.s, unref, []byte("x"))
	exec(t, c.s, `UPDATE feeds SET total = total + 1, unread = unread + 1, cb = cb + 9, ab = ab + 4 WHERE id = ?`, c.b)
	exec(t, c.s, `DELETE FROM articles_fts WHERE rowid = ?`, c.ids[1])
	exec(t, c.s, `INSERT INTO articles_fts(rowid, tf) VALUES (999, 'ghost')`)
	exec(t, c.s, `UPDATE asset_refs SET n = n + 2 WHERE key = ?`, c.own)
	exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 3, ?, 1)`, unref, c.a)
	exec(t, c.s, `DELETE FROM asset_refs WHERE key = ?`, c.plain)
	exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (?, 'ghost', 0), (999, 'news', 0)`, c.ids[1])
	exec(t, c.s, `UPDATE watch_hits SET read = 1 - read WHERE article_id = ?`, c.ids[2])
	exec(t, c.s, `UPDATE watch_rules SET total = total + 5`)
	before := settingsOf(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Repaired) == 0 {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("repair left errors or repaired nothing:\n%s", b.String())
	}
	refs := assetRefs(t, c.s)
	if _, ok := refs[unref]; ok {
		t.Error("the unreferenced row survived the repair's sweep")
	}
	if _, ok := refs[c.plain]; ok {
		t.Error("repair created an asset_refs row")
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], c.plain) {
		t.Errorf("warnings = %q, want the row-less referenced key", r.Warnings)
	}
	after := settingsOf(t, c.s)
	if after.Gen != before.Gen+1 || after.RGen != before.RGen+1 {
		t.Errorf("gen/rgen %d/%d → %d/%d, want each +1", before.Gen, before.RGen, after.Gen, after.RGen)
	}
}

// What a recount cannot fix stays an error after a repair: a row that
// disagrees with its member (the member is the truth; v1 has no rebuild) and
// a row naming no asset key (never unlinked).
func TestRepairLeavesWhatItCannotFix(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `UPDATE articles SET title = 'other' WHERE id = ?`, c.ids[1])
	exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES ('../x', 1, 0, 1)`)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.Errors, "\n")
	if !strings.Contains(joined, "disagree") || !strings.Contains(joined, `"../x" is not an asset key`) || len(r.Errors) != 2 {
		t.Errorf("errors after repair = %q", r.Errors)
	}
}

// D44: an unreadable live member refuses the repair with no writes — a recount
// missing its keys would zero a shared asset's n and the sweep would unlink
// media a live article references.
func TestRepairRefusesWithAnUnreadableLiveMember(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `UPDATE feeds SET total = total + 1 WHERE id = ?`, c.b) // a drift it would otherwise fix
	corruptMember(t, c.s, c.ids[1])                                      // feed b's article referencing own
	before := settingsOf(t, c.s)
	ownBefore := assetRefs(t, c.s)[c.own]
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.OK() || len(r.Repaired) != 0 || !strings.HasPrefix(r.Errors[0], "repair refused") {
		t.Fatalf("report = %+v, want a refusal", r)
	}
	if !strings.Contains(strings.Join(r.Errors, "\n"), "unreadable") {
		t.Errorf("the refusal does not name the unreadable member: %q", r.Errors)
	}
	if after := settingsOf(t, c.s); after != before {
		t.Errorf("settings changed %+v → %+v", before, after)
	}
	if got := assetRefs(t, c.s)[c.own]; got != ownBefore {
		t.Errorf("the shared asset's row changed %+v → %+v", ownBefore, got)
	}
	if f := feedRow(t, c.s, c.b); f.Total != 4 {
		t.Errorf("the refused repair rewrote total to %d", f.Total)
	}
	ownPath, _ := assetPath(c.s.Dir(), c.own)
	if _, err := os.Stat(ownPath); err != nil {
		t.Errorf("the shared asset's file is gone: %v", err)
	}
}

func TestReportWriteTo(t *testing.T) {
	var b bytes.Buffer
	r := &Report{Errors: []string{"e1"}, Warnings: []string{"w1"}, Repaired: []string{"r1"}}
	if _, err := r.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	want := "repaired: r1\nerror: e1\nwarning: w1\nstore check: 1 errors, 1 warnings\n"
	if b.String() != want {
		t.Errorf("WriteTo =\n%s\nwant\n%s", b.String(), want)
	}
	b.Reset()
	if _, err := (&Report{}).WriteTo(&b); err != nil || b.String() != "store check: ok (0 warnings)\n" {
		t.Errorf("clean WriteTo = %q, %v", b.String(), err)
	}
}

// D41's recovery path: a delete that could not read its member leaves its
// key referenced; check reports the drift, and repair plus the sweep reclaim
// the file.
func TestCheckAndRepairAfterAnUnreadableDelete(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	k := assetKey(3)
	writeAsset(t, s, k, []byte("media"))
	ids := appendAt(t, s, 1000, map[string]int64{k: 5}, ArticleData{FeedID: feed, Title: "t", Content: img(k)})
	corruptMember(t, s, ids[0])
	expire(t, s, 1000+2*day, ExpireBudget)
	r := checkOf(t, s)
	if r.OK() || !strings.Contains(strings.Join(r.Errors, "\n"), "asset key "+k+": n 1, recount 0") {
		t.Fatalf("errors = %q, want the leaked reference", r.Errors)
	}
	if r, err := s.Repair(ctx); err != nil || !r.OK() {
		t.Fatalf("Repair = %+v, %v", r, err)
	}
	p, _ := assetPath(s.Dir(), k)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the leaked file survived repair + sweep: %v", err)
	}
	requireClean(t, s)
}

// The FTS rebuild must leave an index that a read connection which read it
// BEFORE the rebuild still reads correctly, because drr serve's read pool is
// long-lived. After earlier per-row deletes, FTS5's 'delete-all' command
// fails this on a contentless_delete table: the warm connection keeps a
// stale view of the index and its integrity_check reports "fts5: corruption
// found reading blob", whether the rebuilt table is empty or not.
func TestRepairRebuildsFTSUnderAWarmReadConnection(t *testing.T) {
	for _, tc := range []struct {
		name string
		live []string // articles still live after the expiry
	}{
		{"emptied", nil},
		{"non-empty", []string{"c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openT(t, Options{})
			feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
			phase(t, s, 1000, feed, "a", "b")
			if len(tc.live) > 0 {
				phase(t, s, 1000+2*day, feed, tc.live...)
			}
			expire(t, s, 1000+2*day, ExpireBudget) // per-row FTS deletes
			requireClean(t, s)                     // a pooled read connection reads the index
			r, err := s.Repair(ctx)
			if err != nil || !r.OK() {
				t.Fatalf("Repair = %+v, %v", r, err)
			}
			requireClean(t, s)
		})
	}
}

// hookFS runs onRemove each time the asset sweep unlinks a file: after a
// repair has committed, before its sweep and re-check are done.
type hookFS struct {
	FS
	onRemove func()
}

func (f hookFS) Remove(name string) error {
	f.onRemove()
	return f.FS.Remove(name)
}

// seedUnreferencedRow gives s one article and an asset_refs row nothing
// references, and returns its key: the repair sets the row's n to 0, and the
// sweep that follows unlinks the file, which runs s's hookFS.
func seedUnreferencedRow(t *testing.T, s *Store) string {
	t.Helper()
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "one")
	unref := assetKey(9)
	writeAsset(t, s, unref, []byte("x"))
	exec(t, s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, ?, 1)`, unref, feed)
	return unref
}

// The committed repair's sweep and re-check run on an uncancellable context
// (D50's rule for work after a COMMIT): a caller that leaves mid-way (an
// operator's ^C) still gets the swept store and the report, because the
// repair itself is already durable.
func TestRepairFinishesAfterTheCallerGoesAway(t *testing.T) {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := openT(t, Options{FS: hookFS{FS: osFS{}, onRemove: cancel}})
	unref := seedUnreferencedRow(t, s)

	r, err := s.Repair(cctx)
	if err != nil {
		t.Fatalf("Repair after the caller left: %v", err)
	}
	if !r.OK() || len(r.Warnings) != 0 || len(r.Repaired) == 0 {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("report:\n%s\nwant repairs, no errors, no warnings (the sweep finished)", b.String())
	}
	if cctx.Err() == nil {
		t.Fatal("premise: the sweep's unlink cancels the caller's context")
	}
	if _, ok := assetRefs(t, s)[unref]; ok {
		t.Error("the swept row survived: the sweep was cut short")
	}
	p, _ := assetPath(s.Dir(), unref)
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the unreferenced file: %v, want it unlinked", err)
	}
}

// A re-check that cannot run after a committed repair (packs/ vanishes during
// the sweep, so the re-check cannot list it) still returns what the repair
// rewrote, beside the error: the repair is durable, and its list is the only
// record of what the store had wrong. An error line says the re-check did not
// run, so the report can never read as a clean store.
func TestRepairKeepsItsListWhenTheRecheckFails(t *testing.T) {
	var dir string
	s := openT(t, Options{FS: hookFS{FS: osFS{}, onRemove: func() {
		if err := os.Rename(filepath.Join(dir, "packs"), filepath.Join(dir, "packs.gone")); err != nil {
			t.Errorf("hide packs/: %v", err)
		}
	}}})
	dir = s.Dir()
	seedUnreferencedRow(t, s)

	r, err := s.Repair(ctx)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Repair with packs/ gone after its COMMIT = %v, want the re-check's fs.ErrNotExist", err)
	}
	if r == nil || len(r.Repaired) == 0 || r.OK() {
		t.Fatalf("report = %+v, want the repair's list and an error line beside the error", r)
	}
	if !strings.Contains(strings.Join(r.Errors, "\n"), "the post-repair check could not run: ") {
		t.Errorf("errors %q do not say the re-check did not run", r.Errors)
	}
}
