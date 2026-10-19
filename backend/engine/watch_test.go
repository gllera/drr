package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"
)

func watchRule(t *testing.T, s *Store, name string) (WatchRule, bool) {
	t.Helper()
	var rules []WatchRule
	mustRead(t, s, func(tx *Tx) (err error) { rules, err = tx.WatchRules(ctx); return err })
	for _, r := range rules {
		if r.Name == name {
			return r, true
		}
	}
	return WatchRule{}, false
}

// seedHits inserts article rows (no bodies needed) and hits for rule, unread
// where read is false, and sets the rule's counters to match — a consistent
// state without the insert path, which is 2a.5's.
func seedHits(t *testing.T, s *Store, feed int, rule string, ids []int64, read []bool) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error {
		var unread int
		for i, id := range ids {
			r := boolInt(read[i])
			if _, err := tx.tx.ExecContext(ctx, `INSERT OR IGNORE INTO articles(id, feed_id, fetched_at, read)
				VALUES (?, ?, 1, ?)`, id, feed, r); err != nil {
				return err
			}
			if _, err := tx.tx.ExecContext(ctx, `INSERT INTO watch_hits(article_id, rule, read) VALUES (?, ?, ?)`, id, rule, r); err != nil {
				return err
			}
			if !read[i] {
				unread++
			}
		}
		_, err := tx.tx.ExecContext(ctx, `UPDATE watch_rules SET total = total + ?, unread = unread + ? WHERE name = ?`,
			len(ids), unread, rule)
		return err
	})
}

func hitCount(t *testing.T, s *Store, rule string) int {
	t.Helper()
	var n int
	mustRead(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM watch_hits WHERE rule = ?`, rule).Scan(&n)
	})
	return n
}

func setRule(t *testing.T, s *Store, name, spec string, now int64) bool {
	t.Helper()
	var changed bool
	mustWrite(t, s, func(tx *Tx) (err error) { changed, err = tx.SetWatchRule(ctx, name, spec, now); return err })
	return changed
}

func TestSetWatchRuleNewRule(t *testing.T) {
	s := openT(t, Options{})
	if !setRule(t, s, "ai", "title=/\\bAI\\b/", 1000) {
		t.Fatal("a new rule reported unchanged")
	}
	r, ok := watchRule(t, s, "ai")
	if !ok || r.Spec != "title=/\\bAI\\b/" || r.Since != 1000 || r.Total != 0 || r.Unread != 0 {
		t.Errorf("rule = %+v, %v", r, ok)
	}
	if st := settingsOf(t, s); st.Gen != 1 {
		t.Errorf("gen = %d, want 1", st.Gen)
	}
}

// An unchanged spec is a no-op: no hit deletion, no since change, no gen bump.
func TestSetWatchRuleUnchangedSpecIsANoop(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "ai", "title=/ai/i", 1000)
	seedHits(t, s, feed, "ai", []int64{0, 1}, []bool{false, true})
	gen := settingsOf(t, s).Gen
	if setRule(t, s, "ai", "title=/ai/i", 2000) {
		t.Error("an unchanged spec reported changed")
	}
	r, _ := watchRule(t, s, "ai")
	if r.Since != 1000 || r.Total != 2 || r.Unread != 1 || hitCount(t, s, "ai") != 2 {
		t.Errorf("after a same-spec set: %+v, %d hits", r, hitCount(t, s, "ai"))
	}
	if got := settingsOf(t, s).Gen; got != gen {
		t.Errorf("gen moved %d → %d", gen, got)
	}
}

// A changed spec deletes the rule's hits, zeroes its counters, sets since =
// now and bumps gen; another rule's hits are untouched.
func TestSetWatchRuleChangedSpecDropsItsHits(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "ai", "title=/ai/i", 1000)
	setRule(t, s, "go", "title=/go/i", 1000)
	seedHits(t, s, feed, "ai", []int64{0, 1, 2}, []bool{false, true, false})
	seedHits(t, s, feed, "go", []int64{1}, []bool{true})
	gen := settingsOf(t, s).Gen
	if !setRule(t, s, "ai", "title=/llm/i", 3000) {
		t.Fatal("a changed spec reported unchanged")
	}
	r, _ := watchRule(t, s, "ai")
	if r.Spec != "title=/llm/i" || r.Since != 3000 || r.Total != 0 || r.Unread != 0 || hitCount(t, s, "ai") != 0 {
		t.Errorf("changed rule = %+v, %d hits; want the new spec, since 3000, no hits, zero counters", r, hitCount(t, s, "ai"))
	}
	if g, _ := watchRule(t, s, "go"); g.Total != 1 || hitCount(t, s, "go") != 1 {
		t.Errorf("the other rule lost its hits: %+v", g)
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("gen %d → %d, want +1", gen, got)
	}
}

func TestDeleteWatchRule(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "ai", "title=/ai/i", 1000)
	seedHits(t, s, feed, "ai", []int64{0, 1}, []bool{false, false})
	gen := settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error { return tx.DeleteWatchRule(ctx, "ai") })
	if _, ok := watchRule(t, s, "ai"); ok || hitCount(t, s, "ai") != 0 {
		t.Error("watch rm left the rule or its hits")
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("gen %d → %d, want +1", gen, got)
	}
	err := s.Write(ctx, func(tx *Tx) error { return tx.DeleteWatchRule(ctx, "ai") })
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleting an unknown rule = %v, want fs.ErrNotExist", err)
	}
}

// PutWatchRule (the importer's) upserts spec and since as given and never
// touches hits or counters.
func TestPutWatchRuleUpsertsSpecAndSince(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	mustWrite(t, s, func(tx *Tx) error { return tx.PutWatchRule(ctx, "ai", "title=/ai/i", 500) })
	seedHits(t, s, feed, "ai", []int64{0}, []bool{true})
	gen := settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error { return tx.PutWatchRule(ctx, "ai", "title=/llm/i", 400) })
	r, _ := watchRule(t, s, "ai")
	if r.Spec != "title=/llm/i" || r.Since != 400 || r.Total != 1 || hitCount(t, s, "ai") != 1 {
		t.Errorf("after PutWatchRule: %+v, %d hits; want the new spec and since, hits and counters kept", r, hitCount(t, s, "ai"))
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("gen %d → %d, want +1", gen, got)
	}
}

// A rule whose spec will not compile (reachable only by hand-editing drr.db)
// is skipped with a warning, and the others still match; compiled specs are
// cached across transactions.
func TestWatchMatchersSkipAnUncompilableRule(t *testing.T) {
	s := openT(t, Options{})
	setRule(t, s, "bad", "title=/(/", 1)
	setRule(t, s, "good", "title=/go/i", 1)
	var first, second []ruleMatcher
	mustRead(t, s, func(tx *Tx) (err error) { first, err = tx.watchMatchers(ctx); return err })
	mustRead(t, s, func(tx *Tx) (err error) { second, err = tx.watchMatchers(ctx); return err })
	if len(first) != 1 || first[0].name != "good" || !first[0].m.Match("Go 1.26", "", "") {
		t.Fatalf("matchers = %+v, want only the compilable rule", first)
	}
	if second[0].m != first[0].m {
		t.Error("the compiled matcher was not reused across transactions")
	}
}

// hitList is every watch hit as "id:rule", by article id then rule.
func hitList(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT article_id || ':' || rule FROM watch_hits ORDER BY article_id, rule`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out
}

// watchlistOf reads the store's Watchlist in a read transaction, as a fetch
// cycle's snapshot does.
func watchlistOf(t *testing.T, s *Store) *Watchlist {
	t.Helper()
	var w *Watchlist
	mustRead(t, s, func(tx *Tx) (err error) { w, err = tx.Watchlist(ctx); return err })
	return w
}

// preMatched prepares ad and pre-matches it against w (D77).
func preMatched(t *testing.T, w *Watchlist, ad ArticleData) *Prepared {
	t.Helper()
	p := prepT(t, ad)
	p.Watch = w.Match(ad.Title, ad.Content, ad.Lang)
	return p
}

// D77: a Watchlist holds the compilable rules, by name, each with the spec it
// was read with, and Match gives one verdict per rule; a nil Watchlist gives
// none (no pre-match).
func TestWatchlistMatchesEveryCompilableRule(t *testing.T) {
	s := openT(t, Options{})
	setRule(t, s, "bad", "title=/(/", 1)
	setRule(t, s, "go", "title=/go/i", 1)
	setRule(t, s, "es", "lang=es", 1)
	got := watchlistOf(t, s).Match("Go 1.26", "<p>x</p>", "en")
	want := []WatchMatch{{Name: "es", Spec: "lang=es", Hit: false}, {Name: "go", Spec: "title=/go/i", Hit: true}}
	if !slices.Equal(got, want) {
		t.Errorf("Match = %+v, want %+v", got, want)
	}
	if got := (*Watchlist)(nil).Match("Go", "", ""); got != nil {
		t.Errorf("a nil Watchlist's Match = %+v, want nil", got)
	}
}

// D77: InsertArticles takes a pre-match verdict in place of matching for a
// live rule with the same name and spec. The verdicts here are forged — the
// opposite of what the rule answers — so the hits show which side decided.
func TestInsertTakesThePreMatchOfAnUnchangedRule(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	spec := `title=/\bAI\b/`
	setRule(t, s, "ai", spec, 1)
	matches := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "AI news"})
	matches.Watch = []WatchMatch{{Name: "ai", Spec: spec, Hit: false}}
	misses := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1, Title: "nothing"})
	misses.Watch = []WatchMatch{{Name: "ai", Spec: spec, Hit: true}}
	mustWrite(t, s, func(tx *Tx) error {
		return tx.InsertArticles(ctx, []NewArticle{{ID: 0, Prep: matches}, {ID: 1, Prep: misses}}, nil, InsertOptions{})
	})
	if got := hitList(t, s); !slices.Equal(got, []string{"1:ai"}) {
		t.Errorf("hits = %v, want [1:ai]: the pre-match decides an unchanged rule", got)
	}
	if r, _ := watchRule(t, s, "ai"); r.Total != 1 || r.Unread != 1 {
		t.Errorf("ai counters = %d/%d, want 1/1", r.Total, r.Unread)
	}
	requireClean(t, s)
}

// D77, Review Focus 3: a rule edited, added or removed between the pre-match
// and the session is never decided by a stale verdict. The session matches
// with the rules live in its transaction: the edited rule under its new spec
// and the new rule now, the removed rule not at all, and the unchanged rule
// by its verdict.
func TestInsertRematchesARuleChangedSinceThePreMatch(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "edited", "title=/alpha/i", 1)
	setRule(t, s, "kept", "title=/news/i", 1)
	setRule(t, s, "removed", "title=/./", 1)
	w := watchlistOf(t, s)
	arts := []*Prepared{
		preMatched(t, w, ArticleData{FeedID: feed, FetchedAt: 10, Title: "alpha news"}),
		preMatched(t, w, ArticleData{FeedID: feed, FetchedAt: 10, Title: "beta weekly"}),
	}
	setRule(t, s, "edited", "title=/beta/i", 2)
	setRule(t, s, "added", "title=/weekly|alpha/i", 2)
	mustWrite(t, s, func(tx *Tx) error { return tx.DeleteWatchRule(ctx, "removed") })
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.Append(ctx, 10, arts, nil); return err })
	want := []string{"0:added", "0:kept", "1:added", "1:edited"}
	if got := hitList(t, s); !slices.Equal(got, want) {
		t.Errorf("hits = %v\nwant %v (the rules live in the session)", got, want)
	}
	requireClean(t, s)
}

// D77: Append's D1 re-encode changes only fetched_at, which no rule reads, so
// the re-encoded Prepared keeps the caller's pre-match (forged here, so the
// hits show it decided).
func TestAppendReencodeKeepsThePreMatch(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "all", "title=/./", 1)
	p := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1500, Title: "x"})
	p.Watch = []WatchMatch{{Name: "all", Spec: "title=/./", Hit: false}}
	mustWrite(t, s, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 2000) }) // a peer's later stamp
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, 1500, []*Prepared{p}, nil); return err })
	if r.Stamp != 2000 {
		t.Fatalf("stamp = %d, want the peer's 2000 (a re-encode)", r.Stamp)
	}
	if got := hitList(t, s); len(got) != 0 {
		t.Errorf("hits = %v, want none: the re-encoded member kept the pre-match", got)
	}
}

// D77: pre-matching changes where the CPU runs, never the hits: the same
// articles appended with a fresh pre-match, with none, and with one read
// before every rule was replaced, give identical hits and counters.
func TestPreMatchedAppendEqualsLiveAppend(t *testing.T) {
	specs := map[string]string{
		"a": "title=/alpha|news/i", "b": "any=/beta/", "c": "lang=en", "d": "content=/gamma/ min_words=2",
	}
	var titles []string
	for _, w1 := range []string{"alpha", "beta", "news", "x"} {
		for _, w2 := range []string{"gamma", "Alpha", "y"} {
			titles = append(titles, w1+" "+w2)
		}
	}
	run := func(mode string) (hits []string, rules []WatchRule) {
		s := openT(t, Options{})
		feed := addFeed(t, s, "https://a.example/f")
		stale := map[string]string{"a": "title=/zzz/", "b": "title=/./", "c": "lang=es", "d": "any=/./"}
		for name, spec := range stale {
			setRule(t, s, name, spec, 1)
		}
		w := watchlistOf(t, s) // the stale rules' list
		for name, spec := range specs {
			setRule(t, s, name, spec, 2)
		}
		if mode == "fresh" {
			w = watchlistOf(t, s)
		}
		arts := make([]*Prepared, len(titles))
		for i, title := range titles {
			ad := ArticleData{FeedID: feed, FetchedAt: 10, Title: title, Content: "<p>" + strings.Repeat(title+" ", i%3) + "</p>"}
			if i%2 == 0 {
				ad.Lang = "en"
			}
			arts[i] = prepT(t, ad)
			if mode != "none" {
				arts[i].Watch = w.Match(ad.Title, ad.Content, ad.Lang)
			}
		}
		mustWrite(t, s, func(tx *Tx) error { _, err := tx.Append(ctx, 10, arts, nil); return err })
		mustRead(t, s, func(tx *Tx) (err error) { rules, err = tx.WatchRules(ctx); return err })
		return hitList(t, s), rules
	}
	wantHits, wantRules := run("none")
	if len(wantHits) == 0 {
		t.Fatal("no article matched any rule: the comparison is vacuous")
	}
	for _, mode := range []string{"fresh", "stale"} {
		hits, rules := run(mode)
		if !slices.Equal(hits, wantHits) {
			t.Errorf("%s pre-match: hits = %v\nwant %v (no pre-match)", mode, hits, wantHits)
		}
		if !slices.Equal(rules, wantRules) {
			t.Errorf("%s pre-match: rules = %+v\nwant %+v", mode, rules, wantRules)
		}
	}
}

// BenchmarkInsertWatchRules measures what D77 moves out of the write lock:
// one feed session's insert of 300 articles of production size (the live
// store's bodies average about 8 KB) under three watch rules, with the rules
// matched inside the transaction as before D77 ("live") or pre-matched
// ("prematched"), and the pre-match itself ("prematch"), which now runs
// before BEGIN. tx-ms/op is the time Append spends inside the transaction:
// the write lock's share of each session.
func BenchmarkInsertWatchRules(b *testing.B) {
	specs := map[string]string{
		"cve":  `any=/\b(cve-\d{4}-\d+|zero-day)\b/i`,
		"k8s":  `content=/kubernetes|k8s/i lang=en`,
		"rust": `title=/\brust\b/i`,
	}
	words := strings.Fields(`the a release update security patch server client network storage
		cluster deploy build test kernel driver memory process thread queue cache index query
		report market price policy government election climate energy science research data`)
	ads := make([]ArticleData, 300)
	for i := range ads {
		var body strings.Builder
		body.WriteString("<p>")
		for j := 0; body.Len() < 8000; j++ {
			body.WriteString(words[(i*7+j*13)%len(words)])
			body.WriteByte(' ')
			if j%40 == 39 {
				body.WriteString("</p><p>")
			}
		}
		body.WriteString("</p>")
		ads[i] = ArticleData{FetchedAt: 1000, Title: fmt.Sprintf("article %d about %s", i, words[i%len(words)]),
			Content: body.String(), Lang: "en"}
	}
	setup := func(b *testing.B) (*Store, *Watchlist, []*Prepared) {
		s, err := Open(ctx, b.TempDir(), Options{})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { _ = s.Close() })
		var feed int
		if err := s.Write(ctx, func(tx *Tx) (err error) {
			if feed, err = tx.InsertFeed(ctx, NewFeed{FeedConfig: FeedConfig{URL: "https://a.example/f"}}); err != nil {
				return err
			}
			for name, spec := range specs {
				if _, err := tx.SetWatchRule(ctx, name, spec, 1); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatal(err)
		}
		var w *Watchlist
		if err := s.Read(ctx, func(tx *Tx) (err error) { w, err = tx.Watchlist(ctx); return err }); err != nil {
			b.Fatal(err)
		}
		arts := make([]*Prepared, len(ads))
		for i, ad := range ads {
			ad.FeedID = feed
			if arts[i], err = Prepare(ad, nil); err != nil {
				b.Fatal(err)
			}
		}
		return s, w, arts
	}
	insert := func(b *testing.B, prematched bool) {
		s, w, arts := setup(b)
		if prematched {
			for _, p := range arts {
				p.Watch = w.Match(p.Article.Title, p.Article.Content, p.Article.Lang)
			}
		}
		var inTx time.Duration
		for b.Loop() {
			if err := s.Write(ctx, func(tx *Tx) error {
				start := time.Now()
				_, err := tx.Append(ctx, 1000, arts, nil)
				inTx += time.Since(start)
				return err
			}); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(inTx.Microseconds())/1000/float64(b.N), "tx-ms/op")
	}
	b.Run("live", func(b *testing.B) { insert(b, false) })
	b.Run("prematched", func(b *testing.B) { insert(b, true) })
	b.Run("prematch", func(b *testing.B) {
		_, w, arts := setup(b)
		for b.Loop() {
			for _, p := range arts {
				p.Watch = w.Match(p.Article.Title, p.Article.Content, p.Article.Lang)
			}
		}
	})
}
