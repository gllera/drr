package engine

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// errHalt is the refusal of every mutation past k: the simulated crash.
var errHalt = errors.New("halt: stop-after-k")

// stopAfter is the crash seam's test FS (design §2.2): it counts every
// counted mutation (Create, WriteAt, Truncate, Sync, SyncDir, Remove,
// Commit) and refuses each one past left BEFORE delegating. left < 0 never
// refuses (the clean run, which only counts).
type stopAfter struct {
	inner    FS
	mu       sync.Mutex
	left     int
	attempts int
}

func (s *stopAfter) take() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	if s.left < 0 {
		return nil
	}
	if s.left == 0 {
		return errHalt
	}
	s.left--
	return nil
}

type stopFile struct {
	inner File
	s     *stopAfter
}

func (s *stopAfter) Create(name string) (File, error) {
	if err := s.take(); err != nil {
		return nil, err
	}
	f, err := s.inner.Create(name)
	if err != nil {
		return nil, err
	}
	return &stopFile{inner: f, s: s}, nil
}

func (s *stopAfter) OpenRW(name string) (File, error) {
	f, err := s.inner.OpenRW(name)
	if err != nil {
		return nil, err
	}
	return &stopFile{inner: f, s: s}, nil
}

func (s *stopAfter) Stat(name string) (int64, error) { return s.inner.Stat(name) }

func (s *stopAfter) SyncDir(dir string) error {
	if err := s.take(); err != nil {
		return err
	}
	return s.inner.SyncDir(dir)
}

func (s *stopAfter) Remove(name string) error {
	if err := s.take(); err != nil {
		return err
	}
	return s.inner.Remove(name)
}

func (s *stopAfter) Commit() error {
	if err := s.take(); err != nil {
		return err
	}
	return s.inner.Commit()
}

func (f *stopFile) WriteAt(p []byte, off int64) (int, error) {
	if err := f.s.take(); err != nil {
		return 0, err
	}
	return f.inner.WriteAt(p, off)
}

func (f *stopFile) Truncate(size int64) error {
	if err := f.s.take(); err != nil {
		return err
	}
	return f.inner.Truncate(size)
}

func (f *stopFile) Sync() error {
	if err := f.s.take(); err != nil {
		return err
	}
	return f.inner.Sync()
}

func (f *stopFile) Close() error { return f.inner.Close() }

// crashBase is the script's day zero: a whole number of days, so stamp/86400
// is the day index.
const crashBase = 19_000 * day

// record is one feed's fetched batch in a fetch-phase step.
type record struct {
	feed   int
	arts   []ArticleData // FetchedAt is set to the phase's stamp
	own    []string      // the keys this record's upload produced (the D3 gate)
	stamps []uint32      // seen hashes
}

// fetchPhase is one fetch write phase, engine-level: the own-key stat gate
// discards a record with a vanished file (D3), then Append, the seen stamps
// and eviction, and Expire with a budget of 3.
func fetchPhase(stamp int64, recs ...record) func(*Store) error {
	return func(s *Store) error {
		return s.Write(ctx, func(tx *Tx) error {
			var (
				preps []*Prepared
				kept  []record
			)
			sizes := map[string]int64{}
			for _, r := range recs {
				got, missing, err := tx.StatAssets(ctx, r.own)
				if err != nil {
					return err
				}
				if len(missing) > 0 {
					continue
				}
				maps.Copy(sizes, got)
				kept = append(kept, r)
				for _, ad := range r.arts {
					ad.FetchedAt = stamp
					p, err := Prepare(ad, nil)
					if err != nil {
						return err
					}
					preps = append(preps, p)
				}
			}
			res, err := tx.Append(ctx, stamp, preps, sizes)
			if err != nil {
				return err
			}
			today := res.Stamp / day
			for _, r := range kept {
				if err := tx.StampSeen(ctx, r.feed, r.stamps, today); err != nil {
					return err
				}
			}
			if err := tx.EvictSeen(ctx, today); err != nil {
				return err
			}
			_, err = tx.Expire(ctx, res.Stamp, 3)
			return err
		})
	}
}

// crashStep is one step of the script: a file action before the write (the
// fake fan-out's uploads), then exactly one Write or one SweepAssets.
type crashStep struct {
	name    string
	pre     func(t *testing.T, s *Store)
	run     func(s *Store) error
	appends bool // the step writes at least one member
	// check, run by the clean run only, asserts that the step did what its
	// name says, so an edit to the script cannot quietly stop exercising a
	// path.
	check func(t *testing.T, s *Store)
}

// putAssets is a step's fake fan-out: it writes the given keys' files.
func putAssets(keys ...string) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		for _, k := range keys {
			writeAsset(t, s, k, []byte("media "+k))
		}
	}
}

func withWrite(fn func(tx *Tx) error) func(*Store) error {
	return func(s *Store) error { return s.Write(ctx, fn) }
}

func sweep(s *Store) error {
	_, err := s.SweepAssets(ctx)
	return err
}

func long(word string) string { return strings.Repeat(word+" ", 40) }

// wantIDs is a check: the live article ids are exactly want.
func wantIDs(want ...int64) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		if got := ids(t, s); !slices.Equal(got, want) {
			t.Fatalf("ids = %v, want %v", got, want)
		}
	}
}

// wantRef is a check: key's asset_refs row has n references (n < 0: no row,
// and no file).
func wantRef(key string, n int64) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) {
		t.Helper()
		r, ok := assetRefs(t, s)[key]
		switch {
		case n < 0 && ok:
			t.Fatalf("%s: asset_refs row %+v, want none", key, r)
		case n < 0:
			p, _ := assetPath(s.Dir(), key)
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("%s: the file survived the sweep: %v", key, err)
			}
		case !ok || r.N != n:
			t.Fatalf("%s: asset_refs row %+v (present %v), want n = %d", key, r, ok, n)
		}
	}
}

// both runs two checks.
func both(a, b func(t *testing.T, s *Store)) func(t *testing.T, s *Store) {
	return func(t *testing.T, s *Store) { a(t, s); b(t, s) }
}

// The script's feeds, as the warm snapshot creates them.
const (
	feedA = 0 // exp 3 days
	feedB = 1
	feedC = 2 // exp 3 days, deleted by step "delete C"
)

// crashSteps is the deterministic script (design §2.2): fetch phases with
// shared and vanished assets, rotations (RotateSize 400), expiry with a
// budget of 3 that one phase uses up, a mark, a save of an expiry-age article
// that must survive, a watch-rule change, a feed deletion that releases a
// shared key and zeroes another, a key raised from n = 0, a dd change, a
// same-second phase, and sweeps. Expiry deletes fetched_at < stamp − 3 days,
// so a phase at day N expires what was fetched before day N−3; the checks
// pin each step's effect.
func crashSteps() []crashStep {
	k := assetKey
	return []crashStep{
		{name: "fetch d1", pre: putAssets(k(4)), appends: true, run: fetchPhase(crashBase+1*day,
			record{feed: feedA, arts: []ArticleData{{FeedID: feedA, Title: "alpha three", Content: img(k(4), k(1))}}, own: []string{k(4)}, stamps: []uint32{11, 12}},
			record{feed: feedB, arts: []ArticleData{{FeedID: feedB, Title: "delta"}}, stamps: []uint32{21}})},
		{name: "fetch d1+60s", pre: putAssets(k(5)), appends: true, run: fetchPhase(crashBase+1*day+60,
			record{feed: feedC, arts: []ArticleData{{FeedID: feedC, Title: "epsilon", Content: img(k(5))}}, own: []string{k(5)}, stamps: []uint32{31}})},
		{name: "mark read", run: withWrite(func(tx *Tx) error { _, err := tx.MarkRead(ctx, []int64{0, 2, 4}, true); return err })},
		{name: "save beta", run: withWrite(func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, 1, true); return err })},
		{name: "fetch d2 (rotations)", appends: true, run: fetchPhase(crashBase+2*day,
			record{feed: feedA, arts: []ArticleData{
				{FeedID: feedA, Title: "alpha long one", Content: long("first")},
				{FeedID: feedA, Title: "long two", Content: long("second")},
				{FeedID: feedA, Title: "alpha long three", Content: long("third")},
			}, stamps: []uint32{13}},
			record{feed: feedB, arts: []ArticleData{{FeedID: feedB, Title: "delta long", Content: long("fourth")}}, stamps: []uint32{22}})},
		{name: "change rule", run: withWrite(func(tx *Tx) error {
			_, err := tx.SetWatchRule(ctx, "alpha", "title=/alpha|delta/i", crashBase+2*day+5)
			return err
		})},
		{name: "fetch d3 (a vanished asset)", appends: true,
			pre: func(t *testing.T, s *Store) {
				putAssets(k(6), k(7), k(8))(t, s)
				p, _ := assetPath(s.Dir(), k(6))
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			},
			run: fetchPhase(crashBase+3*day,
				record{feed: feedA, arts: []ArticleData{{FeedID: feedA, Title: "discarded", Content: img(k(6))}}, own: []string{k(6)}, stamps: []uint32{14}},
				record{feed: feedB, arts: []ArticleData{{FeedID: feedB, Title: "zeta", Content: img(k(7), k(2))}}, own: []string{k(7)}, stamps: []uint32{23}},
				record{feed: feedC, arts: []ArticleData{{FeedID: feedC, Title: "omega delta", Content: img(k(8), k(7))}}, own: []string{k(8)}, stamps: []uint32{32}}),
			check: both(wantIDs(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12), wantRef(k(7), 2))},
		{name: "sweep 1", run: sweep},
		{name: "fetch d4 (expiry: alpha one, gamma)", appends: true, run: fetchPhase(crashBase+4*day,
			record{feed: feedB, arts: []ArticleData{{FeedID: feedB, Title: "eta"}}, stamps: []uint32{24}}),
			check: wantIDs(1, 2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13)},
		{name: "fetch d5 (expiry: alpha three, epsilon)", run: fetchPhase(crashBase + 5*day),
			check: both(wantIDs(1, 2, 5, 7, 8, 9, 10, 11, 12, 13), wantRef(k(5), 0))},
		{name: "mark unread", run: withWrite(func(tx *Tx) error { _, err := tx.MarkRead(ctx, []int64{2}, false); return err }),
			check: func(t *testing.T, s *Store) {
				t.Helper()
				if r := articleRows(t, s); r[1].ID != 2 || r[1].Read {
					t.Fatalf("article 2 = %+v, want it unread again", r[1])
				}
			}},
		{name: "unsave beta", run: withWrite(func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, 1, false); return err })},
		{name: "fetch d6 (beta expires; the budget runs out)", appends: true, run: fetchPhase(crashBase+6*day,
			record{feed: feedA, arts: []ArticleData{{FeedID: feedA, Title: "theta", Content: long("fifth")}}, stamps: []uint32{15}}),
			check: wantIDs(2, 5, 9, 10, 11, 12, 13, 14)},
		{name: "delete C", run: withWrite(func(tx *Tx) error {
			r, err := tx.DeleteFeed(ctx, feedC)
			if err == nil && r.Articles != 1 {
				return fmt.Errorf("delete C deleted %d articles, want 1 (omega delta)", r.Articles)
			}
			return err
		}), check: both(wantRef(k(8), 0), wantRef(k(7), 1))},
		{name: "fetch d6+30s (raise from 0; expiry: the budget's rest)", appends: true, run: fetchPhase(crashBase+6*day+30,
			record{feed: feedA, arts: []ArticleData{{FeedID: feedA, Title: "iota", Content: img(k(5))}}, own: []string{k(5)}, stamps: []uint32{16}}),
			check: both(wantIDs(2, 5, 10, 11, 13, 14, 15), wantRef(k(5), 1))},
		{name: "sweep 2", run: sweep, check: wantRef(k(8), -1)},
		{name: "dd 2", run: withWrite(func(tx *Tx) error { return tx.SetDedupDays(ctx, 2) })},
		{name: "fetch d9 (empty)", run: fetchPhase(crashBase + 9*day)},
		{name: "fetch d9 (same second)", appends: true, run: fetchPhase(crashBase+9*day,
			record{feed: feedB, arts: []ArticleData{{FeedID: feedB, Title: "kappa alpha"}}, stamps: []uint32{25}})},
		{name: "sweep 3", run: sweep},
	}
}

// warmCrashStore builds the starting state and snapshots it: feeds A, B, C, a
// watch rule, and a day-0 phase whose articles reference shared assets.
func warmCrashStore(t *testing.T) (snap string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(ctx, dir, Options{RotateSize: 400})
	if err != nil {
		t.Fatal(err)
	}
	addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 3 })
	addFeed(t, s, "https://a.example/b")
	addFeed(t, s, "https://a.example/c", func(f *NewFeed) { f.ExpireDays = 3 })
	setRule(t, s, "alpha", "title=/alpha/i", crashBase)
	k := assetKey
	putAssets(k(1), k(2), k(3))(t, s)
	if err := fetchPhase(crashBase,
		record{feed: feedA, arts: []ArticleData{
			{FeedID: feedA, Title: "alpha one", Content: img(k(1), k(2))},
			{FeedID: feedA, Title: "beta", Content: img(k(1))},
		}, own: []string{k(1), k(2)}, stamps: []uint32{1, 2}},
		record{feed: feedB, arts: []ArticleData{{FeedID: feedB, Title: "alpha two", Content: img(k(2))}}, own: []string{k(2)}, stamps: []uint32{3}},
		record{feed: feedC, arts: []ArticleData{{FeedID: feedC, Title: "gamma", Content: img(k(3))}}, own: []string{k(3)}, stamps: []uint32{4}},
	)(s); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	snap = t.TempDir()
	snapshotStore(t, dir, snap)
	return snap
}

// cleanRun runs every step without a halt, recording the mutation count T, a
// digest after every step (clean[0] is the starting state) and the final full
// state.
func cleanRun(t *testing.T, snap string, steps []crashStep) (total int, clean [][]string, final []string) {
	t.Helper()
	counter := &stopAfter{inner: osFS{}, left: -1}
	s := openAt(t, restoreStore(t, snap), Options{RotateSize: 400, FS: counter})
	clean = [][]string{digest(t, s)}
	for _, st := range steps {
		if st.pre != nil {
			st.pre(t, s)
		}
		if err := st.run(s); err != nil {
			t.Fatalf("clean run, step %q: %v", st.name, err)
		}
		if st.check != nil && !t.Run("clean/"+st.name, func(t *testing.T) { st.check(t, s) }) {
			t.FailNow()
		}
		clean = append(clean, digest(t, s))
	}
	requireClean(t, s)
	return counter.attempts, clean, fullState(t, s)
}

// TestCrashAtEveryMutation is design §2.2 / spec §8: for every k, refuse the
// (k+1)-th mutation, reopen as a fresh process, and assert all-or-nothing,
// that no committed id or byte moved, that residue is trimmed, that
// re-running the rest converges to the clean run (the assets/ listing and
// every pack byte included), and that the store is writable.
func TestCrashAtEveryMutation(t *testing.T) {
	steps := crashSteps()
	snap := warmCrashStore(t)
	total, clean, final := cleanRun(t, snap, steps)
	if total < 50 {
		t.Fatalf("the script makes only %d mutations; it no longer exercises the seam", total)
	}
	for k := range total {
		dir := restoreStore(t, snap)
		halter := &stopAfter{inner: osFS{}, left: k}
		s, err := Open(ctx, dir, Options{RotateSize: 400, FS: halter})
		if err != nil {
			t.Fatal(err)
		}
		h := -1
		for i, st := range steps {
			if st.pre != nil {
				st.pre(t, s)
			}
			if err := st.run(s); err != nil {
				if !errors.Is(err, errHalt) {
					t.Fatalf("k=%d step %q: %v, want the halt", k, st.name, err)
				}
				h = i
				break
			}
		}
		if h < 0 {
			t.Fatalf("k=%d: no step halted (T=%d)", k, total)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		// A fresh process.
		s = openAt(t, dir, Options{RotateSize: 400})
		r := checkOf(t, s)
		if !r.OK() {
			t.Fatalf("k=%d (halt in %q): check errors %q", k, steps[h].name, r.Errors)
		}
		for _, w := range r.Warnings {
			if !strings.Contains(w, "crash residue") {
				t.Fatalf("k=%d: unexpected warning %q", k, w)
			}
		}
		// All or nothing: steps before h committed, step h did not. The
		// digest's member hashes are what proves no committed byte moved.
		if d := diffLines(digest(t, s), clean[h]); d != "" {
			t.Fatalf("k=%d (halt in %q): state is not the clean state after %d steps: %s", k, steps[h].name, h, d)
		}
		// The replay writes the very members the halted attempt did, so its
		// residue would be overwritten byte for byte; when an append is still
		// to come, add a different writer's residue, which only that append's
		// ftruncate can remove.
		if slices.ContainsFunc(steps[h:], func(st crashStep) bool { return st.appends }) {
			appendResidue(t, s)
		}
		// Convergence: re-run h…N (step h's uploads re-written, its batch
		// re-delivered).
		for i := h; i < len(steps); i++ {
			if steps[i].pre != nil {
				steps[i].pre(t, s)
			}
			if err := steps[i].run(s); err != nil {
				t.Fatalf("k=%d: replay of %q: %v", k, steps[i].name, err)
			}
			if steps[i].appends {
				st := settingsOf(t, s)
				fi, err := os.Stat(packPath(s.packs.dir, st.Pack))
				if err != nil {
					t.Fatalf("k=%d: after replaying %q: %v", k, steps[i].name, err)
				}
				if fi.Size() != st.PackSize {
					t.Fatalf("k=%d: after replaying %q the current pack is %d bytes, pack_size %d: residue not trimmed",
						k, steps[i].name, fi.Size(), st.PackSize)
				}
			}
		}
		requireClean(t, s)
		if d := diffLines(fullState(t, s), final); d != "" {
			t.Fatalf("k=%d (halt in %q): the replay did not converge: %s", k, steps[h].name, d)
		}
		// Writable: no lock left behind (there is no lock file).
		mustWrite(t, s, func(*Tx) error { return nil })
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("T = %d mutations, %d steps", total, len(steps))
}

// appendResidue appends bytes past the current pack's committed size, as an
// append that crashed before COMMIT leaves them.
func appendResidue(t *testing.T, s *Store) {
	t.Helper()
	st := settingsOf(t, s)
	f, err := os.OpenFile(packPath(s.packs.dir, st.Pack), os.O_WRONLY|os.O_CREATE, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	// Longer than any member the tests append next, so only that append's
	// final ftruncate can remove it (a pwrite over it would not).
	residue := []byte(strings.Repeat("residue of another writer ", 64))
	if _, err := f.WriteAt(residue, max(fi.Size(), st.PackSize)); err != nil {
		t.Fatal(err)
	}
}

// The engine-level form of spec §8's "a mark committed between the snapshot
// and the write transaction leaves counters equal to a recount": the fan-out's
// read scope copies a feed's state; then a mark (of a row the next expiry
// deletes, and of one it would delete but for the save) and a save commit;
// then the write phase appends and expires. Expiry's deltas come from its
// DELETE … RETURNING, so the deleted read row costs no unread.
func TestMarkBetweenSnapshotAndWritePhase(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	setRule(t, s, "all", "title=/./", 1)
	old := phase(t, s, 1000, feed, "old one", "old two", "old three")
	var snap FeedRow
	mustRead(t, s, func(tx *Tx) (err error) { snap, err = tx.Feed(ctx, feed); return err })
	mustWrite(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, old.IDs[1:], true); err != nil {
			return err
		}
		_, _, err := tx.SetSaved(ctx, old.IDs[2], true)
		return err
	})
	if snap.Unread != 3 {
		t.Fatalf("premise: the snapshot predates the mark (unread %d)", snap.Unread)
	}
	if err := fetchPhase(1000+2*day, record{feed: feed, arts: []ArticleData{{FeedID: feed, Title: "new"}}})(s); err != nil {
		t.Fatal(err)
	}
	requireClean(t, s)
	f := feedRow(t, s, feed)
	if f.Total != 2 || f.Unread != 1 {
		t.Errorf("feed = %d total / %d unread, want 2 / 1 (the saved, read old article and the new one)", f.Total, f.Unread)
	}
	if got := ids(t, s); len(got) != 2 || got[0] != old.IDs[2] {
		t.Errorf("ids = %v, want the saved article to survive expiry", got)
	}
}

// Random bytes past pack_size (a crashed append's residue) are trimmed by the
// next append; the store-level companion of the pack writer's unit test.
func TestResiduePastPackSizeIsTrimmedByTheNextAppend(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "first")
	appendResidue(t, s)
	if r := checkOf(t, s); !r.OK() || len(r.Warnings) != 1 {
		t.Fatalf("residue report = %+v, want one warning", r)
	}
	phase(t, s, 2000, feed, "second")
	requireClean(t, s)
}
