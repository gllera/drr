package engine

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Summary queue and batch ledger tests (D158).

func queueIDs(t *testing.T, s *Store, feed, at int64, ids ...int64) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error { return tx.QueueSummaries(ctx, feed, at, ids) })
}

func unsentIDs(t *testing.T, s *Store) []int64 {
	t.Helper()
	var out []int64
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.UnsentSummaries(ctx, 100)
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return err
	})
	return out
}

func recordBatch(t *testing.T, s *Store, id string, ids ...int64) []int64 {
	t.Helper()
	var marked []int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		marked, err = tx.RecordBatch(ctx, AIBatch{ID: id, Kind: "summary", SentAt: 200, Spec: "spec", Reserved: 10}, ids)
		return err
	})
	return marked
}

func TestSummaryQueueLifecycle(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 0, 5)
	var pending bool
	mustRead(t, s, func(tx *Tx) (err error) { pending, err = tx.SummaryPending(ctx, 0); return err })
	if !pending {
		t.Fatal("SummaryPending(0) = false, want true")
	}
	if got := unsentIDs(t, s); !reflect.DeepEqual(got, []int64{0, 5}) {
		t.Fatalf("unsent = %v, want [0 5]", got)
	}
	if got := recordBatch(t, s, "b", 0); !reflect.DeepEqual(got, []int64{0}) {
		t.Fatalf("marked = %v, want [0]", got)
	}
	if got := unsentIDs(t, s); !reflect.DeepEqual(got, []int64{5}) {
		t.Fatalf("unsent after the batch = %v, want [5]", got)
	}
	var mem []QueuedSummary
	mustRead(t, s, func(tx *Tx) (err error) { mem, err = tx.BatchMembers(ctx, "b"); return err })
	if len(mem) != 1 || mem[0].ID != 0 || mem[0].Sends != 1 || mem[0].Feed != 1 || mem[0].QueuedAt != 100 {
		t.Fatalf("members = %+v, want article 0 with one send", mem)
	}
	var rq, dr int
	release := func(batch string) {
		mustWrite(t, s, func(tx *Tx) (err error) {
			rq, dr, err = tx.ReleaseSummaries(ctx, batch, []int64{0}, true, 2)
			return err
		})
	}
	release("b")
	if rq != 1 || dr != 0 {
		t.Fatalf("first release = (%d, %d), want (1, 0)", rq, dr)
	}
	recordBatch(t, s, "b2", 0) // a new send is a new batch id
	mustRead(t, s, func(tx *Tx) (err error) { mem, err = tx.BatchMembers(ctx, "b2"); return err })
	if len(mem) != 1 || mem[0].Sends != 2 {
		t.Fatalf("members = %+v, want Sends 2", mem)
	}
	release("b2")
	if rq != 0 || dr != 1 {
		t.Fatalf("second release = (%d, %d), want (0, 1)", rq, dr)
	}
	mustRead(t, s, func(tx *Tx) (err error) { pending, err = tx.SummaryPending(ctx, 0); return err })
	if pending {
		t.Fatal("SummaryPending(0) = true after the drop, want false")
	}
}

func TestRecordBatchMarksOnlySentRows(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 1, 2)
	read := unsentIDs(t, s)
	queueIDs(t, s, 1, 101, 3)
	if got := recordBatch(t, s, "b", read...); !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("marked = %v, want [1 2]", got)
	}
	if got := unsentIDs(t, s); !reflect.DeepEqual(got, []int64{3}) {
		t.Fatalf("unsent = %v, want [3]", got)
	}
}

func TestPruneSummaryQueue(t *testing.T) {
	s := openT(t, Options{})
	off := addFeed(t, s, "https://off.example/f")
	on := addFeed(t, s, "https://on.example/f", func(nf *NewFeed) { nf.Summarize = true })
	art := func(feed int, title string) int64 {
		return appendAt(t, s, 100, nil, ArticleData{FeedID: feed, Title: title, Content: "<p>" + title + "</p>"})[0]
	}
	unticked, aged, sent, kept := art(off, "u"), art(on, "a"), art(on, "s"), art(on, "k")
	queueIDs(t, s, int64(off), 100, unticked)
	queueIDs(t, s, int64(on), 10, aged)
	queueIDs(t, s, int64(on), 10, sent)
	recordBatch(t, s, "b", sent)
	queueIDs(t, s, int64(on), 100, kept)
	queueIDs(t, s, int64(on), 100, 9999) // its article does not exist
	var got SummaryPrune
	mustWrite(t, s, func(tx *Tx) (err error) { got, err = tx.PruneSummaryQueue(ctx, 50); return err })
	if want := (SummaryPrune{Gone: 1, Unticked: 1, Aged: 1}); got != want {
		t.Fatalf("prune = %+v, want %+v", got, want)
	}
	if left := unsentIDs(t, s); !reflect.DeepEqual(left, []int64{kept}) {
		t.Fatalf("unsent after the prune = %v, want [%d]", left, kept)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue WHERE article_id = ? AND batch = 'b'`, sent); n != 1 {
		t.Fatalf("the sent row did not stay (%d)", n)
	}
}

func TestDropArticlesTakesQueueRows(t *testing.T) {
	s := openT(t, Options{})
	f1 := addFeed(t, s, "https://one.example/f", func(nf *NewFeed) { nf.ExpireDays = 1 })
	f2 := addFeed(t, s, "https://two.example/f")
	a := appendAt(t, s, 1000, nil, ArticleData{FeedID: f1, Title: "a", Content: "<p>a</p>"})
	b := appendAt(t, s, 1000, nil, ArticleData{FeedID: f2, Title: "b", Content: "<p>b</p>"})
	queueIDs(t, s, int64(f1), 1000, a...)
	queueIDs(t, s, int64(f2), 1000, b...)
	if n, _ := expire(t, s, 1000+10*86400, 100); n != 1 {
		t.Fatalf("expiry deleted %d, want 1", n)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue`); n != 1 {
		t.Fatalf("queue rows after expiry = %d, want 1", n)
	}
	requireClean(t, s)
	for done := false; !done; {
		done = deleteBatch(t, s, f2, 10).Done
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue`); n != 0 {
		t.Fatalf("queue rows after the feed deletion = %d, want 0", n)
	}
	requireClean(t, s)
}

func TestCheckSummaryQueueOrphans(t *testing.T) {
	s := openT(t, Options{})
	f := addFeed(t, s, "https://one.example/f")
	a := appendAt(t, s, 100, nil, ArticleData{FeedID: f, Title: "a", Content: "<p>a</p>"})
	queueIDs(t, s, int64(f), 100, a...)
	exec(t, s, `INSERT INTO summary_queue(article_id, feed_id, queued_at) VALUES (999, ?, 100)`, f)
	exec(t, s, `UPDATE summary_queue SET batch = 'nope', sends = 1 WHERE article_id = ?`, a[0])
	r := checkOf(t, s)
	var b strings.Builder
	_, _ = r.WriteTo(&b)
	for _, want := range []string{
		"1 summary_queue rows name an article that does not exist",
		"1 summary_queue rows name a batch that is not in ai_batches",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("check report lacks %q:\n%s", want, b.String())
		}
	}
	rr, err := s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rr.OK() {
		t.Fatalf("repair left errors: %v", rr.Errors)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue`); n != 1 {
		t.Fatalf("queue rows after the repair = %d, want 1", n)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue WHERE batch IS NULL`); n != 1 {
		t.Fatalf("the dangling batch was not cleared")
	}
	requireClean(t, s)
}

func TestAddSummaryTokens(t *testing.T) {
	s := openT(t, Options{})
	for _, c := range []struct{ day, n, want int64 }{{10, 5, 5}, {10, 7, 12}, {11, 3, 3}} {
		var got int64
		mustWrite(t, s, func(tx *Tx) (err error) { got, err = tx.AddDayTokens(ctx, "summary", c.day, c.n); return err })
		if got != c.want {
			t.Fatalf("AddDayTokens(%d, %d) = %d, want %d", c.day, c.n, got, c.want)
		}
	}
}

func TestCloseBatchReleasesLeftovers(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 1, 2)
	recordBatch(t, s, "b", 1, 2)
	mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.ReleaseSummaries(ctx, "b", []int64{1}, true, 2); return err })
	var rq, dr int
	mustWrite(t, s, func(tx *Tx) (err error) { rq, dr, err = tx.CloseBatch(ctx, "b", 2); return err })
	if rq != 1 || dr != 0 {
		t.Fatalf("CloseBatch = (%d, %d), want (1, 0)", rq, dr)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM ai_batches`); n != 0 {
		t.Fatalf("%d ledger rows left", n)
	}
	if got := unsentIDs(t, s); !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("unsent = %v, want [1 2]", got)
	}
	var open []AIBatch
	mustRead(t, s, func(tx *Tx) (err error) { open, err = tx.OpenBatches(ctx, "summary"); return err })
	if len(open) != 0 {
		t.Fatalf("open batches = %+v", open)
	}
}

func TestSummaryQueueStatsAndDrop(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 1, 2, 3)
	recordBatch(t, s, "b", 1)
	var n int
	mustWrite(t, s, func(tx *Tx) (err error) { n, err = tx.DropUnsentSummaries(ctx, []int64{1, 2}); return err })
	if n != 1 { // 1 is in a batch: only 2 goes
		t.Fatalf("dropped %d, want 1", n)
	}
	var u, in, b int
	mustRead(t, s, func(tx *Tx) (err error) { u, in, b, err = tx.SummaryQueueStats(ctx); return err })
	if u != 1 || in != 1 || b != 1 {
		t.Fatalf("stats = %d/%d/%d, want 1/1/1", u, in, b)
	}
	var open []AIBatch
	mustRead(t, s, func(tx *Tx) (err error) { open, err = tx.OpenBatches(ctx, "summary"); return err })
	if len(open) != 1 || open[0].ID != "b" || open[0].Reserved != 10 || open[0].Spec != "spec" || open[0].SentAt != 200 {
		t.Fatalf("open = %+v", open)
	}
}

func TestCloseBatchDropsRowsAtMaxSends(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 1, 2)
	recordBatch(t, s, "b", 1, 2)
	mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.ReleaseSummaries(ctx, "b", []int64{2}, true, 2); return err })
	recordBatch(t, s, "b2", 2) // article 2 now has sends == 2
	var rq, dr int
	mustWrite(t, s, func(tx *Tx) (err error) { rq, dr, err = tx.CloseBatch(ctx, "b2", 2); return err })
	if rq != 0 || dr != 1 {
		t.Fatalf("CloseBatch = (%d, %d), want (0, 1)", rq, dr)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue WHERE article_id = 2`); n != 0 {
		t.Fatal("the row at maxSends was requeued, want deleted")
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue WHERE article_id = 1 AND batch = 'b'`); n != 1 {
		t.Fatal("closing b2 touched a row of batch b")
	}
}

// D158: a send that failed, or that the ledger could not record, counts as
// one of a row's sends: its unsent rows' sends move by one, a row in a batch
// is left alone, and a row brought to maxSends is deleted.
func TestCountFailedSend(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 0, 1, 2)
	recordBatch(t, s, "b", 2)
	count := func(ids ...int64) (dropped int) {
		t.Helper()
		mustWrite(t, s, func(tx *Tx) (err error) { dropped, err = tx.CountFailedSend(ctx, ids, 2); return err })
		return dropped
	}
	sends := func(id int64) int64 {
		t.Helper()
		return queryInt(t, s, `SELECT sends FROM summary_queue WHERE article_id = ?`, id)
	}
	if n := count(0, 1, 2); n != 0 {
		t.Fatalf("first failed send dropped %d, want 0", n)
	}
	if sends(0) != 1 || sends(1) != 1 || sends(2) != 1 {
		t.Fatalf("sends = %d, %d, %d; want 1 each (article 2 in batch b, sent once by it)", sends(0), sends(1), sends(2))
	}
	if n := count(0, 2); n != 1 {
		t.Fatalf("second failed send dropped %d, want 1: article 0", n)
	}
	if got := unsentIDs(t, s); !slices.Equal(got, []int64{1}) {
		t.Fatalf("unsent %v, want [1]", got)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue WHERE article_id = 2 AND batch = 'b' AND sends = 1`); n != 1 {
		t.Fatal("a failed send counted on a row in a batch")
	}
}

func TestRecordBatchSkipsRowsInAnotherBatch(t *testing.T) {
	s := openT(t, Options{})
	queueIDs(t, s, 1, 100, 1, 2)
	recordBatch(t, s, "b", 1)
	if got := recordBatch(t, s, "b2", 1, 2); !reflect.DeepEqual(got, []int64{2}) {
		t.Fatalf("marked = %v, want [2]", got)
	}
	if n := queryInt(t, s, `SELECT sends FROM summary_queue WHERE article_id = 1`); n != 1 {
		t.Fatalf("sends of the row in batch b = %d, want 1", n)
	}
	err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.RecordBatch(ctx, AIBatch{ID: "b", Kind: "summary"}, nil)
		return err
	})
	if err == nil {
		t.Fatal("a duplicate batch id was accepted")
	}
}

// summarizeFixture appends article 0 of a fresh feed, queues it and puts it
// in batch "b". It returns the new member and the sizes DecodeMember and
// SummarizedMember gave.
func summarizeFixture(t *testing.T, s *Store, tweak ...func(*NewFeed)) (member []byte, oldSize, newSize int64) {
	t.Helper()
	feed := addFeed(t, s, "https://a.example/f", tweak...)
	appendAt(t, s, 1000, nil, ArticleData{FeedID: feed, Title: "a", Content: "<p>a</p>"})
	queueIDs(t, s, int64(feed), 1000, 0)
	recordBatch(t, s, "b", 0)
	var old []byte
	mustRead(t, s, func(tx *Tx) (err error) { old, _, err = tx.Body(ctx, 0); return err })
	ad, oldSize, err := DecodeMember(old)
	if err != nil {
		t.Fatal(err)
	}
	if member, newSize, err = SummarizedMember(ad, "<p>sum</p>", nil); err != nil {
		t.Fatal(err)
	}
	return member, oldSize, newSize
}

func setSummary(t *testing.T, s *Store, batch string, member []byte, oldSize, newSize int64) bool {
	t.Helper()
	var ok bool
	mustWrite(t, s, func(tx *Tx) (err error) {
		ok, err = tx.SetSummary(ctx, batch, 0, oldSize, member, newSize)
		return err
	})
	return ok
}

func TestSetSummary(t *testing.T) {
	s := openT(t, Options{})
	member, oldSize, newSize := summarizeFixture(t, s)
	gen := settingsOf(t, s).Gen
	if !setSummary(t, s, "b", member, oldSize, newSize) {
		t.Fatal("SetSummary = false, want true")
	}
	var got []byte
	var pending bool
	mustRead(t, s, func(tx *Tx) (err error) {
		if got, _, err = tx.Body(ctx, 0); err != nil {
			return err
		}
		pending, err = tx.SummaryPending(ctx, 0)
		return err
	})
	if !bytes.Equal(got, member) {
		t.Error("the body is not the new member")
	}
	if pending {
		t.Error("the queue row survived")
	}
	if g := settingsOf(t, s).Gen; g != gen {
		t.Errorf("gen %d -> %d, want unchanged", gen, g)
	}
	if newSize == oldSize {
		t.Fatal("fixture: the summary did not change the size")
	}
	requireClean(t, s)
}

func TestSetSummaryIdempotent(t *testing.T) {
	s := openT(t, Options{})
	member, oldSize, newSize := summarizeFixture(t, s)
	if !setSummary(t, s, "b", member, oldSize, newSize) {
		t.Fatal("first call = false")
	}
	cb := queryInt(t, s, `SELECT cb FROM feeds`)
	if setSummary(t, s, "b", member, oldSize, newSize) {
		t.Fatal("second call = true, want false")
	}
	if queryInt(t, s, `SELECT cb FROM feeds`) != cb {
		t.Error("the second call moved cb")
	}
	requireClean(t, s)
}

func TestSetSummaryWrongBatchOrChanged(t *testing.T) {
	s := openT(t, Options{})
	member, oldSize, newSize := summarizeFixture(t, s)
	if setSummary(t, s, "other", member, oldSize, newSize) {
		t.Fatal("a call naming another batch wrote")
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue`); n != 1 {
		t.Fatal("a call naming another batch removed the row")
	}
	// The article changed since the member was built: dropped, not retried.
	if setSummary(t, s, "b", member, oldSize+1, newSize) {
		t.Fatal("a changed isize wrote")
	}
	if n := queryInt(t, s, `SELECT count(*) FROM summary_queue`); n != 0 {
		t.Fatal("the queue row was kept after a changed article")
	}
	requireClean(t, s)
}

func TestSetSummaryArticleGone(t *testing.T) {
	s := openT(t, Options{})
	member, oldSize, newSize := summarizeFixture(t, s, func(f *NewFeed) { f.ExpireDays = 1 })
	if n, _ := expire(t, s, 1000+10*day, ExpireBudget); n != 1 {
		t.Fatalf("expired %d, want 1", n)
	}
	if setSummary(t, s, "b", member, oldSize, newSize) {
		t.Fatal("SetSummary on a gone article = true")
	}
	requireClean(t, s)
}

// D159: the day count is per prefix; each pair of rows is independent.
func TestAddDayTokensPrefixes(t *testing.T) {
	s := openT(t, Options{})
	add := func(prefix string, day, n int64) int64 {
		t.Helper()
		var got int64
		mustWrite(t, s, func(tx *Tx) (err error) { got, err = tx.AddDayTokens(ctx, prefix, day, n); return err })
		return got
	}
	for _, c := range []struct {
		prefix       string
		day, n, want int64
	}{
		{"summary", 10, 5, 5}, {"digest", 10, 100, 100}, {"summary", 10, 7, 12},
		{"digest", 10, 1, 101}, {"digest", 11, 3, 3}, {"summary", 10, 1, 13},
	} {
		if got := add(c.prefix, c.day, c.n); got != c.want {
			t.Fatalf("AddDayTokens(%s, %d, %d) = %d, want %d", c.prefix, c.day, c.n, got, c.want)
		}
	}
	for key, want := range map[string]int64{"summary_day": 10, "summary_tokens": 13, "digest_day": 11, "digest_tokens": 3} {
		if got := queryInt(t, s, `SELECT value FROM settings WHERE key = '`+key+`'`); got != want {
			t.Errorf("settings %s = %d, want %d", key, got, want)
		}
	}
}
