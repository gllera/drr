package engine

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The concurrent oracle (design §6.1): one writer applies random operations;
// inside each write transaction, after the engine call, it applies the same
// operation to the model and records a deep copy under the transaction's
// state ETag tuple (gen, rgen, fetched_at) — tx.Settings sees its own bumps.
// Readers compare every response with the snapshot named by the tuple they
// read in the same transaction: each response is one consistent snapshot.
// A missing gen or rgen bump is caught when the snapshot is recorded.

// snapKey is the state ETag's tuple (spec §4.1); fetched_at is in it because
// an empty phase moves fetched_at and no counter (spec §3.4).
type snapKey struct{ gen, rgen, fetchedAt int64 }

// content renders what lists and search show of a model apart from the read
// and saved flags: the feeds and their tags, the rule roster, the category
// tree, every article row, its hits and its category hits.
func (m *model) content() string {
	var b strings.Builder
	for _, f := range slices.Sorted(maps.Keys(m.tag)) {
		fmt.Fprintf(&b, "feed %d %q\n", f, m.tag[f])
	}
	for _, r := range slices.Sorted(maps.Keys(m.specs)) {
		fmt.Fprintf(&b, "rule %s %q\n", r, m.specs[r])
	}
	for _, c := range slices.Sorted(maps.Keys(m.tree)) {
		fmt.Fprintf(&b, "branch %d under %d\n", c, m.tree[c])
	}
	for _, a := range m.arts {
		fmt.Fprintf(&b, "art %d %d %d %q %v %v\n", a.id, a.feed, a.w, a.title, slices.Sorted(maps.Keys(a.hits)),
			slices.Sorted(maps.Keys(a.cats)))
	}
	return b.String()
}

// flags renders the read flags and the saved queue.
func (m *model) flags() string {
	var b strings.Builder
	for _, a := range m.arts {
		fmt.Fprintf(&b, "%d %v %d\n", a.id, a.read, a.saved)
	}
	return b.String()
}

// clone is a deep copy.
func (m *model) clone() *model {
	c := &model{arts: make([]mArt, len(m.arts)), tag: maps.Clone(m.tag), exp: maps.Clone(m.exp),
		specs: maps.Clone(m.specs), rules: maps.Clone(m.rules), tree: maps.Clone(m.tree)}
	for i, a := range m.arts {
		a.hits, a.cats = maps.Clone(a.hits), maps.Clone(a.cats)
		c.arts[i] = a
	}
	return c
}

// savedIDs is the complete saved set in save order (State.Saved).
func (m *model) savedIDs() []int64 {
	var s []mArt
	for _, a := range m.arts {
		if a.saved > 0 {
			s = append(s, a)
		}
	}
	slices.SortFunc(s, func(a, b mArt) int { return int(a.saved - b.saved) })
	out := []int64{}
	for _, a := range s {
		out = append(out, a.id)
	}
	return out
}

// stateDiff compares State with the model on what the model owns: each
// feed's total and unread, the complete saved list, each rule's total and
// unread, and the feed and rule key sets (cb, ab, health and wm are not
// modelled).
func (m *model) stateDiff(st State) string {
	var feeds []int
	for _, f := range st.Feeds {
		feeds = append(feeds, f.ID)
		var total int64
		for _, a := range m.arts {
			if a.feed == f.ID {
				total++
			}
		}
		if int64(f.Total) != total || int64(f.Unread) != m.feedUnread(f.ID) {
			return fmt.Sprintf("feed %d total/unread %d/%d, the model %d/%d", f.ID, f.Total, f.Unread, total, m.feedUnread(f.ID))
		}
	}
	if want := slices.Sorted(maps.Keys(m.tag)); !slices.Equal(feeds, want) {
		return fmt.Sprintf("feeds %v, the model %v", feeds, want)
	}
	if saved := m.savedIDs(); !slices.Equal(st.Saved, saved) {
		return fmt.Sprintf("saved %v, the model %v", st.Saved, saved)
	}
	var rules []string
	for _, r := range st.Watch {
		rules = append(rules, r.Name)
		var total int64
		for _, a := range m.arts {
			if a.hits[r.Name] {
				total++
			}
		}
		if r.Total != total || r.Unread != m.ruleUnread(r.Name) {
			return fmt.Sprintf("rule %s total/unread %d/%d, the model %d/%d", r.Name, r.Total, r.Unread, total, m.ruleUnread(r.Name))
		}
	}
	if want := slices.Sorted(maps.Keys(m.specs)); !slices.Equal(rules, want) {
		return fmt.Sprintf("rules %v, the model %v", rules, want)
	}
	return ""
}

// snapshots holds the model under every committed tuple.
type snapshots struct {
	mu    sync.Mutex
	cond  *sync.Cond
	byKey map[snapKey]*model
	last  snapKey
	lastM *model
}

func newSnapshots() *snapshots {
	sn := &snapshots{byKey: map[snapKey]*model{}}
	sn.cond = sync.NewCond(&sn.mu)
	return sn
}

// record stores m under k. It is where a missing bump shows, with no reader
// needed: a tuple that already names a different list-visible state lacks a
// bump; a content change must move gen (a reader refetches state on gen,
// spec §4.4), and a flag-only change must move rgen.
func (sn *snapshots) record(k snapKey, m *model) error {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	if prev, ok := sn.byKey[k]; ok && (prev.content() != m.content() || prev.flags() != m.flags()) {
		return fmt.Errorf("tuple %+v already names a different list-visible state: a gen or rgen bump is missing", k)
	}
	if sn.lastM != nil {
		switch {
		case m.content() != sn.lastM.content() && k.gen == sn.last.gen:
			return fmt.Errorf("the content changed between %+v and %+v without a gen bump", sn.last, k)
		case m.content() == sn.lastM.content() && m.flags() != sn.lastM.flags() && k.rgen == sn.last.rgen:
			return fmt.Errorf("read or saved flags changed between %+v and %+v without an rgen bump", sn.last, k)
		}
	}
	sn.byKey[k], sn.last, sn.lastM = m, k, m
	sn.cond.Broadcast()
	return nil
}

// wait returns the snapshot recorded under k, waiting up to d for it.
func (sn *snapshots) wait(k snapKey, d time.Duration) (*model, error) {
	deadline := time.Now().Add(d)
	timer := time.AfterFunc(d, func() {
		sn.mu.Lock()
		sn.cond.Broadcast()
		sn.mu.Unlock()
	})
	defer timer.Stop()
	sn.mu.Lock()
	defer sn.mu.Unlock()
	for {
		if m, ok := sn.byKey[k]; ok {
			return m, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no snapshot was recorded under %+v within %s", k, d)
		}
		sn.cond.Wait()
	}
}

// readOnce is one reader request: in ONE read transaction, the tuple, then a
// random page, saved lane, search or state, compared with the snapshot the
// tuple names.
func readOnce(s *Store, sn *snapshots, rng *rand.Rand) (kind string, err error) {
	err = s.Read(ctx, func(tx *Tx) error {
		st, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		k := snapKey{st.Gen, st.RGen, st.FetchedAt}
		m, err := sn.wait(k, 5*time.Second)
		if err != nil {
			return err
		}
		g := queryGen{m: m, rng: rng}
		var d string
		switch g.pick(4) {
		case 0:
			kind = "page"
			q := g.pageQuery()
			p, err := tx.ListPage(ctx, q)
			if err != nil {
				return err
			}
			if p.Gen != k.gen || p.RGen != k.rgen {
				d = fmt.Sprintf("page gen/rgen %d/%d in a transaction that read %+v", p.Gen, p.RGen, k)
			} else {
				d = pageDiff(m, q, p)
			}
		case 1:
			kind = "saved"
			p, err := tx.ListSaved(ctx)
			if err != nil {
				return err
			}
			d = savedDiff(m, p)
		case 2:
			kind = "search"
			q, pq := g.search()
			if d, _, err = searchDiff(tx, m, q, pq); err != nil {
				return err
			}
		default:
			kind = "state"
			full, err := tx.State(ctx)
			if err != nil {
				return err
			}
			d = m.stateDiff(full)
		}
		if d != "" {
			return fmt.Errorf("under %+v: %s", k, d)
		}
		return nil
	})
	return kind, err
}

// concurrentSteps is the writer's walk length (shorter under -race).
func concurrentSteps() int {
	if raceEnabled {
		return 120
	}
	return 400
}

func TestQueriesAreSnapshotConsistentUnderConcurrentCommits(t *testing.T) {
	t.Parallel()
	o := newOracle(t, 7)
	sn := newSnapshots()
	if st := settingsOf(t, o.s); sn.record(snapKey{st.Gen, st.RGen, st.FetchedAt}, o.m.clone()) != nil {
		t.Fatal("recording the initial state failed")
	}
	o.onCommit = func(tx *Tx) error {
		st, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		return sn.record(snapKey{st.Gen, st.RGen, st.FetchedAt}, o.m.clone())
	}
	o.warmUp()
	var (
		stop    atomic.Bool
		wg      sync.WaitGroup
		mu      sync.Mutex
		checked = map[string]int{}
	)
	for r := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(r), 99)) //nolint:gosec // G404: reproducible draws
			for !stop.Load() {
				kind, err := readOnce(o.s, sn, rng)
				if err != nil {
					t.Errorf("reader %d: %v", r, err)
					stop.Store(true)
					return
				}
				mu.Lock()
				checked[kind]++
				mu.Unlock()
			}
		})
	}
	// A writer failure (t.Fatal in this goroutine) still stops the readers
	// before the store is closed.
	defer func() {
		stop.Store(true)
		wg.Wait()
	}()
	for range concurrentSteps() {
		if stop.Load() {
			break
		}
		o.mutate()
	}
	stop.Store(true)
	wg.Wait()
	for _, kind := range []string{"page", "saved", "search", "state"} {
		if checked[kind] < 10 {
			t.Errorf("readers checked %v: too few %s responses to prove anything", checked, kind)
		}
	}
	if len(sn.byKey) < concurrentSteps()/2 || o.seen.emptyPhases == 0 {
		t.Errorf("only %d tuples were recorded, %d of them by an empty phase", len(sn.byKey), o.seen.emptyPhases)
	}
}

// The record-time check bites: a writer whose tag change skips its gen bump
// is reported when its snapshot is recorded, before any reader runs.
func TestSnapshotRecordCatchesAMissingBump(t *testing.T) {
	sn := newSnapshots()
	m := newModel()
	m.tag[0] = ""
	m.arts = []mArt{{id: 0, feed: 0, w: 1, title: "a", hits: map[string]bool{}}}
	if err := sn.record(snapKey{1, 0, 5}, m.clone()); err != nil {
		t.Fatal(err)
	}
	retagged := m.clone()
	retagged.tag[0] = "t0"
	if err := sn.record(snapKey{1, 0, 5}, retagged); err == nil {
		t.Error("a retag under the same tuple was accepted")
	}
	if err := sn.record(snapKey{1, 1, 5}, retagged); err == nil || !strings.Contains(err.Error(), "without a gen bump") {
		t.Errorf("a retag that moved only rgen: %v, want the missing gen bump", err)
	}
	read := m.clone()
	read.arts[0].read = true
	if err := sn.record(snapKey{1, 0, 6}, read); err == nil || !strings.Contains(err.Error(), "without an rgen bump") {
		t.Errorf("a mark that moved only fetched_at: %v, want the missing rgen bump", err)
	}
	if err := sn.record(snapKey{1, 1, 5}, read); err != nil {
		t.Errorf("a mark with its rgen bump: %v", err)
	}
	if _, err := sn.wait(snapKey{9, 9, 9}, 10*time.Millisecond); err == nil {
		t.Error("wait returned a snapshot nobody recorded")
	}
}

// TestKeysetWalkUnderCommits is spec §4.2's "keyset on article id, no
// snapshot pinning" under fire: a walk down a lane with before= from an at=
// page, while another goroutine appends above and expires below. The walk is
// paced on the writer — a commit lands between every two pages (unpaced, one
// or two landed in the whole walk). Every id that was a member throughout and
// lay below the start appears exactly once, and no id repeats.
func TestKeysetWalkUnderCommits(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://w.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	b := addFeed(t, s, "https://w.example/b")
	now := 20_000 * day
	titles := make([]string, 10)
	for i := range titles {
		titles[i] = fmt.Sprint("w", i)
	}
	for range 30 {
		now += day / 10
		phase(t, s, now, a, titles...)
		phase(t, s, now, b, titles...)
	}
	all := Lane{Kind: LaneAll}
	start := listPage(t, s, anchorQ(all, AtNewest, 7))
	top := start.Cards[0].ID
	before := map[int64]bool{}
	for _, id := range ids(t, s) {
		before[id] = true
	}
	var (
		stop, done atomic.Bool
		commits    atomic.Int64
		wg         sync.WaitGroup
		werr       error
	)
	wg.Go(func() {
		defer done.Store(true)
		writeNow := now
		for !stop.Load() {
			writeNow += day / 10
			arts := make([]*Prepared, 3)
			for i := range arts {
				p, err := Prepare(ArticleData{FeedID: a, FetchedAt: writeNow, Title: "new"}, nil)
				if err != nil {
					werr = err
					return
				}
				arts[i] = p
			}
			if err := s.Write(ctx, func(tx *Tx) error {
				if _, err := tx.Append(ctx, writeNow, arts, nil); err != nil {
					return err
				}
				_, err := tx.Expire(ctx, writeNow, 7)
				return err
			}); err != nil {
				werr = err
				return
			}
			commits.Add(1)
		}
	})
	// awaitCommit returns once a commit lands after the call: false when the
	// writer stopped or 10 s passed.
	awaitCommit := func() bool {
		seen := commits.Load()
		for deadline := time.Now().Add(10 * time.Second); commits.Load() == seen; time.Sleep(50 * time.Microsecond) {
			if done.Load() || time.Now().After(deadline) {
				return false
			}
		}
		return true
	}
	walked := map[int64]int{}
	for _, c := range start.Cards {
		walked[c.ID]++
	}
	p := start
	pages := 0
	for ; p.MoreOlder && pages < 1000; pages++ {
		if !awaitCommit() {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("premise: no commit landed before page %d (writer error: %v)", pages+1, werr)
		}
		q := PageQuery{Lane: all, Cursor: Cursor{Kind: CursorBefore, ID: p.Cards[len(p.Cards)-1].ID}, Limit: 7}
		var err error
		if err = s.Read(ctx, func(tx *Tx) (err error) { p, err = tx.ListPage(ctx, q); return err }); err != nil {
			t.Fatal(err)
		}
		for _, c := range p.Cards {
			walked[c.ID]++
		}
		if len(p.Cards) == 0 {
			break
		}
	}
	stop.Store(true)
	wg.Wait()
	if werr != nil {
		t.Fatal(werr)
	}
	after := ids(t, s)
	var lost, repeated []int64
	for _, id := range after {
		if before[id] && id <= top && walked[id] != 1 {
			lost = append(lost, id)
		}
	}
	for id, n := range walked {
		if n > 1 {
			repeated = append(repeated, id)
		}
	}
	slices.Sort(repeated)
	if len(lost) > 0 || len(repeated) > 0 {
		t.Errorf("members throughout seen ≠ once: %v; repeated: %v", lost, repeated)
	}
	gone := 0
	for id := range before {
		gone += boolInt(!slices.Contains(after, id))
	}
	if gone == 0 || after[len(after)-1] <= top || pages < 20 {
		t.Errorf("premise: the walk raced neither expiry (%d deleted) nor appends (top %d → %d), or was short (%d pages)",
			gone, top, after[len(after)-1], pages)
	}
}
