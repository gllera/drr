package perfdb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/sqlstore"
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
	if stats.Articles != int64(small.Articles) || stats.FTSSegments < 2 || stats.PackBytes == 0 || stats.DBBytes == 0 {
		t.Errorf("stats = %+v", stats)
	}
	if n, err := MatchCount(ctx, dir, `"con"*`); err != nil || n < int64(small.Articles/10) {
		t.Errorf(`"con"* matches %d (%v), want about 19 %% of %d`, n, err, small.Articles)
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
	prefix := fmt.Sprintf("s%d-g%d-", sqlstore.SchemaVersion, GeneratorVersion)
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
