package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/internal/perfdb"
)

// make perf (spec §8, step-3 design §7, D61): the read API's performance
// gate, measured as client-observed round trips through the real handlers
// (an in-process httptest server over loopback, one keep-alive client) on the
// 1M-article perf stores (internal/perfdb, D62), cloned from the shared cache
// so a run never writes it. TestPerfBuild builds what the cache lacks,
// unpinned; TestPerf measures, pinned (taskset, GOMAXPROCS), after the
// per-CPU calibration. Both skip unless DRR_PERF=1, so test-be never runs
// them.
//
// Verdicts. The four spec budgets gate per shape (D61 a) and the four write
// ceilings gate (D61 b): a breach FAILs `make perf`. The search rows WARN
// instead: informational by the maintainer's decision (D77 (4)) until the
// production store passes about 500,000 articles.
// The interrupt rows are correctness and FAIL. Everything else is info,
// including D67's search right after a cancelled one. Under DRR_PERF_STORE
// (a clone of an existing store, e.g. step 4's first import) nothing gates,
// and a shape the store cannot supply (no tag, fewer than two watch rules
// with hits, no live article, a largest feed under the expiry budget) is
// skipped or sized down and reported, never requested. Any breach stops the
// work and goes to the maintainer (D61 e).

// The limits (spec §8 and D61 b).
const (
	perfStateBudget   = 50 * time.Millisecond
	perfListBudget    = 30 * time.Millisecond
	perfArticleBudget = 10 * time.Millisecond
	perfSearchBudget  = 150 * time.Millisecond
	perfMarkCeiling   = 50 * time.Millisecond
	perfLaneCeiling   = 5 * time.Second
	perfUndoCeiling   = 5 * time.Second
	perfExpireCeiling = time.Second
	// The category writes (D136): one sort round's ApplySorts of
	// 100 verdicts, and one branch-deletion batch of ExpireBudget hits;
	// one release batch of ExpireBudget hits (D138).
	perfSortCeiling      = 250 * time.Millisecond
	perfCatDeleteCeiling = time.Second
	perfReleaseCeiling   = time.Second
)

// perfGate is how a row's p95 is judged.
type perfGate uint8

const (
	gateBudget  perfGate = iota // a spec §8 budget or a D61 ceiling: FAIL over the limit
	gateSearch                  // a search row: WARN over it (informational, D77 (4))
	gateCorrect                 // a correctness row: FAIL when its check failed
	gateInfo                    // reported only
)

// perfVerdict is a row's verdict: failed is true only for an enforced row
// over its limit (or a failed correctness check). enforce is false under
// DRR_PERF_STORE, where every row is information.
func perfVerdict(g perfGate, p95, limit time.Duration, checkFailed, enforce bool) (verdict string, failed bool) {
	over := limit > 0 && p95 > limit
	switch {
	case g == gateInfo:
		if over {
			return "info (over the limit)", false
		}
		return "info", false
	case g == gateCorrect && checkFailed && !enforce:
		return "info (check failed; DRR_PERF_STORE gates nothing)", false
	case g == gateCorrect && checkFailed:
		return "FAIL", true
	case g == gateCorrect:
		return "PASS", false
	case g == gateSearch && over:
		return "WARN (over budget; search rows are reported, not gated: D77 (4))", false
	case g == gateSearch:
		return "PASS (not gated)", false
	case !enforce && over:
		return "info (over the limit; DRR_PERF_STORE gates nothing)", false
	case !enforce:
		return "info (DRR_PERF_STORE gates nothing)", false
	case over:
		return "FAIL", true
	}
	return "PASS", false
}

// perfRow is one line of the report (and of dist/perf-last.json).
type perfRow struct {
	Group      string  `json:"group"`
	Dist       string  `json:"dist"`
	Shape      string  `json:"shape"`
	N          int     `json:"n"`
	P50MS      float64 `json:"p50_ms"`
	P95MS      float64 `json:"p95_ms"`
	MaxMS      float64 `json:"max_ms"`
	LimitMS    float64 `json:"limit_ms,omitzero"`
	Matches    int64   `json:"matches,omitzero"`
	USPerMatch float64 `json:"us_per_match,omitzero"`
	Verdict    string  `json:"verdict"`
	failed     bool
}

// pctile is the nearest-rank percentile: the ceil(p·n)-th smallest sample.
func pctile(ds []time.Duration, p float64) time.Duration {
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[max(int(math.Ceil(p*float64(len(s))))-1, 0)]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// newPerfRow summarises samples under a gate.
func newPerfRow(group, dist, shape string, ds []time.Duration, limit time.Duration, g perfGate, matches int64, checkFailed, enforce bool) perfRow {
	r := perfRow{Group: group, Dist: dist, Shape: shape, N: len(ds), LimitMS: ms(limit), Matches: matches}
	if len(ds) > 0 {
		r.P50MS, r.P95MS, r.MaxMS = ms(pctile(ds, 0.5)), ms(pctile(ds, 0.95)), ms(slices.Max(ds))
		if matches > 0 {
			r.USPerMatch = float64(pctile(ds, 0.5).Microseconds()) / float64(matches)
		}
		r.Verdict, r.failed = perfVerdict(g, pctile(ds, 0.95), limit, checkFailed, enforce)
	} else {
		r.Verdict, r.failed = perfVerdict(g, 0, limit, checkFailed, enforce)
	}
	return r
}

// perfSkipped is the row for a shape the store cannot supply. Only a
// DRR_PERF_STORE store can lack one, and it gates nothing.
func perfSkipped(group, dist, why string) perfRow {
	return perfRow{Group: group, Dist: dist, Shape: "skipped: " + why, Verdict: "info"}
}

func (r perfRow) String() string {
	limit, per := "-", "-"
	if r.LimitMS > 0 {
		limit = strconv.FormatFloat(r.LimitMS, 'f', -1, 64) + "ms"
	}
	if r.USPerMatch > 0 {
		per = fmt.Sprintf("%.2f", r.USPerMatch)
	}
	return fmt.Sprintf("%-8s %-8s %-48s n=%-4d p50 %8.2fms p95 %8.2fms max %8.2fms limit %-7s matches %-7d µs/match %-6s %s",
		r.Group, r.Dist, r.Shape, r.N, r.P50MS, r.P95MS, r.MaxMS, limit, r.Matches, per, r.Verdict)
}

// perfConfig is the run's environment: the shared cache root, the pinned
// CPUs (DRR_PERF_CPUS, else this process's affinity) and whether rows gate.
func perfConfig(t *testing.T) (root string, cpus []int, enforce bool) {
	t.Helper()
	if os.Getenv("DRR_PERF") != "1" {
		t.Skip("set DRR_PERF=1 (make perf)")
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
		cpus, err = perfdb.ParseCPUList(s)
	} else {
		cpus, err = perfdb.CurrentCPUs()
	}
	if err != nil {
		t.Fatal(err)
	}
	return root, cpus, os.Getenv("DRR_PERF_STORE") == ""
}

// TestPerfBuild builds whatever cache entry is missing, unpinned on every
// core: caught up first, then the backlog from it. The caller (make perf)
// holds the cache's flock.
func TestPerfBuild(t *testing.T) {
	root, _, enforce := perfConfig(t)
	if !enforce {
		t.Skip("DRR_PERF_STORE measures an existing store: nothing to build")
	}
	for _, d := range []perfdb.Dist{perfdb.CaughtUp, perfdb.Backlog} {
		start := time.Now()
		dir, err := perfdb.Cached(ctx, root, perfdb.Production(d))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("perf store %s: %s (%s)\n", d, dir, time.Since(start).Round(time.Second))
	}
}

// perfClient is the run's one keep-alive HTTP client. It sends
// Accept-Encoding: gzip itself, so the transport never inflates and the
// article group measures the passthrough.
type perfClient struct {
	base, inst string
	hc         *http.Client
}

// do sends one request and returns its status, body and round trip.
func (c *perfClient) do(ctx context.Context, method, path, body string, hdr map[string]string) (int, []byte, time.Duration, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+strings.ReplaceAll(path, "{i}", c.inst), rd)
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Accept-Encoding", "gzip")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	start := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, time.Since(start), err
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, b, time.Since(start), err
}

// sample runs one request per i in [0, n] — the first a warm-up, never
// timed — and returns the n round trips. Every answer must be want.
func (c *perfClient) sample(n, want int, req func(i int) (method, path, body string, hdr map[string]string)) ([]time.Duration, error) {
	out := make([]time.Duration, 0, n)
	for i := range n + 1 {
		m, p, b, h := req(i)
		code, body, d, err := c.do(ctx, m, p, b, h)
		if err == nil && code != want {
			err = fmt.Errorf("%s %s = %d, want %d: %.200s", m, p, code, want, body)
		}
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out = append(out, d)
		}
	}
	return out, nil
}

// getJSON is one untimed GET decoded into v.
func (c *perfClient) getJSON(path string, v any) error {
	code, body, _, err := c.do(ctx, "GET", path, "", nil)
	if err == nil && code != http.StatusOK {
		err = fmt.Errorf("GET %s = %d: %.200s", path, code, body)
	}
	if err == nil {
		err = jsonx.Unmarshal(body, v)
	}
	return err
}

// ftsStructure decodes FTS5's structure record (articles_fts_data id 10):
// a 4-byte cookie, the 4-byte V2 marker when present, then the level and
// segment counts as SQLite varints. It reads through a dedicated read-only
// connection, as perfdb does.
func ftsStructure(dir string) (levels, segments uint64, err error) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		return 0, 0, err
	}
	defer db.Close()
	var b []byte
	if err := db.QueryRowContext(ctx, `SELECT block FROM articles_fts_data WHERE id = 10`).Scan(&b); err != nil {
		return 0, 0, err
	}
	if len(b) < 4 {
		return 0, 0, fmt.Errorf("structure record of %d bytes", len(b))
	}
	b = b[4:]
	if len(b) >= 4 && bytes.Equal(b[:4], []byte{0xff, 0x00, 0x00, 0x01}) {
		b = b[4:]
	}
	levels, n := sqliteVarint(b)
	segments, m := sqliteVarint(b[n:])
	if n == 0 || m == 0 {
		return 0, 0, errors.New("structure record: truncated varint")
	}
	return levels, segments, nil
}

// sqliteVarint decodes SQLite's big-endian varint (7 bits a byte, the ninth
// byte whole); n is 0 when b ends first.
func sqliteVarint(b []byte) (v uint64, n int) {
	for i := 0; i < len(b) && i < 9; i++ {
		if i == 8 {
			return v<<8 | uint64(b[i]), 9
		}
		v = v<<7 | uint64(b[i]&0x7f)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

// perfReport is dist/perf-last.json.
type perfReport struct {
	Env         []string  `json:"env"`
	Calibration []float64 `json:"calibration_ms"`
	Rows        []perfRow `json:"rows"`
}

// perfDist is one measured store.
type perfDist struct {
	name, src      string
	search, writes bool
}

func TestPerf(t *testing.T) {
	root, cpus, enforce := perfConfig(t)
	loadBefore := loadAvg()
	times, err := perfdb.Calibrate(cpus)
	if err != nil {
		t.Fatal(err)
	}
	if err := perfdb.CheckSpread(cpus, times); err != nil {
		t.Fatal(err) // "environment unfit: …" — nothing is measured
	}
	rep := perfReport{}
	env := func(format string, a ...any) { rep.Env = append(rep.Env, fmt.Sprintf(format, a...)) }
	for i, c := range cpus {
		rep.Calibration = append(rep.Calibration, ms(times[i]))
		env("calibration cpu %d: %s", c, times[i].Round(time.Microsecond))
	}
	env("load average before the run: %s", loadBefore)
	median := pctile(times, 0.5)
	if prev, err := os.ReadFile(os.Getenv("DRR_PERF_REPORT")); err == nil {
		var p perfReport
		if jsonx.Unmarshal(prev, &p) == nil && len(p.Calibration) > 0 {
			env("calibration median %.3fms (previous run %.3fms; information only — a VM resize moves it)",
				ms(median), slices.Sorted(slices.Values(p.Calibration))[len(p.Calibration)/2])
		}
	}
	env("go %s, GOMAXPROCS %d, cpus %v; %s", runtime.Version(), runtime.GOMAXPROCS(0), cpus, cpuModel())
	env("cores of the pinned cpus (lscpu -e): %s", pinnedCores(cpus))
	env("search pages its matches newest first (D88); its rows WARN, never FAIL (D77 (4))")
	env("sequential searches are search's best case: modernc serializes FTS5 scans across connections (see the concurrent row)")
	var dists []perfDist
	if store := os.Getenv("DRR_PERF_STORE"); store != "" {
		dists = []perfDist{{name: "store", src: store, search: true, writes: true}}
	} else {
		for _, d := range []perfdb.Dist{perfdb.CaughtUp, perfdb.Backlog} {
			src, err := perfdb.Cached(ctx, root, perfdb.Production(d))
			if err != nil {
				t.Fatal(err)
			}
			key, _ := perfdb.Key(ctx, perfdb.Production(d))
			env("cache %s: %s", d, key)
			dists = append(dists, perfDist{name: d.String(), src: src, search: d == perfdb.CaughtUp, writes: d == perfdb.Backlog})
		}
	}
	for _, d := range dists {
		rows, err := perfMeasure(t, d, enforce, env)
		rep.Rows = append(rep.Rows, rows...)
		if err != nil {
			t.Errorf("%s: %v", d.name, err)
		}
	}
	env("load average after the run: %s", loadAvg())
	var out strings.Builder
	for _, e := range rep.Env {
		out.WriteString(e + "\n")
	}
	for _, r := range rep.Rows {
		out.WriteString(r.String() + "\n")
	}
	fmt.Print(out.String())
	if p := os.Getenv("DRR_PERF_REPORT"); p != "" {
		b, err := jsonx.MarshalIndent(rep, "", "  ")
		if err == nil {
			err = os.WriteFile(p, append(b, '\n'), 0o644)
		}
		if err != nil {
			t.Errorf("write %s: %v", p, err)
		}
	}
	for _, r := range rep.Rows {
		if r.failed {
			t.Errorf("%s %s %s: p95 %.2fms, limit %vms: %s — a breach goes to the maintainer (D61 e)", r.Group, r.Dist, r.Shape, r.P95MS, r.LimitMS, r.Verdict)
		}
	}
}

// perfMeasure clones d's store, serves it and runs its mixes (design §7.2).
func perfMeasure(t *testing.T, d perfDist, enforce bool, env func(string, ...any)) ([]perfRow, error) {
	dir := filepath.Join(t.TempDir(), d.name)
	if err := perfdb.Clone(ctx, d.src, dir); err != nil {
		return nil, err
	}
	testGlobals(t, Globals{Store: dir})
	st, err := openStore(ctx)
	if err != nil {
		return nil, err
	}
	sh, err := perfdb.DeriveShapes(ctx, st)
	if err != nil {
		return nil, err
	}
	if m := sh.Missing(); len(m) > 0 && enforce {
		return nil, fmt.Errorf("the perf store lacks shapes %v", m)
	}
	if sh.LastID < 0 {
		return nil, errors.New("the store has no articles to measure")
	}
	stats, err := perfdb.ReadStats(ctx, dir)
	if err != nil {
		return nil, err
	}
	levels, segs, err := ftsStructure(dir)
	if err != nil {
		return nil, err
	}
	env("%s: SQLite %s; %d articles, %d feeds, drr.db %d MB (bodies %d MB); FTS5 %d segments in %d levels (%d with entries)",
		d.name, stats.SQLiteVersion, stats.Articles, stats.Feeds, stats.DBBytes>>20, stats.BodyBytes>>20, segs, levels, stats.FTSSegments)
	srv := httptest.NewServer(newMux())
	defer srv.Close()
	c := &perfClient{base: srv.URL, hc: srv.Client()}
	var state stateWire
	if err := c.getJSON("/api/state", &state); err != nil {
		return nil, err
	}
	c.inst = state.Instance
	var rows []perfRow
	for _, m := range sh.Missing() { // empty unless DRR_PERF_STORE
		rows = append(rows, perfSkipped("shapes", d.name, "the store has no "+m))
	}
	more, err := perfReads(c, d.name, sh, enforce)
	rows = append(rows, more...)
	if err == nil && d.search {
		var more []perfRow
		more, err = perfSearches(t, c, d.name, dir, sh, enforce)
		rows = append(rows, more...)
	}
	if err == nil && d.writes {
		var more []perfRow
		more, err = perfWrites(c, st, dir, d.name, sh, enforce)
		rows = append(rows, more...)
	}
	return rows, err
}

type perfReq = func(i int) (method, path, body string, hdr map[string]string)

func getReq(path string) perfReq {
	return func(int) (string, string, string, map[string]string) { return "GET", path, "", nil }
}

// perfReads is the state, list and article groups.
func perfReads(c *perfClient, dist string, sh perfdb.Shapes, enforce bool) ([]perfRow, error) {
	var rows []perfRow
	add := func(group, shape string, n, want int, req perfReq, limit time.Duration) error {
		ds, err := c.sample(n, want, req)
		if err != nil {
			return fmt.Errorf("%s %s: %w", group, shape, err)
		}
		rows = append(rows, newPerfRow(group, dist, shape, ds, limit, gateBudget, 0, false, enforce))
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/api/state", nil)
	if err != nil {
		return rows, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return rows, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	etag := resp.Header.Get("ETag")
	if err := add("state", "full", 100, 200, getReq("/api/state"), perfStateBudget); err != nil {
		return rows, err
	}
	if err := add("state", "If-None-Match (304)", 100, 304, func(int) (string, string, string, map[string]string) {
		return "GET", "/api/state", "", map[string]string{"If-None-Match": etag}
	}, perfStateBudget); err != nil {
		return rows, err
	}
	// The lanes and the deep anchor the store has: under DRR_PERF_STORE a
	// missing tag or rule would be the token "t:" or "w:", a 400.
	lanes := []string{"all", fmt.Sprintf("f:%d", sh.LargestFeed)}
	for _, l := range []struct{ kind, name string }{{"t:", sh.BigTag}, {"w:", sh.SparseRule}, {"w:", sh.DenseRule}} {
		if l.name != "" {
			lanes = append(lanes, l.kind+l.name)
		}
	}
	lanes = append(lanes, "c:none")
	for _, id := range []int64{sh.SparseCategory, sh.DenseCategory} {
		if id >= 0 {
			lanes = append(lanes, "c:"+strconv.FormatInt(id, 10))
		}
	}
	ats, cursors := []string{"newest", "oldest", "first_unread"}, []string(nil)
	if sh.DeepID > 0 {
		ats, cursors = append(ats, strconv.FormatInt(sh.DeepID, 10)), []string{"before", "after"}
	}
	// Every list row has a sibling under the threshold 2, at the same budget
	// (D189). A tiered statement walks the tiered twin of the lane's
	// index (D203), which holds the lane's scored members alone, so
	// its cost is the scored members' walk and an unscored one is never read;
	// the perf stores score 88 % of their articles in perfdb.TierOf's mix,
	// half of those at or above 2, so the rows walk scored lanes. The saved
	// lane takes no tier (a 400), so its row has none.
	tiers := []struct{ query, shape string }{{"", ""}, {"&tier=2", " tier=2"}}
	for _, lane := range lanes {
		for _, at := range ats {
			for _, u := range []string{"0", "1"} {
				for _, tr := range tiers {
					path := "/api/list?lane=" + url.QueryEscape(lane) + "&at=" + at + "&unread=" + u + tr.query + "&i={i}"
					if err := add("list", lane+" at="+at+" unread="+u+tr.shape, 100, 200, getReq(path), perfListBudget); err != nil {
						return rows, err
					}
				}
			}
		}
	}
	for _, lane := range lanes {
		for _, cur := range cursors {
			for _, u := range []string{"0", "1"} {
				for _, tr := range tiers {
					path := "/api/list?lane=" + url.QueryEscape(lane) + "&" + cur + "=" + strconv.FormatInt(sh.DeepID, 10) + "&unread=" + u + tr.query + "&i={i}"
					if err := add("list", lane+" "+cur+"=deep unread="+u+tr.shape, 100, 200, getReq(path), perfListBudget); err != nil {
						return rows, err
					}
				}
			}
		}
	}
	if err := add("list", "saved", 100, 200, getReq("/api/list?lane=saved&i={i}"), perfListBudget); err != nil {
		return rows, err
	}
	// Articles: the largest feed's oldest live rows (every row is
	// production-sized; what sets these apart is their asset references) and
	// random live ids.
	var oldest listAtWire
	if err := c.getJSON(fmt.Sprintf("/api/list?lane=f:%d&at=oldest&limit=100&i={i}", sh.LargestFeed), &oldest); err != nil {
		return rows, err
	}
	rng := rand.New(rand.NewPCG(2026, 3)) //nolint:gosec // G404: a fixed seed picks the sample ids
	var random []int64
	for draw := 0; len(random) < 101 && draw < 3*101; draw++ { // capped: a store may have no live row
		var p listAtWire
		if err := c.getJSON(fmt.Sprintf("/api/list?lane=all&at=%d&limit=1&i={i}", rng.Int64N(sh.LastID+1)), &p); err != nil {
			return rows, err
		}
		if len(p.Cards) > 0 {
			random = append(random, p.Cards[0].ID)
		}
	}
	article := func(ids []int64, enc string) perfReq {
		return func(i int) (string, string, string, map[string]string) {
			return "GET", fmt.Sprintf("/api/article/%d?i={i}", ids[i%len(ids)]), "", map[string]string{"Accept-Encoding": enc}
		}
	}
	var realistic []int64
	for _, card := range slices.Backward(oldest.Cards) {
		realistic = append(realistic, card.ID)
	}
	if len(realistic) == 0 || len(random) == 0 {
		if enforce {
			return rows, errors.New("no article ids to sample")
		}
		return append(rows, perfSkipped("article", dist, "the store has no live article")), nil
	}
	if err := add("article", "gzip, the largest feed's oldest members", 100, 200, article(realistic, "gzip"), perfArticleBudget); err != nil {
		return rows, err
	}
	if err := add("article", "gzip, random ids", 100, 200, article(random, "gzip"), perfArticleBudget); err != nil {
		return rows, err
	}
	ds, err := c.sample(50, 200, article(random, "identity"))
	if err != nil {
		return rows, err
	}
	rows = append(rows, newPerfRow("article", dist, "identity, random ids (inflated)", ds, perfArticleBudget, gateInfo, 0, false, enforce))
	return rows, nil
}

// perfSearches is the search group (D88: a search is a page request, so every
// row is a paged URL): spec §8's four shapes at=newest (WARN, informational,
// D77 (4)), "con"* before=<DeepID> (info), the two newer_unread walks,
// "con"* at=oldest and at=<DeepID> (info), two more scopes at=newest (info),
// two concurrent searches (info), the interrupt (correctness; its deadline is
// a quarter of the slow shape's own p50, so it holds on any store) and D67's
// search right after a cancelled one (info).
func perfSearches(t *testing.T, c *perfClient, dist, dir string, sh perfdb.Shapes, enforce bool) ([]perfRow, error) {
	var rows []perfRow
	const newest = "at=newest"
	search := func(q, scope, cursor string) string {
		p := "/api/list?lane=search&q=" + url.QueryEscape(q) + "&unread=0&" + cursor + "&i={i}"
		if scope != "" {
			p += "&scope=" + url.QueryEscape(scope)
		}
		return p
	}
	type shape struct{ name, q, scope string }
	gated := []shape{{`"con"*`, "con", ""}, {`"des"*`, "des", ""}, {`"de" "la" "con"*`, "de la con", ""}}
	if sh.SmallTag != "" {
		gated = append(gated, shape{"t:" + sh.SmallTag + ` "con"*`, "con", "t:" + sh.SmallTag})
	}
	matches := map[string]int64{}
	for _, q := range []string{"con", "des", "de la con"} {
		m, _ := engine.BuildMatch(q)
		n, err := perfdb.MatchCount(ctx, dir, m)
		if err != nil {
			return rows, err
		}
		matches[q] = n
	}
	for _, s := range gated {
		ds, err := c.sample(40, 200, getReq(search(s.q, s.scope, newest)))
		if err != nil {
			return rows, err
		}
		rows = append(rows, newPerfRow("search", dist, s.name+" at=newest", ds, perfSearchBudget, gateSearch, matches[s.q], false, enforce))
	}
	if sh.DeepID > 0 {
		// A deep page (info): the keyset walk starts below the anchor, so
		// the reader's "load more" costs what this row says.
		deep := fmt.Sprintf("before=%d", sh.DeepID)
		ds, err := c.sample(40, 200, getReq(search("con", "", deep)))
		if err != nil {
			return rows, err
		}
		rows = append(rows, newPerfRow("search", dist, `"con"* `+deep, ds, perfSearchBudget, gateInfo, matches["con"], false, enforce))
	}
	// A search's newer_unread (info, D88): an at= or after= page counts the
	// unread matches above its newest card, reading one articles row per match
	// (read = 0 is the row's) until NewerUnreadCap are counted — on a caught-up
	// store, where few are unread, a long walk of the matches above the page.
	// No row above measures it: at=newest has nothing above, before= never
	// counts. at=oldest walks from the bottom of the match set, at=<DeepID>
	// from the deep anchor.
	walks := []string{"at=oldest"}
	if sh.DeepID > 0 {
		walks = append(walks, fmt.Sprintf("at=%d", sh.DeepID))
	}
	for _, cur := range walks {
		ds, err := c.sample(40, 200, getReq(search("con", "", cur)))
		if err != nil {
			return rows, err
		}
		rows = append(rows, newPerfRow("search", dist, `"con"* `+cur+" (newer_unread walk)", ds, perfSearchBudget, gateInfo, matches["con"], false, enforce))
	}
	scopes := []string{fmt.Sprintf("f:%d", sh.LargestFeed)}
	if sh.DenseRule != "" {
		scopes = append([]string{"w:" + sh.DenseRule}, scopes...)
	}
	if sh.DenseCategory >= 0 {
		scopes = append(scopes, "c:"+strconv.FormatInt(sh.DenseCategory, 10))
	}
	for _, scope := range scopes {
		ds, err := c.sample(40, 200, getReq(search("con", scope, newest)))
		if err != nil {
			return rows, err
		}
		rows = append(rows, newPerfRow("search", dist, scope+` "con"* at=newest`, ds, perfSearchBudget, gateInfo, matches["con"], false, enforce))
	}
	// Two concurrent "con"* (each request's own wall time).
	var (
		mu    sync.Mutex
		pairs []time.Duration
		perr  error
	)
	for range 20 {
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				code, body, d, err := c.do(ctx, "GET", search("con", "", newest), "", nil)
				mu.Lock()
				defer mu.Unlock()
				if err == nil && code != http.StatusOK {
					err = fmt.Errorf("concurrent search = %d: %.200s", code, body)
				}
				perr = errors.Join(perr, err)
				pairs = append(pairs, d)
			})
		}
		wg.Wait()
	}
	if perr != nil {
		return rows, perr
	}
	rows = append(rows, newPerfRow("search", dist, `two concurrent "con"* at=newest`, pairs, perfSearchBudget, gateInfo, matches["con"], false, enforce))
	// The interrupt (correctness): the slow shape — t:small "con"* at=newest,
	// which walks the global matches newest first until the page fills inside
	// the small tag (an unscoped page stops at its first full page in about a
	// millisecond, before any deadline could cut it) — runs under a deadline of
	// a quarter of its own p50 (the page's cost moved with D88 and differs per
	// store, so a fixed 20 ms could miss it): 503 within deadline + 25 ms, five
	// times, and the pool then serves a full page.
	slow := "" // a store without a small tag (DRR_PERF_STORE, which gates nothing) runs the unscoped shape
	slowName := `"con"*`
	if sh.SmallTag != "" {
		slow = "t:" + sh.SmallTag
		slowName = slow + ` "con"*`
	}
	p50s, err := c.sample(10, 200, getReq(search("con", slow, newest)))
	if err != nil {
		return rows, err
	}
	deadline := max(time.Millisecond, pctile(p50s, 0.5)/4)
	restoreDeadline := setSearchDeadlineForTest(deadline)
	var (
		interrupted []time.Duration
		ifail       []string
	)
	for i := range 5 {
		code, _, d, err := c.do(ctx, "GET", search("con", slow, newest), "", nil)
		interrupted = append(interrupted, d)
		if err != nil || code != http.StatusServiceUnavailable || d > deadline+25*time.Millisecond {
			ifail = append(ifail, fmt.Sprintf("run %d: %d after %s (%v), want 503 within %s + 25ms", i, code, d.Round(time.Millisecond), err, deadline.Round(time.Millisecond)))
		}
	}
	restoreDeadline()
	if code, _, _, err := c.do(ctx, "GET", search("con", slow, newest), "", nil); err != nil || code != http.StatusOK {
		ifail = append(ifail, fmt.Sprintf("the search after the interrupts = %d (%v), want 200", code, err))
	}
	for _, f := range ifail {
		t.Log("interrupt: " + f)
	}
	rows = append(rows, newPerfRow("search", dist, "interrupt: "+slowName+" at=newest past p50/4 → 503", interrupted, deadline+25*time.Millisecond, gateCorrect, 0, len(ifail) > 0, enforce))
	// D67 (info): a search started right after the client abandoned one —
	// the reader aborts a superseded search on every keystroke. The
	// abandoned request must leave no error in the log (D55).
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	var after []time.Duration
	for range 5 {
		actx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		_, _, _, _ = c.do(actx, "GET", search("con", "", newest), "", nil)
		cancel()
		code, body, d, err := c.do(ctx, "GET", search("con", "", newest), "", nil)
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("the search after a cancelled one = %d: %.200s", code, body)
		}
		if err != nil {
			slog.SetDefault(prev)
			return rows, err
		}
		after = append(after, d)
	}
	time.Sleep(100 * time.Millisecond) // the abandoned handlers' last log lines
	slog.SetDefault(prev)
	rows = append(rows, newPerfRow("search", dist, `D67: "con"* at=newest right after a cancelled one`, after, perfSearchBudget, gateInfo, matches["con"], false, enforce))
	gone := strings.Contains(logs.String(), "level=ERROR")
	if gone {
		t.Logf("abandoned searches logged errors:\n%s", logs.String())
	}
	rows = append(rows, newPerfRow("search", dist, "abandoned searches log no error (D55)", nil, 0, gateCorrect, 0, gone, enforce))
	return rows, nil
}

// perfWrites is the write group on the backlog clone (D61 b): one mark of 10
// random ids, alternating flags; the `all` lane mark up to last_id; its undo;
// the same lane mark under the threshold 2 (D189), then its undo,
// untimed; one expiry phase of the largest feed's oldest 5,000 rows. Under
// DRR_PERF_STORE the phase is sized to that feed — its oldest min(5,000,
// rows − 1) rows — and skipped below 2 rows.
func perfWrites(c *perfClient, st *engine.Store, dir, dist string, sh perfdb.Shapes, enforce bool) ([]perfRow, error) {
	var rows []perfRow
	rng := rand.New(rand.NewPCG(2026, 7)) //nolint:gosec // G404: a fixed seed picks the marked ids
	ds, err := c.sample(100, 200, func(i int) (string, string, string, map[string]string) {
		ids := make([]string, 10)
		for k := range ids {
			ids[k] = strconv.FormatInt(rng.Int64N(sh.LastID+1), 10)
		}
		return "POST", "/api/read?i={i}", fmt.Sprintf(`{"ids":[%s],"read":%v}`, strings.Join(ids, ","), i%2 == 0), nil
	})
	if err != nil {
		return rows, err
	}
	rows = append(rows, newPerfRow("mark", dist, "POST /api/read, 10 random ids", ds, perfMarkCeiling, gateBudget, 0, false, enforce))
	// laneMark marks the `all` lane up to last_id, the body's extra members
	// added, and undoes the mark, so the next write sees the same store; it
	// returns both rows.
	laneMark := func(extra, shape string) (mark, undoRow perfRow, err error) {
		code, body, d, err := c.do(ctx, "POST", "/api/read/lane?i={i}", fmt.Sprintf(`{"lane":"all","upto":%d%s}`, sh.LastID, extra), nil)
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("lane mark%s = %d: %.200s", shape, code, body)
		}
		if err != nil {
			return mark, undoRow, err
		}
		var lane markWire
		if err := jsonx.Unmarshal(body, &lane); err != nil {
			return mark, undoRow, err
		}
		mark = newPerfRow("mark", dist, fmt.Sprintf("lane mark all ≤ last_id (%d rows)%s", len(lane.Changed), shape), []time.Duration{d}, perfLaneCeiling, gateBudget, 0, false, enforce)
		undo, err := jsonx.Marshal(readReq{IDs: lane.Changed, Read: new(bool)})
		if err != nil {
			return mark, undoRow, err
		}
		code, body, d, err = c.do(ctx, "POST", "/api/read?i={i}", string(undo), nil)
		if err == nil && code != http.StatusOK {
			err = fmt.Errorf("lane-mark undo%s = %d: %.200s", shape, code, body)
		}
		undoRow = newPerfRow("mark", dist, fmt.Sprintf("lane-mark undo (%d ids, %d KB)", len(lane.Changed), len(undo)>>10), []time.Duration{d}, perfUndoCeiling, gateBudget, 0, false, enforce)
		return mark, undoRow, err
	}
	mark, undoRow, err := laneMark("", "")
	if err != nil {
		return rows, err
	}
	rows = append(rows, mark, undoRow)
	// The sibling under the threshold 2; its undo is untimed, since the lane
	// mark is the row (D189).
	if mark, _, err = laneMark(`,"tier":2`, " tier=2"); err != nil {
		return rows, err
	}
	rows = append(rows, mark)
	// The category writes: one sort round's ApplySorts of 100 verdicts (the
	// dense branch's), then one deletion batch of ExpireBudget hits of it,
	// then one release batch of ExpireBudget hits (D138).
	if sh.DenseCategory >= 0 {
		more, err := perfCategoryWrites(st, dir, dist, sh, enforce)
		rows = append(rows, more...)
		if err != nil {
			return rows, err
		}
	}
	// The expiry phase: the largest feed's exp set so its oldest 5,000 live
	// rows fall due, then one Write{Expire} at the engine's budget, timed.
	ro, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		return rows, err
	}
	var live, due, k int64
	err = ro.QueryRowContext(ctx, `SELECT count(*) FROM articles WHERE feed_id = ?`, sh.LargestFeed).Scan(&live)
	if k = min(int64(engine.ExpireBudget), live-1); err == nil && k >= 1 { // the row at offset k sets the cutoff
		err = ro.QueryRowContext(ctx, `SELECT fetched_at FROM articles WHERE feed_id = ? ORDER BY id LIMIT 1 OFFSET ?`,
			sh.LargestFeed, k).Scan(&due)
	}
	_ = ro.Close()
	switch {
	case err != nil:
		return rows, fmt.Errorf("expiry: the largest feed's cutoff row: %w", err)
	case enforce && k < engine.ExpireBudget:
		return rows, fmt.Errorf("expiry: the perf store's largest feed has %d rows, want more than %d", live, engine.ExpireBudget)
	case k < 1:
		return append(rows, perfSkipped("expiry", dist, fmt.Sprintf("the largest feed has %d rows (fewer than 2)", live))), nil
	}
	one := 1
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		return tx.UpdateFeed(ctx, sh.LargestFeed, engine.FeedPatch{ExpireDays: &one})
	}); err != nil {
		return rows, err
	}
	// As the fetch cycle's end runs it: its write transaction (gated), then
	// the sweep after its COMMIT (info). No body is read: keys are released
	// from article_assets (D74, the storage-collapse spec §2.2).
	var n int
	start := time.Now()
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		n, err = tx.Expire(ctx, due+86400, engine.ExpireBudget)
		return err
	}); err != nil {
		return rows, err
	}
	phase := time.Since(start)
	start = time.Now()
	swept, err := st.SweepAssets(ctx)
	if err != nil {
		return rows, err
	}
	rows = append(rows,
		newPerfRow("expiry", dist, fmt.Sprintf("one phase (%d rows)", n), []time.Duration{phase}, perfExpireCeiling, gateBudget, 0, false, enforce),
		newPerfRow("expiry", dist, fmt.Sprintf("its asset sweep (%d files)", swept), []time.Duration{time.Since(start)}, 0, gateInfo, 0, false, enforce))
	return rows, nil
}

// perfVerdictTier is the i-th verdict's tier in the sort round's mix
// (D189): of every ten, two must, three read, three maybe, two skip.
func perfVerdictTier(i int) int {
	switch k := i % 10; {
	case k < 2:
		return engine.TierMust
	case k < 5:
		return engine.TierRead
	case k < 8:
		return engine.TierMaybe
	}
	return engine.TierSkip
}

// perfCategoryWrites is the category half of the write group (D136):
// ApplySorts of 100 verdicts moving live articles from the deep anchor on to
// the sparse branch, each with a tier in a realistic mix (perfVerdictTier:
// 20 % must, 30 % read, 30 % maybe, 20 % skip), so the round writes tiers and
// moves their buckets as a scored round does (D189), one
// DeleteCategoryBatch of engine.ExpireBudget hits of
// the dense one, and one ReleaseUnclaimedBatch of engine.ExpireBudget hits
// (D138). The perf stores claim no source, so every sorted article is
// claimed nowhere: the release's heaviest batch, its whole window unclaimed,
// each article in it holding hits and a sorts row, the budget binding. It
// runs on the backlog clone, after the lane marks.
func perfCategoryWrites(st *engine.Store, dir, dist string, sh perfdb.Shapes, enforce bool) ([]perfRow, error) {
	var rows []perfRow
	ro, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		return rows, err
	}
	var vs []engine.SortVerdict
	dbRows, err := ro.QueryContext(ctx, `SELECT id FROM articles WHERE id >= ? ORDER BY id LIMIT 100`, sh.DeepID)
	for err == nil && dbRows.Next() {
		var v engine.SortVerdict
		if err = dbRows.Scan(&v.ID); err == nil {
			v.Categories = []int64{sh.SparseCategory}
			v.Tier = new(perfVerdictTier(len(vs)))
			vs = append(vs, v)
		}
	}
	if dbRows != nil {
		if err == nil {
			err = dbRows.Err()
		}
		_ = dbRows.Close()
	}
	_ = ro.Close()
	if err != nil {
		return rows, fmt.Errorf("category writes: the verdict ids: %w", err)
	}
	var tv int64
	var applied int
	start := time.Now()
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		var err error
		if tv, err = tx.CategoryTreeVersion(ctx); err != nil {
			return err
		}
		var stale bool
		if applied, stale, err = tx.ApplySorts(ctx, tv, vs); err == nil && stale {
			err = errors.New("the tree version moved")
		}
		return err
	}); err != nil {
		return rows, fmt.Errorf("category writes: ApplySorts: %w", err)
	}
	rows = append(rows, newPerfRow("mark", dist, fmt.Sprintf("sort round: ApplySorts of %d verdicts", applied), []time.Duration{time.Since(start)}, perfSortCeiling, gateBudget, 0, false, enforce))
	var batch engine.CategoryBatch
	start = time.Now()
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		batch, err = tx.DeleteCategoryBatch(ctx, sh.DenseCategory, engine.ExpireBudget)
		return err
	}); err != nil {
		return rows, fmt.Errorf("category writes: DeleteCategoryBatch: %w", err)
	}
	rows = append(rows, newPerfRow("mark", dist, fmt.Sprintf("branch deletion: one batch (%d hits)", batch.Hits), []time.Duration{time.Since(start)}, perfCatDeleteCeiling, gateBudget, 0, false, enforce))
	var released int
	start = time.Now()
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		released, _, err = tx.ReleaseUnclaimedBatch(ctx, engine.ExpireBudget)
		return err
	}); err != nil {
		return rows, fmt.Errorf("category writes: ReleaseUnclaimedBatch: %w", err)
	}
	return append(rows, newPerfRow("mark", dist, fmt.Sprintf("release: one batch (%d hits)", released), []time.Duration{time.Since(start)}, perfReleaseCeiling, gateBudget, 0, false, enforce)), nil
}

// loadAvg is /proc/loadavg's 1, 5 and 15-minute load averages ("unknown"
// elsewhere): the report records them before and after the run (design
// §7.5), since a busy box — one whose cores also serve production — moves
// every row.
func loadAvg() string {
	b, err := os.ReadFile("/proc/loadavg")
	if f := strings.Fields(string(b)); err == nil && len(f) >= 3 {
		return strings.Join(f[:3], " ")
	}
	return "unknown"
}

// cpuModel is /proc/cpuinfo's first model name ("unknown" elsewhere).
func cpuModel() string {
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "cpu model unknown"
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return "cpu model unknown"
}

// pinnedCores is `lscpu -e=CPU,CORE` for the pinned cpus: two cpus on one
// core share it, which the report should show.
func pinnedCores(cpus []int) string {
	out, err := exec.CommandContext(ctx, "lscpu", "-e=CPU,CORE").Output()
	if err != nil {
		return "lscpu unavailable"
	}
	var parts []string
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if cpu, err := strconv.Atoi(f[0]); err == nil && slices.Contains(cpus, cpu) {
			parts = append(parts, "cpu "+f[0]+" core "+f[1])
		}
	}
	return strings.Join(parts, ", ")
}

// The verdicts (D61, D77 (4)): a budget or a ceiling FAILs over its
// limit; a search row WARNs and never FAILs; a
// correctness row FAILs on its check; info never FAILs; DRR_PERF_STORE gates
// nothing.
func TestPerfVerdicts(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		g                    perfGate
		p95, limit           time.Duration
		checkFailed, enforce bool
		verdict              string
		failed               bool
	}{
		{gateBudget, 30 * ms, 30 * ms, false, true, "PASS", false},
		{gateBudget, 31 * ms, 30 * ms, false, true, "FAIL", true},
		{gateBudget, 31 * ms, 30 * ms, false, false, "info (over the limit; DRR_PERF_STORE gates nothing)", false},
		{gateSearch, 151 * ms, 150 * ms, false, true, "WARN (over budget; search rows are reported, not gated: D77 (4))", false},
		{gateSearch, 149 * ms, 150 * ms, false, true, "PASS (not gated)", false},
		{gateCorrect, 60 * ms, 50 * ms, true, true, "FAIL", true},
		{gateCorrect, 60 * ms, 50 * ms, false, true, "PASS", false},
		{gateCorrect, 0, 0, true, false, "info (check failed; DRR_PERF_STORE gates nothing)", false},
		{gateInfo, 9 * time.Second, 150 * ms, false, true, "info (over the limit)", false},
		{gateInfo, ms, 0, false, true, "info", false},
	} {
		v, f := perfVerdict(c.g, c.p95, c.limit, c.checkFailed, c.enforce)
		if v != c.verdict || f != c.failed {
			t.Errorf("perfVerdict(%d, %s, %s, %v, %v) = %q, %v; want %q, %v", c.g, c.p95, c.limit, c.checkFailed, c.enforce, v, f, c.verdict, c.failed)
		}
	}
	if got := pctile([]time.Duration{5, 1, 4, 2, 3}, 0.95); got != 5 {
		t.Errorf("p95 of 5 samples = %d, want the largest (nearest rank)", got)
	}
	ds := make([]time.Duration, 100)
	for i := range ds {
		ds[i] = time.Duration(100 - i)
	}
	if got := pctile(ds, 0.95); got != 95 {
		t.Errorf("p95 of 1..100 = %d, want 95", got)
	}
}

// Under DRR_PERF_STORE (a real store: step 4's first import) the harness
// measures what the store has and gates nothing. A store with no tag and no
// watch rule, whose largest feed is far under the expiry budget, skips those
// shapes instead of asking for the lane "t:" or "w:" (a 400) and sizes the
// expiry phase to the feed; a store with no live article left ends, and
// skips the article group.
func TestPerfMeasureOnAPartialStore(t *testing.T) {
	for _, c := range []struct {
		name  string
		empty bool // the feed deleted: last_id stays, no row is live
		want  []string
	}{
		{"one untagged feed, 30 articles, no rules", false, []string{
			"skipped: the store has no big tag", "skipped: the store has no dense rule",
			"skipped: the store has no small tag", "skipped: the store has no sparse rule", "one phase (29 rows)",
			`"con"* at=oldest (newer_unread walk)`, // D88: a search's newer_unread is measured
		}},
		{"no live article", true, []string{
			"skipped: the store has no live article", "skipped: the largest feed has 0 rows (fewer than 2)",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, dir := setupTestDB(t)
			f := &Feed{Title: "Solo", URL: "http://x/solo"}
			seedFeed(t, db, f)
			for i := range int64(30) {
				putArticlesAt(t, 1_700_000_000+i*3600, &Item{Feed: f, Title: fmt.Sprintf("con %d", i), Content: "c"})
			}
			if c.empty {
				st, err := openStore(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Write(ctx, func(tx *engine.Tx) error { _, err := tx.DeleteFeedBatch(ctx, f.id, engine.ExpireBudget); return err }); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := perfMeasure(t, perfDist{name: "store", src: dir, search: true, writes: true}, false, func(string, ...any) {})
			if err != nil {
				t.Fatalf("perfMeasure: %v", err)
			}
			shapes := map[string]bool{}
			for _, r := range rows {
				shapes[r.Shape] = true
				if r.failed || strings.HasPrefix(r.Verdict, "FAIL") {
					t.Errorf("DRR_PERF_STORE gated a row: %s", r)
				}
			}
			for _, w := range c.want {
				if !shapes[w] {
					t.Errorf("no row %q among %d rows", w, len(rows))
				}
			}
		})
	}
}

// D78: the perf stores' build ends with FTS5 merge rounds of the cycle end's
// own size, so its index is the one a cycle end leaves. A change to either
// constant changes the stores and needs a perfdb.GeneratorVersion bump.
func TestPerfStoreMergesInTheCycleEndsRounds(t *testing.T) {
	if perfdb.MergePages != ftsMergePages {
		t.Errorf("perfdb.MergePages = %d, the cycle end's ftsMergePages = %d", perfdb.MergePages, ftsMergePages)
	}
}

// The report's FTS5 shape comes from the structure record; on a store whose
// articles arrived in three commits it names at least one level and as many
// segments as the index has segment ids.
func TestFTSStructure(t *testing.T) {
	dir := t.TempDir()
	st, err := engine.Open(ctx, dir, engine.Options{Mode: engine.Migrate})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		_, err := tx.InsertFeed(ctx, engine.NewFeed{URL: "https://x.example/f"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i := range int64(3) {
		p, err := engine.Prepare(engine.ArticleData{FeedID: 0, FetchedAt: 100 + i, Title: fmt.Sprintf("title number %d", i), Content: "x"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *engine.Tx) error { _, err := tx.Append(ctx, 100+i, []*engine.Prepared{p}, nil); return err }); err != nil {
			t.Fatal(err)
		}
	}
	levels, segs, err := ftsStructure(dir)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := perfdb.ReadStats(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if levels < 1 || segs < 1 || int64(segs) != stats.FTSSegments {
		t.Errorf("structure: %d levels, %d segments; the index has %d segment ids", levels, segs, stats.FTSSegments)
	}
	for _, c := range []struct {
		b []byte
		v uint64
		n int
	}{
		{[]byte{0x05}, 5, 1},
		{[]byte{0x81, 0x00}, 128, 2},
		{[]byte{0x81}, 0, 0},
		{nil, 0, 0},
	} {
		if v, n := sqliteVarint(c.b); v != c.v || n != c.n {
			t.Errorf("sqliteVarint(%x) = %d, %d; want %d, %d", c.b, v, n, c.v, c.n)
		}
	}
}
