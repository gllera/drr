package engine

import (
	"database/sql"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFTSMergeProbe is D78's measurement harness, skipped unless
// DRR_FTS_PROBE names a data dir whose drr.db is at this schema (a
// production-size snapshot). It copies that drr.db into a temp dir (never
// touching the source), fsyncs the copy and drives the engine the way the
// fetch cycle does, printing each write's hold (one Store.Write, BEGIN
// IMMEDIATE through COMMIT), the FTS index's %_data row count and segments,
// and search times. It is a measurement, never a gate.
//
// DRR_FTS_PROBE_MODE: "before" is the code before D78 (FTS5's defaults set
// back on the copy — automerge 4, crisismerge 16 — and no merge rounds);
// "after" is D78 (automerge 0, crisismerge ftsCrisismerge, merge rounds after
// each cycle end or deletion); "nomerge" is D78's config
// with no rounds until the run's end (the growth bound, then the first
// merge's cost). DRR_FTS_PROBE_SCENARIO: "cycles" (default:
// DRR_FTS_PROBE_CYCLES cycles, default 10, of 40 feed sessions appending 1–5
// articles each, then the cycle end's session — an empty Append and one
// Expire of up to DRR_FTS_PROBE_EXPIRE rows, default 5,000, every feed's exp
// set to one day on the copy), "feedrm" (the biggest feed deleted in
// ExpireBudget sessions, as removeFeed does) or "search" (the index after one
// 40-session cycle in four states, searched in turn). Rounds write
// DRR_FTS_PROBE_PAGES pages (default 256), at most DRR_FTS_PROBE_ROUNDS
// (default 32) per cycle end; DRR_FTS_PROBE_CRISIS overrides crisismerge.
func TestFTSMergeProbe(t *testing.T) {
	src := os.Getenv("DRR_FTS_PROBE")
	if src == "" {
		t.Skip("DRR_FTS_PROBE names a schema-4 data dir to copy; the D78 probe is a measurement, not a gate")
	}
	p := probeConfig{
		src:      src,
		mode:     envOr("DRR_FTS_PROBE_MODE", "before"),
		scenario: envOr("DRR_FTS_PROBE_SCENARIO", "cycles"),
		cycles:   envInt(t, "DRR_FTS_PROBE_CYCLES", 10),
		expire:   envInt(t, "DRR_FTS_PROBE_EXPIRE", 5000),
		seed:     uint64(envInt(t, "DRR_FTS_PROBE_SEED", 78)),
		pages:    envInt(t, "DRR_FTS_PROBE_PAGES", 256),
		rounds:   envInt(t, "DRR_FTS_PROBE_ROUNDS", 32),
		crisis:   envInt(t, "DRR_FTS_PROBE_CRISIS", 0),
	}
	if !slices.Contains([]string{"before", "after", "nomerge"}, p.mode) {
		t.Fatalf("DRR_FTS_PROBE_MODE=%q: before, after or nomerge", p.mode)
	}
	switch p.scenario {
	case "cycles":
		probeCycles(t, p)
	case "feedrm":
		probeFeedRemoval(t, p)
	case "search":
		probeSearchStates(t, p)
	default:
		t.Fatalf("DRR_FTS_PROBE_SCENARIO=%q: cycles, feedrm or search", p.scenario)
	}
}

type probeConfig struct {
	src, mode, scenario   string
	cycles, expire        int
	seed                  uint64
	pages, rounds, crisis int
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(t *testing.T, k string, def int) int {
	t.Helper()
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s=%q: %v", k, v, err)
	}
	return n
}

// probeCopy copies src's drr.db into a fresh temp dir and fsyncs it.
func probeCopy(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	in, err := os.Open(filepath.Join(src, FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// probeStore is one copy of the snapshot, opened in the probe's mode, with
// what the workload draws from: the stored titles (so the new segments carry
// production's terms) and the feed ids.
type probeStore struct {
	s      *Store
	dir    string
	titles []string
	feeds  []int
	base   int64
	rng    *rand.Rand
	// merging is the hold of every feed session whose COMMIT merged
	// segments (the segment count did not grow).
	merging []time.Duration
}

var probeContent = strings.Repeat("<p>Lorem ipsum dolor sit amet, consectetur adipiscing elit.</p>", 60)

func openProbe(t *testing.T, p probeConfig, mode string) *probeStore {
	t.Helper()
	dir := probeCopy(t, p.src)
	// The copy expires by a one-day window, so each cycle end has old rows to
	// delete; set through a plain connection before Open.
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE feeds SET exp = 1`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	s, err := Open(ctx, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if mode == "before" {
		// FTS5's defaults, set explicitly: the copy may hold drr's values.
		setFTSConfig(t, s, "automerge", 4)
		setFTSConfig(t, s, "crisismerge", 16)
	} else {
		mustWrite(t, s, func(tx *Tx) error { return ensureFTSConfig(ctx, tx.tx) }) // the config step
		if p.crisis > 0 {
			setFTSConfig(t, s, "crisismerge", p.crisis)
		}
	}
	ps := &probeStore{s: s, dir: dir, rng: rand.New(rand.NewPCG(p.seed, 78))} //nolint:gosec // G404: a fixed seed replays the same workload in every mode
	mustRead(t, s, func(tx *Tx) error {
		titles, err := queryAll(ctx, tx.tx, func(r *sql.Rows, v *string) error { return r.Scan(v) },
			`SELECT title FROM articles WHERE title IS NOT NULL AND title <> '' ORDER BY id`)
		ps.titles = titles
		if err != nil {
			return err
		}
		ps.feeds, err = queryAll(ctx, tx.tx, func(r *sql.Rows, v *int) error { return r.Scan(v) }, `SELECT id FROM feeds ORDER BY id`)
		return err
	})
	ps.base = settingsOf(t, s).FetchedAt
	return ps
}

// feedSessions runs n feed sessions at stamp, each appending 1–5 articles to
// a random feed, and returns each session's hold and its COMMIT part.
func (ps *probeStore) feedSessions(t *testing.T, n int, stamp int64) (holds, commits []time.Duration) {
	t.Helper()
	for range n {
		feed := ps.feeds[ps.rng.IntN(len(ps.feeds))]
		preps := make([]*Prepared, 1+ps.rng.IntN(5))
		for i := range preps {
			title := ps.titles[ps.rng.IntN(len(ps.titles))]
			preps[i] = prepT(t, ArticleData{FeedID: feed, FetchedAt: stamp, Title: title, Content: probeContent})
		}
		segs := sum(ftsSegments(t, ps.s))
		hold, inside := timedWrite(t, ps.s, func(tx *Tx) error {
			_, err := tx.Append(ctx, stamp, preps, nil)
			return err
		})
		holds, commits = append(holds, hold), append(commits, hold-inside)
		if sum(ftsSegments(t, ps.s)) <= segs { // the COMMIT merged: a crisis merge (or automerge)
			ps.merging = append(ps.merging, hold)
		}
	}
	return holds, commits
}

var probeQueries = []string{"de la con", "precio de la", "ai agent building"}

func probeCycles(t *testing.T, p probeConfig) {
	ps := openProbe(t, p, p.mode)
	s := ps.s
	fmt.Printf("probe cycles mode=%s cycles=%d expire=%d pages=%d rounds=%d config=%v\n",
		p.mode, p.cycles, p.expire, p.pages, p.rounds, ftsConfig(t, ps.dir))
	fmt.Printf("start: %s\n", probeIndex(t, s))
	searchProbe(t, s, "start")

	var feedHold, feedCommit, endHold, endCommit, roundHold []time.Duration
	var cycleRounds []int
	var cycleMerge []time.Duration
	deleted := 0
	for c := 1; c <= p.cycles; c++ {
		stamp := ps.base + int64(c)*1800
		h, cm := ps.feedSessions(t, 40, stamp)
		feedHold, feedCommit = append(feedHold, h...), append(feedCommit, cm...)
		if c == p.cycles {
			fmt.Printf("before the last cycle end: %s\n", probeIndex(t, s))
			searchProbe(t, s, "pre-end")
		}
		var n int
		hold, inside := timedWrite(t, s, func(tx *Tx) error {
			if _, err := tx.Append(ctx, stamp, nil, nil); err != nil {
				return err
			}
			var err error
			n, err = tx.Expire(ctx, stamp, p.expire)
			return err
		})
		deleted += n
		endHold, endCommit = append(endHold, hold), append(endCommit, hold-inside)
		merged := ""
		if p.mode == "after" {
			r, more, total, holds := probeRounds(t, s, p)
			roundHold = append(roundHold, holds...)
			cycleRounds, cycleMerge = append(cycleRounds, r), append(cycleMerge, total)
			merged = fmt.Sprintf(" merge %d rounds (more %v) %v, max round %v;", r, more, total.Round(time.Millisecond), pct(holds, 100))
		}
		if p.mode != "nomerge" || c%20 == 0 || c == p.cycles {
			fmt.Printf("cycle %d: cycle end hold %v (commit %v), expired %d;%s %s\n", c, hold.Round(time.Millisecond),
				(hold - inside).Round(time.Millisecond), n, merged, probeIndex(t, s))
		}
	}
	fmt.Printf("feed sessions: n=%d hold max %v p95 %v p50 %v; commit max %v p95 %v; %d merged in their COMMIT, hold max %v p50 %v\n",
		len(feedHold), pct(feedHold, 100), pct(feedHold, 95), pct(feedHold, 50), pct(feedCommit, 100), pct(feedCommit, 95),
		len(ps.merging), pct(ps.merging, 100), pct(ps.merging, 50))
	fmt.Printf("cycle ends: n=%d hold max %v p95 %v p50 %v; commit max %v p95 %v; expired %d\n", len(endHold),
		pct(endHold, 100), pct(endHold, 95), pct(endHold, 50), pct(endCommit, 100), pct(endCommit, 95), deleted)
	if p.mode == "after" {
		fmt.Printf("merge rounds: n=%d hold max %v p95 %v p50 %v; per cycle rounds %v, total max %v\n", len(roundHold),
			pct(roundHold, 100), pct(roundHold, 95), pct(roundHold, 50), cycleRounds, pct(cycleMerge, 100))
	}
	fmt.Printf("end: %s\n", probeIndex(t, s))
	searchProbe(t, s, "end")
	if p.mode != "nomerge" {
		return
	}
	// The next cycle end, the first to merge: its rounds, the cycle ends
	// after it until the work is done, and the same rows from every probe
	// query across them.
	before := map[string][]int64{}
	for _, q := range probeQueries {
		before[q] = probeSearchIDs(t, s, q)
	}
	r, more, total, holds := probeRounds(t, s, p)
	fmt.Printf("first merge after %d cycles: %d rounds (more %v) %v, round hold max %v p95 %v; %s\n", p.cycles, r, more,
		total.Round(time.Millisecond), pct(holds, 100), pct(holds, 95), probeIndex(t, s))
	for more {
		r, more, total, holds = probeRounds(t, s, p)
		fmt.Printf("  next cycle end: %d rounds (more %v) %v, round hold max %v; %s\n", r, more, total.Round(time.Millisecond),
			pct(holds, 100), probeIndex(t, s))
	}
	for _, q := range probeQueries {
		if got := probeSearchIDs(t, s, q); !slices.Equal(got, before[q]) {
			t.Errorf("search %q changed across the merge: %d → %d ids", q, len(before[q]), len(got))
		}
	}
	searchProbe(t, s, "merged")
}

// probeFeedRemoval deletes the biggest feed as removeFeed does: one
// DeleteFeedBatch session of ExpireBudget rows after another until Done,
// then (after) one call's merge rounds.
func probeFeedRemoval(t *testing.T, p probeConfig) {
	ps := openProbe(t, p, p.mode)
	s := ps.s
	feed := int(queryInt(t, s, `SELECT id FROM feeds ORDER BY total DESC, id LIMIT 1`))
	total := queryInt(t, s, `SELECT total FROM feeds WHERE id = ?`, feed)
	fmt.Printf("probe feedrm mode=%s feed %d (%d articles) pages=%d config=%v; %s\n", p.mode, feed, total, p.pages,
		ftsConfig(t, ps.dir), probeIndex(t, s))
	var holds, commits []time.Duration
	t0 := time.Now()
	for done := false; !done; {
		hold, inside := timedWrite(t, s, func(tx *Tx) error {
			b, err := tx.DeleteFeedBatch(ctx, feed, ExpireBudget)
			done = b.Done
			return err
		})
		holds, commits = append(holds, hold), append(commits, hold-inside)
	}
	wall := time.Since(t0)
	var each []string
	for i := range holds {
		each = append(each, fmt.Sprintf("%d/%d", holds[i].Milliseconds(), commits[i].Milliseconds()))
	}
	fmt.Printf("sessions %d: hold max %v p50 %v; commit max %v; wall %v; %s\n  hold/commit ms: %s\n", len(holds), pct(holds, 100),
		pct(holds, 50), pct(commits, 100), wall.Round(time.Millisecond), probeIndex(t, s), strings.Join(each, " "))
	if p.mode != "before" {
		r, more, total, rh := probeRounds(t, s, p)
		fmt.Printf("merge after Done: %d rounds (more %v) %v, round hold max %v p95 %v; %s\n", r, more,
			total.Round(time.Millisecond), pct(rh, 100), pct(rh, 95), probeIndex(t, s))
	}
	searchProbe(t, s, "end")
}

// probeSearchStates compares search times between copies that hold the same
// rows and differ only in the index's segments. For each N of
// DRR_FTS_PROBE_SEARCH_N (default 10,20,30,40) feed sessions after a cycle
// end ("-" for none): "before" (automerge 4 merging as the sessions commit), "unmerged"
// (D78 in its steady state — the previous cycle end's rounds ran — plus the
// N sessions' level-0 segments, the moment before this cycle end) and
// "merged" (the same after this cycle end's rounds). Last, "crisis-bound":
// level 0 at crisismerge-1 segments, the most it holds when no round runs.
// Each query runs 300 times per copy, the copies in turn so drift hits them
// alike.
func probeSearchStates(t *testing.T, p probeConfig) {
	type state struct {
		name string
		ps   *probeStore
	}
	mk := func(name, mode string, sessions int, mergeFirst, mergeAfter bool) state {
		ps := openProbe(t, p, mode)
		if mergeFirst {
			probeRounds(t, ps.s, p)
		}
		ps.feedSessions(t, sessions, ps.base+1800)
		if mergeAfter {
			probeRounds(t, ps.s, p)
		}
		fmt.Printf("  %-14s %s\n", name, probeIndex(t, ps.s))
		return state{name, ps}
	}
	compare := func(states []state, sameRows bool) {
		for _, q := range probeQueries {
			m, _ := BuildMatch(q)
			ds := make([][]time.Duration, len(states))
			for i := range 305 {
				for k, st := range states {
					t0 := time.Now()
					mustRead(t, st.ps.s, func(tx *Tx) error {
						_, err := tx.SearchPage(ctx, m, searchAt(unscoped, AtNewest, 0, MaxPageLimit))
						return err
					})
					if i >= 5 {
						ds[k] = append(ds[k], time.Since(t0))
					}
				}
			}
			var parts []string
			for k, st := range states {
				if sameRows && k > 0 && !slices.Equal(probeSearchIDs(t, st.ps.s, q), probeSearchIDs(t, states[0].ps.s, q)) {
					t.Errorf("search %q: %s and %s differ", q, st.name, states[0].name)
				}
				rel := ""
				if k > 0 {
					rel = fmt.Sprintf(" (%+.0f%%)", 100*(float64(pct(ds[k], 50))/float64(pct(ds[0], 50))-1))
				}
				parts = append(parts, fmt.Sprintf("%s %v/%v%s", st.name, pct(ds[k], 50), pct(ds[k], 95), rel))
			}
			fmt.Printf("  search %q (median/p95): %s\n", q, strings.Join(parts, ", "))
		}
	}
	for f := range strings.SplitSeq(envOr("DRR_FTS_PROBE_SEARCH_N", "10,20,30,40"), ",") {
		if f == "-" {
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("N=%d sessions:\n", n)
		states := []state{
			mk("before", "before", n, false, false),
			mk("unmerged", "after", n, true, false),
			mk("merged", "after", n, true, true),
		}
		compare(states, true)
		for _, st := range states {
			_ = st.ps.s.Close()
		}
	}
	// The crisis bound against the snapshot as it is (FTS5's defaults, no
	// new rows): rows differ by the bound's sessions, a few hundred in 110k.
	fmt.Printf("crisis bound:\n")
	base := mk("before", "before", 0, false, false)
	cb := mk("crisis-bound", "after", 0, true, false)
	crisis := ftsCrisismerge
	if p.crisis > 0 {
		crisis = p.crisis
	}
	for ftsLevels(t, cb.ps.s)[0].segs < crisis-1 {
		cb.ps.feedSessions(t, 1, cb.ps.base+3600)
	}
	fmt.Printf("  %-14s %s\n", cb.name, probeIndex(t, cb.ps.s))
	compare([]state{base, cb}, false)
}

// ftsLevels is the store's FTS5 structure, decoded.
func ftsLevels(t *testing.T, s *Store) []ftsLevel {
	t.Helper()
	return decodeFTSStructure(t, ftsStructure(t, s))
}

// probeRounds runs a cycle end's merge rounds as mergeFTSRounds does — until
// one reports no more work or p.rounds have run — timing each one's hold.
func probeRounds(t *testing.T, s *Store, p probeConfig) (rounds int, more bool, total time.Duration, holds []time.Duration) {
	t.Helper()
	more = true
	t0 := time.Now()
	for more && rounds < p.rounds {
		t1 := time.Now()
		var err error
		if more, err = s.MergeFTS(ctx, p.pages); err != nil {
			t.Fatalf("MergeFTS: %v", err)
		}
		holds = append(holds, time.Since(t1))
		rounds++
	}
	return rounds, more, time.Since(t0), holds
}

// probeSearchIDs is every match of a search, newest first, paged from
// at=newest by before= as the reader pages it (D88).
func probeSearchIDs(t *testing.T, s *Store, q string) []int64 {
	t.Helper()
	m, _ := BuildMatch(q)
	var ids []int64
	mustRead(t, s, func(tx *Tx) error {
		pq := searchAt(unscoped, AtNewest, 0, MaxPageLimit)
		for {
			pg, err := tx.SearchPage(ctx, m, pq)
			if err != nil {
				return err
			}
			for _, c := range pg.Cards {
				ids = append(ids, c.ID)
			}
			if !pg.MoreOlder {
				return nil
			}
			pq = searchBefore(unscoped, pg.Cards[len(pg.Cards)-1].ID, MaxPageLimit)
		}
	})
	return ids
}

// timedWrite runs fn in one Store.Write and returns the hold (the whole
// Write) and the time inside fn; hold − inside is BEGIN, the precondition
// check and COMMIT, which is where FTS5 flushes and automerges.
func timedWrite(t *testing.T, s *Store, fn func(*Tx) error) (hold, inside time.Duration) {
	t.Helper()
	t0 := time.Now()
	err := s.Write(ctx, func(tx *Tx) error {
		t1 := time.Now()
		err := fn(tx)
		inside = time.Since(t1)
		return err
	})
	hold = time.Since(t0)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	return hold, inside
}

// pct is the q-th percentile (nearest rank) of ds.
func pct(ds []time.Duration, q int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := (q*len(s)+99)/100 - 1
	return s[max(i, 0)].Round(100 * time.Microsecond)
}

// probeIndex describes the FTS index: its %_data row count (the page count
// the brief names) and the segments per level as segments/merge-inputs.
func probeIndex(t *testing.T, s *Store) string {
	t.Helper()
	pages := queryInt(t, s, `SELECT count(*) FROM articles_fts_data`)
	var parts []string
	segs := 0
	for i, l := range ftsLevels(t, s) {
		segs += l.segs
		if l.segs > 0 || l.merge > 0 {
			parts = append(parts, fmt.Sprintf("L%d=%d/%d", i, l.segs, l.merge))
		}
	}
	return fmt.Sprintf("pages %d segments %d [%s]", pages, segs, strings.Join(parts, " "))
}

// searchProbe times each probe query's first page (at=newest, LaneAll, D88):
// 100 runs after 5 warm-ups, median and p95.
func searchProbe(t *testing.T, s *Store, label string) {
	t.Helper()
	for _, q := range probeQueries {
		m, ok := BuildMatch(q)
		if !ok {
			t.Fatalf("BuildMatch(%q) refused", q)
		}
		var ds []time.Duration
		var n int
		for i := range 105 {
			t0 := time.Now()
			mustRead(t, s, func(tx *Tx) error {
				pg, err := tx.SearchPage(ctx, m, searchAt(unscoped, AtNewest, 0, MaxPageLimit))
				n = len(pg.Cards)
				return err
			})
			if i >= 5 {
				ds = append(ds, time.Since(t0))
			}
		}
		fmt.Printf("search %s %q: cards %d median %v p95 %v\n", label, q, n, pct(ds, 50), pct(ds, 95))
	}
}
