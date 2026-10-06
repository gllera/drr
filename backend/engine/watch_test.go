package engine

import (
	"errors"
	"io/fs"
	"testing"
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

// seedHits inserts article rows (no members needed) and hits for rule, unread
// where read is false, and sets the rule's counters to match — a consistent
// state without the insert path, which is 2a.5's.
func seedHits(t *testing.T, s *Store, feed int, rule string, ids []int64, read []bool) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error {
		var unread int
		for i, id := range ids {
			r := boolInt(read[i])
			if _, err := tx.tx.ExecContext(ctx, `INSERT OR IGNORE INTO articles(id, feed_id, fetched_at, pack, off, len, read)
				VALUES (?, ?, 1, 0, 0, 1, ?)`, id, feed, r); err != nil {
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
