package perfdb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/engine"
)

// The early search probe (design §7.4): before any HTTP code, the engine's
// Search timed on the 1M-article caught-up store under BOTH rankings, pinned
// like `make perf`, after the per-CPU calibration. Run by `make
// perf-search`; every test here skips unless DRR_PERF=1.
//
// D65 is pending: the search rows REPORT a breach of spec §8's 150 ms as
// WARN and never fail. Everything else is enforced: the calibration spread
// (environment unfit), the deep-anchor list rows' 30 ms, and the interrupt.

const (
	searchBudget = 150 * time.Millisecond // spec §8, p95
	listBudget   = 30 * time.Millisecond  // spec §8, p95
)

// perfEnv is the probe's environment: the shared cache root and the pinned
// CPUs (DRR_PERF_CPUS, else this process's affinity).
func perfEnv(t *testing.T) (root string, cpus []int) {
	t.Helper()
	if os.Getenv("DRR_PERF") != "1" {
		t.Skip("set DRR_PERF=1 (make perf-search)")
	}
	root = os.Getenv("DRR_PERF_CACHE")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(home, ".cache", "drr-perf")
	}
	var err error
	if s := os.Getenv("DRR_PERF_CPUS"); s != "" {
		cpus, err = ParseCPUList(s)
	} else {
		cpus, err = CurrentCPUs()
	}
	if err != nil {
		t.Fatal(err)
	}
	return root, cpus
}

// TestPerfStoreBuild builds whatever cache entry is missing (unpinned, on all
// cores): caught-up first, then the backlog from it.
func TestPerfStoreBuild(t *testing.T) {
	root, _ := perfEnv(t)
	for _, d := range []Dist{CaughtUp, Backlog} {
		start := time.Now()
		dir, err := Cached(ctx, root, Production(d))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %s (%s)", d, dir, time.Since(start).Round(time.Second))
	}
}

// calibrate refuses an unfit environment (D61 c) and reports each CPU.
func calibrate(t *testing.T, cpus []int) {
	t.Helper()
	times, err := Calibrate(cpus)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range cpus {
		t.Logf("calibration cpu %d: %s", c, times[i].Round(time.Microsecond))
	}
	if err := CheckSpread(cpus, times); err != nil {
		t.Fatal(err)
	}
}

// probeStore clones the caught-up cache entry (a run never writes the cache)
// and opens the clone.
func probeStore(t *testing.T, root string) (*engine.Store, string) {
	t.Helper()
	src, err := Cached(ctx, root, Production(CaughtUp))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "store")
	if err := Clone(ctx, src, dir); err != nil {
		t.Fatal(err)
	}
	st, err := engine.Open(ctx, dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, dir
}

// timed runs fn once to warm up, then n times, returning the samples.
func timed(n int, fn func() error) ([]time.Duration, error) {
	if err := fn(); err != nil {
		return nil, err
	}
	out := make([]time.Duration, 0, n)
	for range n {
		start := time.Now()
		if err := fn(); err != nil {
			return nil, err
		}
		out = append(out, time.Since(start))
	}
	return out, nil
}

// pct is the nearest-rank percentile: the ceil(p·n)-th smallest sample.
func pct(ds []time.Duration, p float64) time.Duration {
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[max(int(math.Ceil(p*float64(len(s))))-1, 0)]
}

func row(group, shape string, ds []time.Duration, limit time.Duration, matches int64, verdict string) string {
	perMatch := "-"
	if matches > 0 {
		perMatch = fmt.Sprintf("%.2f", float64(pct(ds, 0.5).Microseconds())/float64(matches))
	}
	return fmt.Sprintf("%-7s %-34s n=%-3d p50 %-9s p95 %-9s max %-9s limit %-6s matches %-7d µs/match %-6s %s",
		group, shape, len(ds), pct(ds, 0.5).Round(10*time.Microsecond), pct(ds, 0.95).Round(10*time.Microsecond),
		slices.Max(ds).Round(10*time.Microsecond), limit, matches, perMatch, verdict)
}

// searchVerdict is a search row's verdict under D65's interim rule. Role ""
// is the production ranking's row: reported, never gated — WARN over the
// budget. Any other role ("the other ranking", "concurrent") is
// information. Under every role, a p95 over the budget or within 20 % of it
// is marked and flagged: the operator rules on D65 from both rankings.
func searchVerdict(role string, p95 time.Duration) (verdict string, flagged bool) {
	over, near := p95 > searchBudget, p95*5 >= searchBudget*4
	switch {
	case role == "" && over:
		return "WARN (over budget; D65 pending: reported, not gated)", true
	case role == "" && near:
		return "PASS (NEAR: within 20 % of the budget)", true
	case role == "":
		return "PASS", false
	case over:
		return "info (" + role + "; OVER budget)", true
	case near:
		return "info (" + role + "; NEAR: within 20 % of the budget)", true
	}
	return "info (" + role + ")", false
}

// D65's interim verdicts on the probe's search rows (it needs no DRR_PERF):
// the production ranking's row WARNs over the budget and never fails; under
// every role, a p95 over the budget or within 20 % of it is flagged.
func TestSearchVerdict(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		role    string
		p95     time.Duration
		prefix  string
		flagged bool
	}{
		{"", 100 * ms, "PASS", false},
		{"", 119 * ms, "PASS", false},
		{"", 120 * ms, "PASS (NEAR", true},
		{"", 150 * ms, "PASS (NEAR", true},
		{"", 151 * ms, "WARN (over budget", true},
		{"the other ranking", 39 * ms, "info (the other ranking)", false},
		{"the other ranking", 127 * ms, "info (the other ranking; NEAR", true},
		{"the other ranking", 153 * ms, "info (the other ranking; OVER", true},
		{"concurrent", 313 * ms, "info (concurrent; OVER", true},
	} {
		v, f := searchVerdict(c.role, c.p95)
		if !strings.HasPrefix(v, c.prefix) || f != c.flagged || strings.Contains(v, "FAIL") {
			t.Errorf("searchVerdict(%q, %s) = %q, %v; want %q…, %v", c.role, c.p95, v, f, c.prefix, c.flagged)
		}
	}
}

func TestPerfSearchProbe(t *testing.T) {
	root, cpus := perfEnv(t)
	calibrate(t, cpus)
	st, dir := probeStore(t, root)
	sh, err := DeriveShapes(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if m := sh.Missing(); len(m) > 0 {
		t.Fatalf("the perf store lacks shapes %v", m)
	}
	stats, err := ReadStats(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := Key(ctx, Production(CaughtUp))
	t.Logf("go %s GOMAXPROCS %d cpus %v; SQLite %s; cache %s", runtime.Version(), runtime.GOMAXPROCS(0), cpus, stats.SQLiteVersion, key)
	t.Logf("%d articles, %d feeds, drr.db %d MB (bodies %d MB), %d FTS5 segments", stats.Articles, stats.Feeds,
		stats.DBBytes>>20, stats.BodyBytes>>20, stats.FTSSegments)
	t.Logf("production ranking: SearchRankWindow = %d (D65 pending); sequential timing is search's best case", engine.SearchRankWindow)
	type shape struct {
		name, q string
		scope   engine.Lane
	}
	shapes := []shape{
		{`"con"*`, "con", engine.Lane{Kind: engine.LaneAll}},
		{`"des"*`, "des", engine.Lane{Kind: engine.LaneAll}},
		{`"de" "la" "con"*`, "de la con", engine.Lane{Kind: engine.LaneAll}},
		{`t:` + sh.SmallTag + ` "con"*`, "con", engine.Lane{Kind: engine.LaneTag, Name: sh.SmallTag}},
	}
	var report, flagged []string
	add := func(r string, flag bool) {
		report = append(report, r)
		if flag {
			flagged = append(flagged, r)
		}
	}
	for _, window := range []int{0, 20_000} {
		restore := engine.SetSearchRankWindowForTest(window)
		for _, s := range shapes {
			match, ok := engine.BuildMatch(s.q)
			if !ok {
				t.Fatalf("%q builds no query", s.q)
			}
			matches, err := MatchCount(ctx, dir, match)
			if err != nil {
				t.Fatal(err)
			}
			ds, err := timed(40, func() error {
				return st.Read(ctx, func(tx *engine.Tx) error { _, err := tx.Search(ctx, match, s.scope); return err })
			})
			if err != nil {
				t.Fatal(err)
			}
			role := ""
			if window != engine.SearchRankWindow {
				role = "the other ranking"
			}
			verdict, flag := searchVerdict(role, pct(ds, 0.95))
			add(row("search", fmt.Sprintf("%s window=%d", s.name, window), ds, searchBudget, matches, verdict), flag)
		}
		restore()
	}
	// Two concurrent exact "con"* (each request's wall time): modernc
	// serializes FTS5 ranking across connections (design §11.3).
	restore := engine.SetSearchRankWindowForTest(0)
	var (
		mu    sync.Mutex
		pairs []time.Duration
	)
	for range 20 {
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				start := time.Now()
				err := st.Read(ctx, func(tx *engine.Tx) error {
					_, err := tx.Search(ctx, `"con"*`, engine.Lane{Kind: engine.LaneAll})
					return err
				})
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					t.Error(err)
				}
				pairs = append(pairs, time.Since(start))
			})
		}
		wg.Wait()
	}
	restore()
	verdict, flag := searchVerdict("concurrent", pct(pairs, 0.95))
	add(row("search", `two concurrent "con"* (exact)`, pairs, searchBudget, 0, verdict), flag)
	// The deep-anchor pages (spec §8's list budget; gated).
	for _, l := range []engine.Lane{{Kind: engine.LaneTag, Name: sh.BigTag}, {Kind: engine.LaneAll}} {
		q := engine.PageQuery{Lane: l, Cursor: engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtID, ID: sh.DeepID}, Limit: engine.MaxPageLimit}
		ds, err := timed(100, func() error {
			return st.Read(ctx, func(tx *engine.Tx) error { _, err := tx.ListPage(ctx, q); return err })
		})
		if err != nil {
			t.Fatal(err)
		}
		verdict := "PASS"
		if pct(ds, 0.95) > listBudget {
			verdict = "FAIL"
			t.Errorf("%s at the deep anchor: p95 %s over the %s budget", l, pct(ds, 0.95), listBudget)
		}
		add(row("list", fmt.Sprintf("%s at=%d", l, sh.DeepID), ds, listBudget, 0, verdict), false)
	}
	t.Log("\n" + strings.Join(report, "\n"))
	// D65's evidence, every shape under both rankings. A scoped row gains
	// nothing from the window when its scope is narrow: the bounded statement
	// walks the global matches newest first until the window fills IN scope,
	// i.e. all of them for t:small ("matches" is the global count).
	if len(flagged) > 0 {
		t.Logf("D65 evidence: search rows over the %s budget or within 20 %% of it, under either ranking"+
			" (a narrow scope gains nothing from the window, which walks every global match to fill it):\n%s",
			searchBudget, strings.Join(flagged, "\n"))
	}
}

// TestPerfSearchInterrupt proves modernc interrupts a ranking IN its first
// step (design §6.1): an exact "con"* under a deadline of a quarter of its
// median returns DeadlineExceeded within the deadline + 25 ms, and the pool
// then answers a full search and a cheap query. The full search right after
// each interrupt is timed: D67's row (a search started right after a
// cancelled one; the reader cancels on every keystroke), info until 3b.8's
// make perf carries it.
func TestPerfSearchInterrupt(t *testing.T) {
	root, cpus := perfEnv(t)
	calibrate(t, cpus)
	st, _ := probeStore(t, root)
	defer engine.SetSearchRankWindowForTest(0)()
	all := engine.Lane{Kind: engine.LaneAll}
	search := func(c context.Context) error {
		return st.Read(c, func(tx *engine.Tx) error { _, err := tx.Search(c, `"con"*`, all); return err })
	}
	ds, err := timed(5, func() error { return search(ctx) })
	if err != nil {
		t.Fatal(err)
	}
	var after []time.Duration
	for i := range 5 {
		deadline := pct(ds, 0.5) / 4
		sctx, cancel := context.WithTimeout(ctx, deadline)
		start := time.Now()
		err := search(sctx)
		elapsed := time.Since(start)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("run %d: a search past its %s deadline returned %v, want DeadlineExceeded", i, deadline, err)
		}
		if elapsed > deadline+25*time.Millisecond {
			t.Errorf("run %d: interrupted after %s, want within %s + 25ms (median %s)", i, elapsed, deadline, pct(ds, 0.5))
		}
		t.Logf("run %d: deadline %s, returned after %s", i, deadline.Round(time.Millisecond), elapsed.Round(time.Millisecond))
		start = time.Now()
		if err := search(ctx); err != nil {
			t.Errorf("run %d: the full search right after the interrupt: %v", i, err)
		}
		after = append(after, time.Since(start))
	}
	verdict, _ := searchVerdict("D67", pct(after, 0.95))
	t.Log("\n" + row("search", `"con"* right after a cancelled one`, after, searchBudget, 0, verdict) +
		fmt.Sprintf("\n        (the same search uncancelled: p50 %s)", pct(ds, 0.5).Round(10*time.Microsecond)))
	if err := st.Read(ctx, func(tx *engine.Tx) error {
		_, err := tx.ListPage(ctx, engine.PageQuery{Lane: all, Cursor: engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtNewest}, Limit: 10})
		return err
	}); err != nil {
		t.Errorf("a cheap query after the interrupts: %v", err)
	}
}
