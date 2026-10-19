package engine

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"testing"
)

func TestEffectiveDedupDays(t *testing.T) {
	for _, tc := range []struct{ feed, store, want int }{
		{DedupDisabled, 90, DedupDisabled}, // the feed's off switch wins
		{7, 90, 7},                         // the feed's own horizon
		{0, 90, 90},                        // inherit the store default
		{0, 0, DefaultDedupDays},           // nothing set
		{-5, 0, DefaultDedupDays},          // other non-positive values are "unset"
	} {
		if got := EffectiveDedupDays(tc.feed, tc.store); got != tc.want {
			t.Errorf("EffectiveDedupDays(%d, %d) = %d, want %d", tc.feed, tc.store, got, tc.want)
		}
	}
}

// seenRows returns feed → hash → day for the given feeds.
func seenRows(t *testing.T, s *Store, feeds ...int) map[int]map[uint32]int64 {
	t.Helper()
	out := map[int]map[uint32]int64{}
	mustRead(t, s, func(tx *Tx) error {
		return tx.LoadSeen(ctx, feeds, func(f int, h uint32, day int64) {
			if out[f] == nil {
				out[f] = map[uint32]int64{}
			}
			out[f][h] = day
		})
	})
	return out
}

func stamp(t *testing.T, s *Store, feed int, day int64, hashes ...uint32) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error { return tx.StampSeen(ctx, feed, hashes, day) })
}

func evict(t *testing.T, s *Store, today int64) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error { return tx.EvictSeen(ctx, today) })
}

// Age eviction keeps a row while today − day ≤ H and drops it past that; the
// horizon is per feed (srr's TestSeenPoolAgeEviction).
func TestEvictSeenAge(t *testing.T) {
	s := openT(t, Options{})
	def := addFeed(t, s, "https://a.example/def")                                          // H = 30 (built-in)
	wide := addFeed(t, s, "https://a.example/wide", func(f *NewFeed) { f.DedupDays = 60 }) // H = 60
	stamp(t, s, def, 100, 0xaaaa)
	stamp(t, s, def, 101, 0xbbbb)
	stamp(t, s, wide, 100, 0xaaaa)
	evict(t, s, 131)
	got := seenRows(t, s, def, wide)
	if _, ok := got[def][0xaaaa]; ok {
		t.Error("H=30: a row 31 days old survived")
	}
	if _, ok := got[def][0xbbbb]; !ok {
		t.Error("H=30: a row exactly 30 days old was evicted")
	}
	if _, ok := got[wide][0xaaaa]; !ok {
		t.Error("H=60: a row 31 days old was evicted")
	}
}

// A feed with no own horizon takes the store default; its own dd wins.
func TestEvictSeenStoreDefaultVsFeedHorizon(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error { return tx.SetDedupDays(ctx, 10) })
	inherit := addFeed(t, s, "https://a.example/inherit")
	own := addFeed(t, s, "https://a.example/own", func(f *NewFeed) { f.DedupDays = 40 })
	stamp(t, s, inherit, 100, 1)
	stamp(t, s, own, 100, 1)
	evict(t, s, 115)
	got := seenRows(t, s, inherit, own)
	if len(got[inherit]) != 0 {
		t.Error("store default 10: a 15-day-old row survived")
	}
	if len(got[own]) != 1 {
		t.Error("feed dd 40: a 15-day-old row was evicted")
	}
}

// The flood cap keeps a feed's newest SeenFeedCap rows by day, ties broken by
// hash ascending, and touches no other feed (srr's TestSeenPoolFloodCap).
func TestEvictSeenFloodCap(t *testing.T) {
	s := openT(t, Options{})
	big := addFeed(t, s, "https://a.example/big", func(f *NewFeed) { f.DedupDays = 10000 })
	small := addFeed(t, s, "https://a.example/small", func(f *NewFeed) { f.DedupDays = 10000 })
	mustWrite(t, s, func(tx *Tx) error {
		hashes := make([]uint32, SeenFeedCap+2) // 0..4097, all on day 100
		for i := range hashes {
			hashes[i] = uint32(i)
		}
		if err := tx.StampSeen(ctx, big, hashes, 100); err != nil {
			return err
		}
		if err := tx.StampSeen(ctx, big, []uint32{10_000, 10_001}, 99); err != nil { // older
			return err
		}
		if err := tx.StampSeen(ctx, small, []uint32{1, 2}, 50); err != nil {
			return err
		}
		return tx.EvictSeen(ctx, 100)
	})
	got := seenRows(t, s, big, small)
	if len(got[big]) != SeenFeedCap {
		t.Fatalf("big feed kept %d rows, want %d", len(got[big]), SeenFeedCap)
	}
	for _, h := range []uint32{SeenFeedCap, SeenFeedCap + 1, 10_000, 10_001} {
		if _, ok := got[big][h]; ok {
			t.Errorf("hash %d survived the cap (the older day and the highest hashes of the newest day go)", h)
		}
	}
	if _, ok := got[big][SeenFeedCap-1]; !ok {
		t.Error("the cap dropped a row it should keep")
	}
	if len(got[small]) != 2 {
		t.Errorf("the cap touched another feed: %v", got[small])
	}
}

// The cap runs only for feeds stamped in the transaction: an over-cap feed
// nobody stamped is left alone, then capped by the transaction that stamps it.
func TestEvictSeenCapsOnlyStampedFeeds(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.DedupDays = 10000 })
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO seen(feed_id, hash, day) SELECT ?, i, 100 FROM n`, SeenFeedCap+9, feed)
		return err
	})
	evict(t, s, 100)
	if n := len(seenRows(t, s, feed)[feed]); n != SeenFeedCap+10 {
		t.Fatalf("an unstamped feed was capped: %d rows, want %d", n, SeenFeedCap+10)
	}
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.StampSeen(ctx, feed, []uint32{1}, 100); err != nil {
			return err
		}
		return tx.EvictSeen(ctx, 100)
	})
	if n := len(seenRows(t, s, feed)[feed]); n != SeenFeedCap {
		t.Errorf("a stamped over-cap feed kept %d rows, want %d", n, SeenFeedCap)
	}
}

// EvictSeenCap is a feed session's eviction (D75): the flood cap of the one
// feed it stamped — the newest SeenFeedCap rows by day, ties by hash
// ascending — and nothing else. Another feed's rows past its horizon, a dead
// feed's rows and a pool-disabled feed's rows all wait for the cycle end's
// EvictSeen.
func TestEvictSeenCapTrimsOnlyTheStampedFeed(t *testing.T) {
	s := openT(t, Options{})
	big := addFeed(t, s, "https://a.example/big", func(f *NewFeed) { f.DedupDays = 10000 })
	other := addFeed(t, s, "https://a.example/other") // H = 30 (built-in)
	off := addFeed(t, s, "https://a.example/off", func(f *NewFeed) { f.DedupDays = DedupDisabled })
	stamp(t, s, other, 1, 0xa1, 0xa2) // 99 days old on day 100: past its horizon
	stamp(t, s, other, 100, 0xa3)
	stamp(t, s, off, 100, 0xfeed)
	stamp(t, s, 77, 100, 0xdead) // no feed 77
	mustWrite(t, s, func(tx *Tx) error {
		hashes := make([]uint32, SeenFeedCap+2) // 0..4097, all on day 100
		for i := range hashes {
			hashes[i] = uint32(i)
		}
		if err := tx.StampSeen(ctx, big, hashes, 100); err != nil {
			return err
		}
		if err := tx.StampSeen(ctx, big, []uint32{10_000, 10_001}, 99); err != nil { // older
			return err
		}
		return tx.EvictSeenCap(ctx, big)
	})
	got := seenRows(t, s, big, other, off, 77)
	if len(got[big]) != SeenFeedCap {
		t.Fatalf("stamped feed kept %d rows, want %d", len(got[big]), SeenFeedCap)
	}
	for _, h := range []uint32{SeenFeedCap, SeenFeedCap + 1, 10_000, 10_001} {
		if _, ok := got[big][h]; ok {
			t.Errorf("hash %d survived the cap (the older day and the highest hashes of the newest day go)", h)
		}
	}
	for _, h := range []uint32{0, SeenFeedCap - 1} {
		if _, ok := got[big][h]; !ok {
			t.Errorf("the cap dropped hash %d, which it should keep", h)
		}
	}
	if want := map[uint32]int64{0xa1: 1, 0xa2: 1, 0xa3: 100}; !maps.Equal(got[other], want) {
		t.Errorf("another feed's rows = %v, want %v untouched (its age pass is the cycle end's)", got[other], want)
	}
	if len(got[off]) != 1 {
		t.Errorf("a pool-disabled feed's rows = %v, want its one row untouched", got[off])
	}
	if len(got[77]) != 1 {
		t.Errorf("a dead feed's rows = %v, want its one row untouched", got[77])
	}
}

// EvictSeenCap refuses a feed the transaction did not stamp — only a stamped
// feed's row count can have grown — and deletes nothing, even when the feed
// is over the cap and another feed was stamped. The count is read inside the
// refusing transaction, which then commits: a version that deleted before it
// refused fails here, not only one that refused nothing.
func TestEvictSeenCapRefusesAnUnstampedFeed(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.DedupDays = 10000 })
	peer := addFeed(t, s, "https://a.example/peer")
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO seen(feed_id, hash, day) SELECT ?, i, 100 FROM n`, SeenFeedCap+9, feed)
		return err
	})
	want := fmt.Sprintf("EvictSeenCap(%d): feed not stamped in this transaction", feed)
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.StampSeen(ctx, peer, []uint32{1}, 100); err != nil {
			return err
		}
		if err := tx.EvictSeenCap(ctx, feed); err == nil || err.Error() != want {
			t.Errorf("EvictSeenCap of an unstamped feed = %v, want %q", err, want)
		}
		var n int
		if err := tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM seen WHERE feed_id = ?`, feed).Scan(&n); err != nil {
			return err
		}
		if n != SeenFeedCap+10 {
			t.Errorf("after the refusal, in its transaction, the feed has %d rows, want all %d", n, SeenFeedCap+10)
		}
		return nil
	})
	got := seenRows(t, s, feed, peer)
	if n := len(got[feed]); n != SeenFeedCap+10 {
		t.Errorf("the refused feed kept %d rows after COMMIT, want all %d", n, SeenFeedCap+10)
	}
	if len(got[peer]) != 1 {
		t.Errorf("the peer's stamp = %v, want its one row committed", got[peer])
	}
}

// A dead feed's rows (srr's id-reuse hygiene) and a pool-disabled feed's rows
// are purged by the next eviction.
func TestEvictSeenPurgesDeadAndDisabledFeeds(t *testing.T) {
	s := openT(t, Options{})
	live := addFeed(t, s, "https://a.example/live")
	off := addFeed(t, s, "https://a.example/off", func(f *NewFeed) { f.DedupDays = DedupDisabled })
	stamp(t, s, live, 100, 0xbeef)
	stamp(t, s, off, 100, 0xfeed)
	stamp(t, s, 77, 100, 0xdead) // no feed 77
	evict(t, s, 101)
	got := seenRows(t, s, live, off, 77)
	if len(got[77]) != 0 {
		t.Error("a dead feed's row survived")
	}
	if len(got[off]) != 0 {
		t.Error("a disabled feed's row survived")
	}
	if len(got[live]) != 1 {
		t.Error("a live feed's row was purged")
	}
}

// seenEvictedDay is settings.seen_evicted_day, the UTC day of EvictSeen's
// last age pass; -1 when the row is absent.
func seenEvictedDay(t *testing.T, s *Store) int64 {
	t.Helper()
	day := int64(-1)
	mustRead(t, s, func(tx *Tx) error {
		err := tx.tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'seen_evicted_day'`).Scan(&day)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return day
}

// D77: EvictSeen's age, dead- and disabled-feed pass runs once per UTC day.
// A fresh store's first call runs it; a later call on the day it last ran
// (settings.seen_evicted_day) skips it, after a restart too, and still caps
// the feeds its own transaction stamped; the first call of the next day runs
// it again. So rows the day's pass would have dropped but that appeared after
// it — a dead feed's, a pool-disabled feed's, one past its horizon — wait for
// the next day's first call, and are gone after it.
func TestEvictSeenAgePassRunsOncePerUTCDay(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(ctx, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	live := addFeed(t, s, "https://a.example/live") // H = 30 (built-in)
	off := addFeed(t, s, "https://a.example/off", func(f *NewFeed) { f.DedupDays = DedupDisabled })
	big := addFeed(t, s, "https://a.example/big", func(f *NewFeed) { f.DedupDays = 10000 })
	stamp(t, s, live, 60, 1) // 40 days old on day 100
	if d := seenEvictedDay(t, s); d != -1 {
		t.Fatalf("a fresh store has seen_evicted_day %d, want no row", d)
	}
	evict(t, s, 100)
	if got := seenRows(t, s, live)[live]; len(got) != 0 {
		t.Fatalf("a fresh store's first eviction kept %v: its age pass did not run", got)
	}
	if d := seenEvictedDay(t, s); d != 100 {
		t.Fatalf("seen_evicted_day = %d after the day's pass, want 100", d)
	}

	// Written after day 100's pass: every one of these is the pass's to drop.
	stamp(t, s, live, 60, 2)
	stamp(t, s, off, 100, 0xfeed)
	// A never-existing id stands for a dead feed: DeleteFeed purges its own rows at once.
	stamp(t, s, 77, 100, 0xdead) // no feed 77
	mustWrite(t, s, func(tx *Tx) error {
		hashes := make([]uint32, SeenFeedCap+2) // all on day 100
		for i := range hashes {
			hashes[i] = uint32(i)
		}
		if err := tx.StampSeen(ctx, big, hashes, 100); err != nil {
			return err
		}
		return tx.EvictSeen(ctx, 100)
	})
	got := seenRows(t, s, live, off, 77, big)
	if len(got[live]) != 1 || len(got[off]) != 1 || len(got[77]) != 1 {
		t.Fatalf("a second eviction on day 100 dropped rows: live %v, disabled %v, dead %v; want the age pass skipped",
			got[live], got[off], got[77])
	}
	if len(got[big]) != SeenFeedCap {
		t.Fatalf("the skipped day's eviction left the feed it stamped at %d rows, want the cap %d", len(got[big]), SeenFeedCap)
	}

	if err := s.Close(); err != nil { // a restart: the day is in drr.db
		t.Fatal(err)
	}
	s = openAt(t, dir, Options{})
	evict(t, s, 100)
	if got := seenRows(t, s, live, off, 77); len(got[live]) != 1 || len(got[off]) != 1 || len(got[77]) != 1 {
		t.Fatalf("after a restart, day 100's eviction ran the age pass again: %v", got)
	}
	evict(t, s, 101)
	got = seenRows(t, s, live, off, 77, big)
	if len(got[live]) != 0 || len(got[off]) != 0 || len(got[77]) != 0 {
		t.Fatalf("day 101's first eviction kept live %v, disabled %v, dead %v; want all three purged", got[live], got[off], got[77])
	}
	if len(got[big]) != SeenFeedCap {
		t.Errorf("day 101's pass left the in-horizon feed at %d rows, want %d", len(got[big]), SeenFeedCap)
	}
	if d := seenEvictedDay(t, s); d != 101 {
		t.Errorf("seen_evicted_day = %d after day 101's pass, want 101", d)
	}
}

// The pass's day is written in the pass's own transaction: a rolled-back
// eviction leaves the day as it was, so the next call runs the pass; a day
// other than the stored one runs it, an earlier one included.
func TestEvictSeenDayCommitsWithThePass(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f") // H = 30
	errUndo := errors.New("undo")
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.EvictSeen(ctx, 100); err != nil {
			return err
		}
		return errUndo
	}); !errors.Is(err, errUndo) {
		t.Fatalf("Write = %v, want the rollback's error", err)
	}
	if d := seenEvictedDay(t, s); d != -1 {
		t.Fatalf("a rolled-back eviction left seen_evicted_day %d, want no row", d)
	}
	stamp(t, s, feed, 60, 1)
	evict(t, s, 100)
	if got := seenRows(t, s, feed)[feed]; len(got) != 0 {
		t.Fatalf("the eviction after a rolled-back one kept %v: its pass did not run", got)
	}
	stamp(t, s, feed, 50, 2) // 49 days old on day 99
	evict(t, s, 99)
	if got := seenRows(t, s, feed)[feed]; len(got) != 0 {
		t.Errorf("an eviction on an earlier day than the stored one kept %v: its pass did not run", got)
	}
	if d := seenEvictedDay(t, s); d != 99 {
		t.Errorf("seen_evicted_day = %d, want 99", d)
	}
}

// StampSeen re-dates an existing row and writes nothing for an unchanged day.
func TestStampSeenUpsertsTheDay(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	stamp(t, s, feed, 10, 7)
	stamp(t, s, feed, 12, 7)
	if got := seenRows(t, s, feed)[feed][7]; got != 12 {
		t.Errorf("day = %d, want 12", got)
	}
	mustWrite(t, s, func(tx *Tx) error {
		var before, after int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
			return err
		}
		if err := tx.StampSeen(ctx, feed, []uint32{7}, 12); err != nil {
			return err
		}
		if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
			return err
		}
		if after != before {
			t.Error("a same-day stamp rewrote the row")
		}
		return nil
	})
}

// LoadSeen copies only the selected feeds' rows; an empty selection copies
// none.
func TestLoadSeenSelectedFeedsOnly(t *testing.T) {
	s := openT(t, Options{})
	a, b, c := addFeed(t, s, "https://a.example/a"), addFeed(t, s, "https://a.example/b"), addFeed(t, s, "https://a.example/c")
	for _, f := range []int{a, b, c} {
		stamp(t, s, f, 5, uint32(100+f))
	}
	got := seenRows(t, s, a, c)
	if len(got) != 2 || got[a][uint32(100+a)] != 5 || got[c][uint32(100+c)] != 5 || got[b] != nil {
		t.Errorf("LoadSeen(a, c) = %v", got)
	}
	if got := seenRows(t, s); len(got) != 0 {
		t.Errorf("LoadSeen() = %v, want nothing", got)
	}
}

// D5: a feed id past 65535 and hashes with the high bit set
// round-trip exactly, and the cap's "hash ascending" tie order is unsigned
// order — a sign-extended int32 hash would sort 0xFFFFFFFF first and keep it.
func TestSeenHighBitHashesAndWideFeedIDs(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/wide", func(f *NewFeed) {
		f.ID, f.DedupDays = ptr(70_000), 10000
	})
	hashes := make([]uint32, 0, SeenFeedCap+1)
	for i := uint32(1); i < SeenFeedCap; i++ {
		hashes = append(hashes, i)
	}
	hashes = append(hashes, 0x8000_0000, 0xFFFF_FFFF) // 4097 rows on one day
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.StampSeen(ctx, feed, hashes, 100); err != nil {
			return err
		}
		return tx.EvictSeen(ctx, 100)
	})
	got := seenRows(t, s, feed)[feed]
	if len(got) != SeenFeedCap {
		t.Fatalf("feed %d kept %d rows, want %d", feed, len(got), SeenFeedCap)
	}
	if _, ok := got[0x8000_0000]; !ok {
		t.Error("hash 0x80000000 was dropped or did not round-trip")
	}
	if _, ok := got[0xFFFF_FFFF]; ok {
		t.Error("hash 0xFFFFFFFF survived the cap: the tie order is not unsigned")
	}
	if _, ok := got[1]; !ok {
		t.Error("hash 1 was dropped")
	}
}

func TestSeenMutatorsOnAReadTxFail(t *testing.T) {
	s := openT(t, Options{})
	mustRead(t, s, func(tx *Tx) error {
		if err := tx.StampSeen(ctx, 0, []uint32{1}, 1); err == nil {
			t.Error("StampSeen on a read Tx succeeded")
		}
		if err := tx.EvictSeen(ctx, 1); err == nil {
			t.Error("EvictSeen on a read Tx succeeded")
		}
		if err := tx.EvictSeenCap(ctx, 0); !errors.Is(err, errReadOnly) {
			t.Errorf("EvictSeenCap on a read Tx = %v, want errReadOnly", err)
		}
		return nil
	})
}

// The count guard keeps the cap exact: a feed at SeenFeedCap loses nothing,
// one row over loses exactly the oldest by day (ties: the highest hash), for
// both evictions.
func TestSeenCapBoundaryIsExact(t *testing.T) {
	for _, via := range []string{"EvictSeen", "EvictSeenCap"} {
		t.Run(via, func(t *testing.T) {
			s := openT(t, Options{})
			f := addFeed(t, s, "https://a.example/edge", func(f *NewFeed) { f.DedupDays = 10000 })
			run := func() {
				mustWrite(t, s, func(tx *Tx) error {
					if err := tx.StampSeen(ctx, f, []uint32{1}, 100); err != nil { // marks stamped
						return err
					}
					if via == "EvictSeen" {
						return tx.EvictSeen(ctx, 100)
					}
					return tx.EvictSeenCap(ctx, f)
				})
			}
			hashes := make([]uint32, SeenFeedCap-3) // with hash 1 and two day-50 rows: exactly the cap
			for i := range hashes {
				hashes[i] = uint32(i + 10)
			}
			stamp(t, s, f, 100, hashes...)
			stamp(t, s, f, 50, 5, 6)
			run()
			if n := len(seenRows(t, s, f)[f]); n != SeenFeedCap {
				t.Fatalf("at the cap: %d rows, want %d", n, SeenFeedCap)
			}
			stamp(t, s, f, 50, 7) // cap+1
			run()
			got := seenRows(t, s, f)[f]
			if len(got) != SeenFeedCap {
				t.Fatalf("at cap+1: %d rows, want %d", len(got), SeenFeedCap)
			}
			if _, ok := got[7]; ok {
				t.Error("hash 7 (day 50, highest hash) survived")
			}
			if _, ok := got[5]; !ok {
				t.Error("hash 5 was trimmed, but 7 was the one to go")
			}
			if _, ok := got[6]; !ok {
				t.Error("hash 6 was trimmed, but 7 was the one to go")
			}
		})
	}
}
