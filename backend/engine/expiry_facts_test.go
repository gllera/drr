package engine

import "testing"

// D6's remedy: ExpiryFacts, collected before the write transaction, stand in
// for the members the transaction's expiry deletes.

// collectFacts is CollectExpiryFacts, failing the test on an error.
func collectFacts(t *testing.T, s *Store, now int64, budget int) ExpiryFacts {
	t.Helper()
	f, err := s.CollectExpiryFacts(ctx, now, budget)
	if err != nil {
		t.Fatalf("CollectExpiryFacts: %v", err)
	}
	return f
}

// expireWith runs Expire in one Write that takes f first.
func expireWith(t *testing.T, s *Store, f ExpiryFacts, now int64, budget int) int {
	t.Helper()
	var n int
	mustWrite(t, s, func(tx *Tx) (err error) {
		tx.UseExpiryFacts(f)
		n, err = tx.Expire(ctx, now, budget)
		return err
	})
	return n
}

// factsStore is two expiring feeds: a (1 day) and b (2 days), a rule hitting
// every title, two shared asset keys, a saved old row of a's (exempt) and a
// young one. At factsNow, a1, a3, b1 and b2 are due.
func factsStore(t *testing.T) *Store {
	t.Helper()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	b := addFeed(t, s, "https://a.example/b", func(f *NewFeed) { f.ExpireDays = 2 })
	setRule(t, s, "all", "title=/./", 1)
	k1, k2 := assetKey(1), assetKey(2)
	writeAsset(t, s, k1, []byte("one"))
	writeAsset(t, s, k2, []byte("two"))
	first := appendAt(t, s, 1000, map[string]int64{k1: 3, k2: 3},
		ArticleData{FeedID: a, Title: "a1", Content: img(k1, k2)},
		ArticleData{FeedID: b, Title: "b1", Content: img(k2)},
		ArticleData{FeedID: a, Title: "a2", Content: "<p>kept: saved</p>"})
	appendAt(t, s, 1000+day, nil, ArticleData{FeedID: a, Title: "a3", Content: img(k1)}, ArticleData{FeedID: b, Title: "b2"})
	appendAt(t, s, 1000+5*day, nil, ArticleData{FeedID: a, Title: "young"})
	mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, first[2], true); return err })
	return s
}

const factsNow = 1000 + 3*day + 1

// The collection covers exactly what Expire deletes — feeds in id order, each
// feed's cutoff, saved rows exempt, the budget — and a phase that takes the
// facts leaves the store byte for byte as one that reads the members.
func TestExpiryFactsMatchTheMemberReads(t *testing.T) {
	plain, faster := factsStore(t), factsStore(t)
	f := collectFacts(t, faster, factsNow, ExpireBudget)
	if f.Len() != 4 {
		t.Fatalf("facts cover %d members, want the 4 due rows (a1, a3, b1, b2)", f.Len())
	}
	if n, _ := expire(t, plain, factsNow, ExpireBudget); n != 4 {
		t.Fatalf("plain expiry deleted %d, want 4", n)
	}
	if n := expireWith(t, faster, f, factsNow, ExpireBudget); n != 4 {
		t.Fatalf("expiry with facts deleted %d, want 4", n)
	}
	if d := diffLines(fullState(t, faster), fullState(t, plain)); d != "" {
		t.Errorf("expiry with facts left a different store: %s", d)
	}
	requireClean(t, faster)
	if got := collectFacts(t, factsStore(t), factsNow, 1).Len(); got != 1 {
		t.Errorf("a budget of 1 collected %d facts, want 1", got)
	}
	if got := collectFacts(t, factsStore(t), 1000+day, ExpireBudget).Len(); got != 0 {
		t.Errorf("with nothing due, %d facts, want 0", got)
	}
}

// A covered member is not read inside the transaction: once its fact is
// collected, garbage in its bytes changes nothing — its keys are released and
// its ISIZE leaves cb, where reading it would have kept the keys referenced
// (D41, TestExpireDeletesAnArticleWithAnUnreadableMember).
func TestExpiryFactsSpareTheMemberRead(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	k := assetKey(1)
	writeAsset(t, s, k, []byte("data"))
	ad := ArticleData{FeedID: feed, FetchedAt: 1000, Title: "t", Content: img(k)}
	id := appendAt(t, s, 1000, map[string]int64{k: 4}, ad)[0]
	appendAt(t, s, 1000+5*day, nil, ArticleData{FeedID: feed, Title: "young"})
	before := feedRow(t, s, feed).ContentBytes
	f := collectFacts(t, s, 1000+2*day, ExpireBudget)
	corruptMember(t, s, id)
	if n := expireWith(t, s, f, 1000+2*day, ExpireBudget); n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	if r := assetRefs(t, s)[k]; r.N != 0 {
		t.Errorf("the covered member's key = %+v, want released (n 0): the phase read the member instead of its fact", r)
	}
	if got, want := feedRow(t, s, feed).ContentBytes, before-prepT(t, ad).ISize; got != want {
		t.Errorf("cb = %d, want %d (the fact's ISIZE released)", got, want)
	}
}

// Rows the facts do not cover — due only at the phase's later stamp (D1
// raises it) — are read from their members as before, and the result is the
// same store.
func TestExpiryFactsLeaveUncoveredRowsToTheirMembers(t *testing.T) {
	plain, partial := factsStore(t), factsStore(t)
	early := collectFacts(t, partial, 1000+day+1, ExpireBudget) // only a1 is due then
	if early.Len() != 1 {
		t.Fatalf("early facts cover %d, want 1", early.Len())
	}
	expire(t, plain, factsNow, ExpireBudget)
	if n := expireWith(t, partial, early, factsNow, ExpireBudget); n != 4 {
		t.Fatalf("deleted %d, want 4", n)
	}
	if d := diffLines(fullState(t, partial), fullState(t, plain)); d != "" {
		t.Errorf("partial facts left a different store: %s", d)
	}
}

func TestPlanExpiryFacts(t *testing.T) {
	runPlanRows(t, planStore(t), []planRow{
		{"facts below the probe", collectBelowSQL, []any{1, 9, 7}, wantPlan(`SEARCH articles USING INDEX articles_feed \(feed_id=\? AND id<\?\)`)},
		{"facts, the whole window", collectAllSQL, []any{1, 7}, wantPlan(`SEARCH articles USING INDEX articles_feed \(feed_id=\?\)`)},
	})
}
