package perfdb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"drr/engine"
)

var ctx = context.Background()

// small is the unit tests' store: the production shape at 3,000 rows (raw
// modernc inserts run ~27× slower under -race, design §7.1).
var small = Spec{Articles: 3000, Feeds: 600, Dist: CaughtUp, Seed: 2026}

func open(t *testing.T, dir string) *engine.Store {
	t.Helper()
	st, err := engine.Open(ctx, dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func requireClean(t *testing.T, st *engine.Store) {
	t.Helper()
	r, err := st.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Warnings) > 0 {
		var b strings.Builder
		_, _ = r.WriteTo(&b)
		t.Fatalf("store check is not clean:\n%s", b.String())
	}
}

// Placement hits every gated rate exactly over 1M ids (±0.2 % relative,
// design §7.1), and every la title also has de.
func TestPlacementRates(t *testing.T) {
	const n = 1_000_000
	var de, la, con, des, deLaCon, dense, sparse, conWhole int
	for id := range int64(n) {
		p := Placement(id, small.Seed)
		if p.La && !p.De {
			t.Fatalf("id %d: la without de", id)
		}
		for _, c := range []struct {
			on  bool
			cnt *int
		}{{p.De, &de}, {p.La, &la}, {p.Con, &con}, {p.Des, &des}, {p.De && p.La && p.Con, &deLaCon},
			{p.Dense, &dense}, {p.Sparse, &sparse}, {p.Con && p.ConWhole, &conWhole}} {
			if c.on {
				*c.cnt++
			}
		}
	}
	for name, c := range map[string]struct {
		got  int
		want float64
	}{
		"de": {de, rateDe}, "la": {la, rateLa}, "con": {con, rateCon}, "des": {des, rateDes},
		"de∧la∧con": {deLaCon, rateDeLaCon}, "dense": {dense, rateDense}, "sparse": {sparse, rateSparse},
		"whole con": {conWhole, rateCon * rateWhole},
	} {
		if rel := (float64(c.got)/n - c.want) / c.want; rel > 0.002 || rel < -0.002 {
			t.Errorf("%s: %d of %d = %.5f, want %.5f (±0.2 %% relative)", name, c.got, n, float64(c.got)/n, c.want)
		}
	}
}

// D203: TierOf's mix over 1M ids (±1 % relative): rateUnscored
// unscored, and of the scored two in ten must, three read, three maybe, two
// skip (the harness's sort-round mix).
func TestTierRates(t *testing.T) {
	const n = 1_000_000
	var got engine.Buckets
	for id := range int64(n) {
		got[engine.TierBucket(TierOf(id, small.Seed))]++
	}
	scored := 1 - rateUnscored
	// The buckets: unscored, then skip, maybe, read, must.
	for bucket, rate := range []float64{rateUnscored, scored * 0.2, scored * 0.3, scored * 0.3, scored * 0.2} {
		if rel := (float64(got[bucket])/n - rate) / rate; rel > 0.01 || rel < -0.01 {
			t.Errorf("bucket %d: %d of %d = %.5f, want %.5f (±1 %% relative)", bucket, got[bucket], n, float64(got[bucket])/n, rate)
		}
	}
}

func TestVocabularyAvoidsTheGatedTokens(t *testing.T) {
	v := newVocab(small.Seed)
	if len(v.words) != vocabSize {
		t.Fatalf("%d words, want %d", len(v.words), vocabSize)
	}
	for _, w := range v.words {
		if gated(w) || strings.Contains(w, "z") || engine.Fold(w) != w {
			t.Fatalf("filler word %q collides with a gated token or a marker, or is not folded", w)
		}
	}
	title := v.Title(42, small.Seed, true)
	if n := len(strings.Fields(title)); n < 6 || n > 26 {
		t.Errorf("title %q has %d words", title, n)
	}
}

// The 3,000-row build is a valid store by construction (a clean check), has
// every shape, and lands the layout's counts and the rules' shares.
func TestBuildSmallStore(t *testing.T) {
	dir := t.TempDir()
	if err := Build(ctx, dir, small); err != nil {
		t.Fatal(err)
	}
	st := open(t, dir)
	requireClean(t, st)
	sh, err := DeriveShapes(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if m := sh.Missing(); len(m) > 0 {
		t.Errorf("shapes missing: %v (%+v)", m, sh)
	}
	if sh.LargestFeed != 0 || sh.BigTag != "big" || sh.SmallTag != "small" || sh.DenseRule != "dense" || sh.SparseRule != "sparse" {
		t.Errorf("shapes = %+v", sh)
	}
	var state engine.State
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) { state, err = tx.State(ctx); return err }); err != nil {
		t.Fatal(err)
	}
	l := small.layout()
	total, unread := 0, 0
	for _, f := range state.Feeds {
		total += f.Total
		unread += f.Unread
	}
	if total != small.Articles || len(state.Feeds) != small.Feeds {
		t.Errorf("%d live rows over %d feeds, want %d over %d", total, len(state.Feeds), small.Articles, small.Feeds)
	}
	if unread != l.tail+1 {
		t.Errorf("caught up: %d unread, want the %d-row tail plus the one old unread article", unread, l.tail)
	}
	if len(state.Saved) != l.saves {
		t.Errorf("%d saved, want %d", len(state.Saved), l.saves)
	}
	if state.LastID != int64(l.bulk+l.tail-1) {
		t.Errorf("last_id %d, want %d", state.LastID, l.bulk+l.tail-1)
	}
	// The rules' shares (spec §8): dense on at least 30 % of the live rows;
	// sparse on about 1 % of the read prefix (the bulk's live rows) and on no
	// unread row but, at most, the one old unread article.
	prefix := l.bulk - l.expired
	for _, r := range state.Watch {
		switch share := float64(r.Total) / float64(small.Articles); r.Name {
		case "dense":
			if share < 0.30 || share > 0.31 {
				t.Errorf("dense: %d of %d live rows (%.4f), want 0.30–0.31", r.Total, small.Articles, share)
			}
		case "sparse":
			if p := float64(r.Total) / float64(prefix); p < 0.009 || p > 0.011 || r.Unread > 1 {
				t.Errorf("sparse: %d of the %d-row read prefix (%.4f), %d unread; want about 0.01, at most 1 unread", r.Total, prefix, p, r.Unread)
			}
		}
	}
	stats, err := ReadStats(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Articles != int64(small.Articles) || stats.FTSSegments < 2 || stats.BodyBytes == 0 || stats.DBBytes == 0 {
		t.Errorf("stats = %+v", stats)
	}
	if n, err := MatchCount(ctx, dir, `"con"*`); err != nil || n < int64(small.Articles/10) {
		t.Errorf(`"con"* matches %d (%v), want about 19 %% of %d`, n, err, small.Articles)
	}
}

// The category build step (D136): two top-level branches, dense
// holding the dense-marker articles and sparse the sparse-marker ones (the
// watch rules' own matches), every other article under No category, the
// counters equal to a recount, and Shapes naming both ids.
func TestBuildSmallStoreCategories(t *testing.T) {
	dir := t.TempDir()
	if err := Build(ctx, dir, small); err != nil {
		t.Fatal(err)
	}
	st := open(t, dir)
	requireClean(t, st)
	sh, err := DeriveShapes(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	var state engine.State
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) { state, err = tx.State(ctx); return err }); err != nil {
		t.Fatal(err)
	}
	byName := map[string]engine.Category{}
	for _, c := range state.Categories {
		if c.Parent != engine.TopLevel {
			t.Errorf("category %q is not top level", c.Name)
		}
		byName[c.Name] = c
	}
	if len(byName) != 2 || byName["dense"].Total == 0 || byName["sparse"].Total == 0 {
		t.Fatalf("categories = %+v, want dense and sparse with articles", state.Categories)
	}
	if sh.DenseCategory != byName["dense"].ID || sh.SparseCategory != byName["sparse"].ID {
		t.Errorf("shapes name categories %d and %d, want %d and %d", sh.DenseCategory, sh.SparseCategory, byName["dense"].ID, byName["sparse"].ID)
	}
	for _, r := range state.Watch {
		if c := byName[r.Name]; c.Total != int64(r.Total) {
			t.Errorf("category %s holds %d, its rule matches %d", r.Name, c.Total, r.Total)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	counts := map[int64]int64{}
	rows, err := db.QueryContext(ctx, `SELECT category, count(*) FROM category_hits GROUP BY category`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var c, n int64
		if err := rows.Scan(&c, &n); err != nil {
			t.Fatal(err)
		}
		counts[c] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	for _, c := range state.Categories {
		if counts[c.ID] != c.Total {
			t.Errorf("category %s: counter %d, recount %d", c.Name, c.Total, counts[c.ID])
		}
	}
	var live int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM articles`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	var orphans int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM articles a WHERE NOT EXISTS (SELECT 1 FROM category_hits h WHERE h.article_id = a.id)`).Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 || state.Uncategorized.Total != counts[engine.NoCategory] || counts[engine.NoCategory] == 0 {
		t.Errorf("%d articles hold no hit; No category counter %d, recount %d", orphans, state.Uncategorized.Total, counts[engine.NoCategory])
	}
	if counts[engine.NoCategory]+counts[sh.DenseCategory]+counts[sh.SparseCategory] < live {
		t.Errorf("hits %v do not cover %d articles", counts, live)
	}
}

// D203: the build scores every live article with TierOf's tier
// through the categories' ApplySorts, so its hits mirror it and its buckets
// carry it (a clean check); and each branch and rule the gate pages holds
// scored articles on both sides of the threshold 2, so a tiered page walks
// scored members, beside unscored ones its twins leave out.
func TestBuildSmallStoreTiers(t *testing.T) {
	dir := t.TempDir()
	if err := Build(ctx, dir, small); err != nil {
		t.Fatal(err)
	}
	st := open(t, dir)
	requireClean(t, st)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT id, tier FROM articles ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var live, unscored int
	for rows.Next() {
		var id int64
		var tier *int
		if err := rows.Scan(&id, &tier); err != nil {
			t.Fatal(err)
		}
		live++
		if want := TierOf(id, small.Seed); engine.TierBucket(tier) != engine.TierBucket(want) {
			t.Fatalf("article %d: tier bucket %d, want %d", id, engine.TierBucket(tier), engine.TierBucket(want))
		}
		if tier == nil {
			unscored++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	if live != small.Articles || unscored == 0 || unscored == live {
		t.Errorf("%d live articles, %d unscored", live, unscored)
	}
	for _, q := range []string{
		`SELECT 'category ' || category, sum(tier >= 2), sum(tier < 2) FROM category_hits GROUP BY category`,
		`SELECT 'rule ' || rule, sum(tier >= 2), sum(tier < 2) FROM watch_hits GROUP BY rule`,
	} {
		lanes, err := db.QueryContext(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for lanes.Next() {
			var name string
			var above, below int
			if err := lanes.Scan(&name, &above, &below); err != nil {
				t.Fatal(err)
			}
			n++
			if above == 0 || below == 0 {
				t.Errorf("%s: %d scored at or above 2, %d below, want both", name, above, below)
			}
		}
		if err := lanes.Err(); err != nil {
			t.Fatal(err)
		}
		_ = lanes.Close()
		if n < 2 {
			t.Errorf("%s: %d lanes", q, n)
		}
	}
}

// The size draw follows production's length(body) over 1M ids: its median,
// p95 and share over 4,000 B, a mean of about 2.9 KB and a maximum of a few
// hundred KB, never past production's 279,047 B.
func TestBodyTargetsFollowProduction(t *testing.T) {
	const n = 1_000_000
	sizes := make([]int, n)
	total := 0
	for id := range int64(n) {
		sizes[id] = bodyTarget(id, small.Seed)
		total += sizes[id]
	}
	slices.Sort(sizes)
	over := n - sort.SearchInts(sizes, 4001)
	mean, share := float64(total)/n, float64(over)/n
	median, p95, top := sizes[n/2], sizes[n*95/100], sizes[n-1]
	t.Logf("targets: median %d B, p95 %d B, %.2f %% over 4,000 B, mean %.0f B, max %d B", median, p95, 100*share, mean, top)
	if median < 2240 || median > 2330 || p95 < 7070 || p95 > 7370 || share < 0.225 || share > 0.245 ||
		mean < 2800 || mean > 3050 || top < 200_000 || top > 279_047 || sizes[0] < 112 {
		t.Errorf("the draw strays from production (median 2,282 B, p95 7,217 B, 23.5 %% over 4,000 B, mean 2,915 B, max 279,047 B)")
	}
}

// The same spec builds the same bodies whatever the pool size: the model is
// calibrated deterministically and each body is a function of (spec, id): the
// calibration samples ids k*n/16, n being the spec's bulk count.
func TestBodiesAreDeterministic(t *testing.T) {
	spec := Spec{Articles: 800, Feeds: 30, Dist: CaughtUp, Seed: 7}
	sum := func(procs int) string {
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(procs))
		dir := t.TempDir()
		if err := Build(ctx, dir, spec); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var h string
		if err := db.QueryRowContext(ctx, `SELECT count(*) || ':' || sum(length(body)) || ':' || group_concat(hex(substr(body, -8)), '') FROM (SELECT body FROM bodies ORDER BY id)`).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	if a, b := sum(1), sum(max(4, runtime.GOMAXPROCS(0))); a != b {
		t.Errorf("two builds of one spec differ: %.80s… vs %.80s…", a, b)
	}
}

// storedBodySizes is every live article's length(body), the stored gzip
// member, in ascending order.
func storedBodySizes(t *testing.T, dir string) []int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT length(body) FROM bodies ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The perf bodies have the production store's row density (D76): over a
// 20,000-article build, the stored length(body) has production's median
// (2,282 B), p95 (7,217 B) and share over 4,000 B (23.5 %), each within its
// band. The tiny `<p>x</p>` body generator 3 gave 96.5 % of the rows fails
// all three.
func TestPerfBodiesMatchProductionShape(t *testing.T) {
	spec := Spec{Articles: 20_000, Feeds: 600, Dist: CaughtUp, Seed: 2026}
	dir := t.TempDir()
	if err := Build(ctx, dir, spec); err != nil {
		t.Fatal(err)
	}
	sizes := storedBodySizes(t, dir)
	if len(sizes) != spec.Articles {
		t.Fatalf("%d bodies, want %d", len(sizes), spec.Articles)
	}
	over := 0
	for _, n := range sizes {
		if n > 4000 {
			over++
		}
	}
	median, p95 := sizes[len(sizes)/2], sizes[len(sizes)*95/100]
	share := float64(over) / float64(len(sizes))
	t.Logf("length(body): median %d B, p95 %d B, %.1f %% over 4,000 B, max %d B", median, p95, 100*share, sizes[len(sizes)-1])
	if median < 2000 || median > 2600 {
		t.Errorf("median %d B, want 2,000–2,600", median)
	}
	if p95 < 6000 || p95 > 8500 {
		t.Errorf("p95 %d B, want 6,000–8,500", p95)
	}
	if share < 0.18 || share > 0.28 {
		t.Errorf("%.1f %% over 4,000 B, want 18–28 %%", 100*share)
	}
}

// Cached builds an entry once, derives the backlog from a Clone of the
// caught-up entry (about 20 % unread, still clean) and reuses both; it
// removes a killed build's .tmp-* dir and leaves none of its own.
func TestCachedBacklogFromAClone(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".tmp-killed", "store"), 0o750); err != nil {
		t.Fatal(err)
	}
	back := small
	back.Dist = Backlog
	dir, err := Cached(ctx, root, back)
	if err != nil {
		t.Fatal(err)
	}
	up, _ := Key(ctx, small)
	key, _ := Key(ctx, back)
	if filepath.Base(dir) != key || key == up {
		t.Errorf("backlog entry %s, keys %s / %s", dir, key, up)
	}
	if _, err := os.Stat(filepath.Join(root, up, "drr.db")); err != nil {
		t.Errorf("the caught-up entry was not cached: %v", err)
	}
	st := open(t, dir)
	requireClean(t, st)
	stats, err := ReadStats(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if f := float64(stats.Unread) / float64(stats.Articles); f < 0.17 || f > 0.23 {
		t.Errorf("backlog: %d of %d unread (%.3f), want about 0.2", stats.Unread, stats.Articles, f)
	}
	fi, _ := os.Stat(filepath.Join(dir, "drr.db"))
	again, err := Cached(ctx, root, back)
	if fi2, _ := os.Stat(filepath.Join(again, "drr.db")); err != nil || again != dir || !fi2.ModTime().Equal(fi.ModTime()) {
		t.Errorf("a second Cached rebuilt or moved the entry: %s, %v", again, err)
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("a temp dir survived (a stale one, or this build's): %s", e.Name())
		}
	}
}

// A hit stamps its entry, and a build drops the entries unused for CacheTTL
// (D117): by last use, never "everything but the current key", so two
// worktrees on different schemas do not evict each other.
func TestCachedEvictsByLastUse(t *testing.T) {
	root := t.TempDir()
	dir, err := Cached(ctx, root, small)
	if err != nil {
		t.Fatal(err)
	}
	age := func(p string, d time.Duration) {
		t.Helper()
		at := time.Now().Add(-d)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(p, "x"), 0o750); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale, recent := mk("s3-g1-old-caughtup-1"), mk("s3-g1-new-caughtup-1")
	age(stale, CacheTTL+time.Hour)
	age(recent, CacheTTL-time.Hour)
	if err := os.WriteFile(filepath.Join(root, ".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	age(filepath.Join(root, ".lock"), 2*CacheTTL)

	// A hit stamps the entry and evicts nothing.
	age(dir, CacheTTL-time.Hour)
	if _, err := Cached(ctx, root, small); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); time.Since(fi.ModTime()) > time.Minute {
		t.Errorf("a hit did not stamp the entry: mtime %v", fi.ModTime())
	}
	if _, err := os.Stat(stale); err != nil {
		t.Errorf("a hit evicted: %v", err)
	}

	// A build evicts what is older than CacheTTL, keeps the rest and the lock.
	other := small
	other.Articles++
	built, err := Cached(ctx, root, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale entry survived a build: %v", err)
	}
	for _, p := range []string{recent, dir, built, filepath.Join(root, ".lock")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("a live entry was dropped: %v", err)
		}
	}
}

// The key names the schema, the generator, the distribution and the size,
// and is stable.
func TestKey(t *testing.T) {
	a, err := Key(ctx, small)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Key(ctx, small)
	other := small
	other.Articles++
	c, _ := Key(ctx, other)
	prefix := fmt.Sprintf("s%d-g%d-", engine.SchemaVersion, GeneratorVersion)
	if a != b || a == c || !strings.HasPrefix(a, prefix) || !strings.HasSuffix(a, "-caughtup-3000") {
		t.Errorf("keys %s / %s / %s", a, b, c)
	}
}

// Clone copies through the backup API: an identical, clean store.
func TestCloneKeepsTheStore(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "clone")
	spec := Spec{Articles: 800, Feeds: 30, Dist: CaughtUp, Seed: 7}
	if err := Build(ctx, src, spec); err != nil {
		t.Fatal(err)
	}
	if err := Clone(ctx, src, dst); err != nil {
		t.Fatal(err)
	}
	a, err := ReadStats(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ReadStats(ctx, dst)
	if err != nil || a != b {
		t.Errorf("clone stats %+v (%v), source %+v", b, err, a)
	}
	requireClean(t, open(t, dst))
	if err := Clone(ctx, filepath.Join(t.TempDir(), "nothing"), filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("cloning a missing store succeeded")
	}
}

func TestParseCPUList(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []int
	}{{"0-3", []int{0, 1, 2, 3}}, {"0,2,4-5", []int{0, 2, 4, 5}}, {" 7 ,", []int{7}}} {
		if got, err := ParseCPUList(c.in); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("ParseCPUList(%q) = %v, %v", c.in, got, err)
		}
	}
	for _, in := range []string{"", "x", "3-1", "-1", "1-x", ","} {
		if got, err := ParseCPUList(in); err == nil {
			t.Errorf("ParseCPUList(%q) = %v, want an error", in, got)
		}
	}
}

func TestCheckSpread(t *testing.T) {
	ms := time.Millisecond
	if err := CheckSpread([]int{0, 1}, []time.Duration{100 * ms, 114 * ms}); err != nil {
		t.Errorf("a 1.14× spread: %v", err)
	}
	err := CheckSpread([]int{0, 14}, []time.Duration{100 * ms, 240 * ms})
	if err == nil || !strings.Contains(err.Error(), "environment unfit") || !strings.Contains(err.Error(), "cpu 14") {
		t.Errorf("a 2.4× spread: %v", err)
	}
	if err := CheckSpread([]int{0}, nil); err == nil {
		t.Error("mismatched lengths accepted")
	}
}

func TestCalibrateOneCPU(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("affinity needs Linux")
	}
	cpus, err := CurrentCPUs()
	if err != nil || len(cpus) == 0 {
		t.Fatalf("CurrentCPUs = %v, %v", cpus, err)
	}
	times, err := Calibrate(cpus[:1])
	if err != nil || len(times) != 1 || times[0] <= 0 {
		t.Fatalf("Calibrate = %v, %v", times, err)
	}
	after, _ := CurrentCPUs()
	if !slices.Equal(after, cpus) {
		t.Errorf("affinity %v after calibration, want it restored to %v", after, cpus)
	}
}
