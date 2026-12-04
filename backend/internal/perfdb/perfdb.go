// Package perfdb builds the perf stores (design §7.1, D62): a data dir of
// Spec.Articles live articles over Spec.Feeds feeds, built entirely through
// the engine — bulk InsertArticles in 5,000-row transactions, a 4 % tail
// through Append in 100-article commits, an expiry history leaving FTS
// tombstones and swept assets, 1,200 saves — in two read distributions:
// caught up, and a backlog derived from it by batched MarkRead calls. A
// shared, flock-guarded cache (the caller holds <root>/.lock) keeps one copy
// of each, keyed by the schema version, GeneratorVersion and a fingerprint
// of the schema and Fold; each run measures a Clone. Test-only importers: it
// is never linked into drr.
package perfdb

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"

	"drr/engine"
)

// Dist is a read distribution (spec §8).
type Dist uint8

// The two distributions.
const (
	// CaughtUp: everything below the fetch tail is read, the tail (4 %) is
	// unread, plus one old unread article at 1 % of the archive.
	CaughtUp Dist = iota + 1
	// Backlog: every live article unread with probability 0.2.
	Backlog
)

func (d Dist) String() string {
	switch d {
	case CaughtUp:
		return "caughtup"
	case Backlog:
		return "backlog"
	}
	return fmt.Sprintf("dist(%d)", uint8(d))
}

// Spec is one perf store.
type Spec struct {
	Articles int // LIVE rows after the build: 1_000_000
	Feeds    int // 600
	Dist     Dist
	Seed     uint64
}

// Production is the gate's store shape (spec §8).
func Production(d Dist) Spec { return Spec{Articles: 1_000_000, Feeds: 600, Dist: d, Seed: 2026} }

// GeneratorVersion is bumped whenever the builder's output changes: it is
// part of the cache key. 3: rule markers keep their lower case at a title's
// start, the dense rate is 30.5 %, the whole-word alpha is √13−3. 4: every
// body is Zipf prose sized so its member follows production's length(body)
// (bodyQuantiles), not a tiny `<p>x</p>` (D76). 5: FTS5's automerge is off
// and the build ends with the cycle end's merge rounds (D78). 6: two
// top-level categories, dense and sparse, hold the articles whose titles
// carry the rule markers, and every other article is under No category
// (D136). 7: the same sorting scores every live article with TierOf's
// tier (D203), so the gate's tier rows walk scored lanes.
const GeneratorVersion = 7

// MergePages is the leaf pages one of the build's FTS5 merge rounds writes:
// the cycle end's own (the main package's ftsMergePages, pinned equal by
// TestPerfStoreMergesInTheCycleEndsRounds), so the build ends with the index
// a cycle end leaves. Changing it changes the stores: bump GeneratorVersion.
const MergePages = 256

// mergeRoundsCap bounds the build's merge loop. A 1M-title index is about
// ten times production's 2,400 pages; 10,000 rounds of MergePages would
// write about a hundred times that, so the cap only ever stops a merge that
// does not converge, and it leaves every converging build's output as it was.
const mergeRoundsCap = 10_000

// Times: fetched_at = base + 31·id, about a year of archive.
const (
	baseTime = 1_700_000_000
	idStep   = 31
	day      = 86400
)

// layout is a Spec's derived counts (every one scales with Articles).
type layout struct {
	bulk, tail, expired, realistic, assetKeys, saves int
}

func (s Spec) layout() layout {
	l := layout{
		tail:      s.Articles * 4 / 100,
		expired:   s.Articles * 25 / 1000,
		realistic: s.Articles * 35 / 1000,
		saves:     min(1200, s.Articles/2), // past SavedCap: the saved lane truncates
	}
	l.bulk = s.Articles - l.tail + l.expired
	l.assetKeys = max(1, l.realistic*20_000/35_000)
	return l
}

func fetchedAt(id int64) int64 { return baseTime + idStep*id }

// zipf is the feed-size table: P(feed k) ∝ (k+1)^-0.9.
type zipf []float64

func newZipf(n int) zipf {
	z := make(zipf, n)
	total := 0.0
	for k := range n {
		total += math.Pow(float64(k+1), -0.9)
		z[k] = total
	}
	for k := range z {
		z[k] /= total
	}
	return z
}

// feedOf is article id's feed: the first Feeds ids one per feed (so every
// feed, and every tag, has a member at any size), then Zipf.
func (s Spec) feedOf(z zipf, id int64) int {
	if id < int64(s.Feeds) {
		return int(id)
	}
	u := unitDraw(s.Seed, id, 21)
	lo, hi := 0, len(z)-1
	for lo < hi {
		mid := (lo + hi) / 2
		if z[mid] < u {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// tagOf is spec §8's tag layout: feed 0 and every 15th feed → big (it holds
// the largest feed), the last three → small, the rest t<f mod 40>.
func (s Spec) tagOf(f int) string {
	switch {
	case f%15 == 0:
		return "big"
	case f >= s.Feeds-3:
		return "small"
	}
	return fmt.Sprintf("t%d", f%40)
}

// Build makes spec's store in dir (created; it must not hold a store).
// Backlog builds the caught-up store and then derives the backlog in place.
func Build(ctx context.Context, dir string, spec Spec) error {
	if err := buildCaughtUp(ctx, dir, spec); err != nil {
		return err
	}
	if spec.Dist == Backlog {
		return applyBacklog(ctx, dir, spec)
	}
	return nil
}

func buildCaughtUp(ctx context.Context, dir string, spec Spec) error {
	l := spec.layout()
	st, err := engine.Open(ctx, dir, engine.Options{Mode: engine.Migrate})
	if err != nil {
		return err
	}
	defer st.Close()
	v := newVocab(spec.Seed)
	z := newZipf(spec.Feeds)
	// 1. feeds and the two rules.
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		for f := range spec.Feeds {
			url := fmt.Sprintf("https://perf.example/%d", f)
			if _, err := tx.InsertFeed(ctx, engine.NewFeed{URL: url, Title: fmt.Sprint("feed ", f), Tag: spec.tagOf(f)}); err != nil {
				return err
			}
		}
		if _, err := tx.SetWatchRule(ctx, "dense", "title=/"+denseMarker+"/", baseTime); err != nil {
			return err
		}
		_, err := tx.SetWatchRule(ctx, "sparse", "title=/"+sparseMarker+"/", baseTime)
		return err
	}); err != nil {
		return err
	}
	// The asset-referencing ("realistic") rows are feed 0's oldest
	// l.realistic rows: their bodies also carry 0–3 keys of l.assetKeys
	// shared 256-byte files, written as the fan-out's upload would.
	sizes := map[string]int64{}
	for k := range l.assetKeys {
		key := AssetKey(k)
		p, err := engine.AssetPath(dir, key)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return err
		}
		body := make([]byte, 256)
		for i := range body {
			body[i] = byte(mix(uint64(k*256 + i))) //nolint:gosec // G115: a filler byte
		}
		if err := os.WriteFile(p, body, 0o640); err != nil {
			return err
		}
		sizes[key] = 256
	}
	realistic := map[int64]bool{}
	feed0 := 0
	unreadOld := int64(-1)
	for id := int64(0); id < int64(l.bulk); id++ {
		f := spec.feedOf(z, id)
		if f == 0 && feed0 < l.realistic {
			realistic[id] = true
			feed0++
		}
		if unreadOld < 0 && id >= int64(l.bulk/100) && f != 0 {
			unreadOld = id
		}
	}
	article := func(id int64, stamp int64, inPrefix bool, words int, refs bool) engine.ArticleData {
		ad := engine.ArticleData{FeedID: spec.feedOf(z, id), FetchedAt: stamp,
			Title:   v.Title(id, spec.Seed, inPrefix),
			Content: v.Body(id, spec.Seed, words, refs, l.assetKeys), Lang: "es"}
		if draw(spec.Seed, id, 22)%2 == 0 {
			ad.Lang = "en"
		}
		if draw(spec.Seed, id, 23)%10 != 0 {
			ad.Published = stamp - int64(draw(spec.Seed, id, 24)%day) //nolint:gosec // G115: < a day
		}
		return ad
	}
	// Every body's word count comes from the model, calibrated on prose
	// alone, so its member lands on the id's bodyTarget.
	model, err := calibrateBodies(l.bulk, func(id int64, words int) engine.ArticleData {
		return article(id, fetchedAt(id), true, words, false)
	})
	if err != nil {
		return err
	}
	art := func(id int64, stamp int64, inPrefix bool, gz *gzip.Writer) (*engine.Prepared, error) {
		return engine.Prepare(article(id, stamp, inPrefix, model.wordsFor(bodyTarget(id, spec.Seed)), realistic[id]), gz)
	}
	// 2. the bulk, through InsertArticles, in 5,000-row transactions.
	const chunk = 5000
	for lo := int64(0); lo < int64(l.bulk); lo += chunk {
		hi := min(lo+chunk, int64(l.bulk))
		preps, err := prepareAll(int(hi-lo), func(i int, gz *gzip.Writer) (*engine.Prepared, error) {
			id := lo + int64(i)
			return art(id, fetchedAt(id), true, gz)
		})
		if err != nil {
			return err
		}
		news := make([]engine.NewArticle, len(preps))
		for i, p := range preps {
			id := lo + int64(i)
			news[i] = engine.NewArticle{ID: id, Prep: p, Read: id != unreadOld}
		}
		if err := st.Write(ctx, func(tx *engine.Tx) error {
			return tx.InsertArticles(ctx, news, sizes)
		}); err != nil {
			return fmt.Errorf("bulk %d..%d: %w", lo, hi, err)
		}
	}
	// 3. the fetch tail through Append, 100 articles a commit: each commit
	// adds an FTS5 segment, as in production, where automerge is off (D78)
	// and the cycle end merges; step 5 ends with those merge rounds.
	for lo := int64(l.bulk); lo < int64(l.bulk+l.tail); lo += 100 {
		hi := min(lo+100, int64(l.bulk+l.tail))
		stamp := fetchedAt(lo)
		preps, err := prepareAll(int(hi-lo), func(i int, gz *gzip.Writer) (*engine.Prepared, error) {
			return art(lo+int64(i), stamp, false, gz)
		})
		if err != nil {
			return err
		}
		var r engine.AppendResult
		if err := st.Write(ctx, func(tx *engine.Tx) (err error) { r, err = tx.Append(ctx, stamp, preps, nil); return err }); err != nil {
			return fmt.Errorf("tail %d: %w", lo, err)
		}
		if r.IDs[0] != lo {
			return fmt.Errorf("tail: Append allocated %d, want %d", r.IDs[0], lo)
		}
	}
	// 4. ★ Saved: spread over the archive, never feed 0 (whose oldest rows
	// expire next: a save would exempt them).
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		step := max(int64(l.bulk)/int64(l.saves*5/4), 1)
		saved := 0
		for id := int64(0); saved < l.saves && id < int64(l.bulk+l.tail); id++ {
			if id%step != 0 || spec.feedOf(z, id) == 0 {
				continue
			}
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
			saved++
		}
		if saved < l.saves {
			return fmt.Errorf("only %d of %d saves placed", saved, l.saves)
		}
		return nil
	}); err != nil {
		return err
	}
	// 5. the expiry history: feed 0's oldest l.expired rows fall due, and
	// Expire runs at the engine's budget until they are gone, each phase
	// followed by its sweep, as fetch phases do. Then exp returns to 0.
	var due int64 = -1
	seen := 0
	for id := int64(0); id < int64(l.bulk); id++ {
		if spec.feedOf(z, id) == 0 {
			if seen == l.expired {
				due = id
				break
			}
			seen++
		}
	}
	if due < 0 {
		return errors.New("feed 0 is too small for the expiry history")
	}
	one, zero := 1, 0
	now := fetchedAt(due) + day // exactly the first l.expired rows are older than a day
	if err := st.Write(ctx, func(tx *engine.Tx) error { return tx.UpdateFeed(ctx, 0, engine.FeedPatch{ExpireDays: &one}) }); err != nil {
		return err
	}
	for {
		var n int
		if err := st.Write(ctx, func(tx *engine.Tx) (err error) { n, err = tx.Expire(ctx, now, engine.ExpireBudget); return err }); err != nil {
			return err
		}
		if _, err := st.SweepAssets(ctx); err != nil {
			return err
		}
		if n == 0 {
			break
		}
	}
	// The cycle end's FTS5 merge rounds (D78), run until one finds no work:
	// the index production searches after a cycle end. A cycle end stops at
	// 32 rounds and leaves the rest to the next one; the build has no next
	// one, so it runs to the end, and mergeRoundsCap only turns an index
	// that never converges into a failed build.
	for rounds, more := 0, true; more; rounds++ {
		if rounds == mergeRoundsCap {
			return fmt.Errorf("fts merge: still merging after %d rounds", rounds)
		}
		if more, err = st.MergeFTS(ctx, MergePages); err != nil {
			return fmt.Errorf("fts merge: %w", err)
		}
	}
	// 6. the categories: dense and sparse hold the marker articles (the two
	// rules' matches), every other article is "No category", written through
	// ApplySorts in the sort round's own batch size.
	if err := applyCategories(ctx, st, v, spec, l); err != nil {
		return err
	}
	// 7. exp back to 0, and fetched_at at the last stamp.
	return st.Write(ctx, func(tx *engine.Tx) error {
		if err := tx.UpdateFeed(ctx, 0, engine.FeedPatch{ExpireDays: &zero}); err != nil {
			return err
		}
		return tx.SetFetchedAt(ctx, fetchedAt(int64(l.bulk+l.tail-1)))
	})
}

// rateUnscored is the share of articles the build leaves unscored
// (D203): ~12 %, the production 7-day unscored share. The twins
// leave the unscored out whatever the share.
const rateUnscored = 0.12

// TierOf is article id's relevance tier in the build (D189,
// D203): unscored (nil) with probability rateUnscored, else the
// harness's sort-round mix (the main package's perfVerdictTier): of every
// ten, two must, three read, three maybe, two skip.
func TierOf(id int64, seed uint64) *int {
	if unitDraw(seed, id, 26) < rateUnscored {
		return nil
	}
	var t int
	switch k := draw(seed, id, 27) % 10; {
	case k < 2:
		t = engine.TierMust
	case k < 5:
		t = engine.TierRead
	case k < 8:
		t = engine.TierMaybe
	default:
		t = engine.TierSkip
	}
	return &t
}

// applyCategories adds the two branches and sorts every live article:
// verdicts in batches of engine.ExpireBudget, an article whose title carries
// both markers under both branches, each with TierOf's tier, which
// ApplySorts writes to the article and mirrors into its hits and buckets as
// a scored round does (D203).
func applyCategories(ctx context.Context, st *engine.Store, v *vocab, spec Spec, l layout) error {
	var dense, sparse int64
	var tv int64
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		if dense, err = tx.AddCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: "dense"}); err != nil {
			return err
		}
		if sparse, err = tx.AddCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: "sparse"}); err != nil {
			return err
		}
		tv, err = tx.CategoryTreeVersion(ctx)
		return err
	}); err != nil {
		return err
	}
	total := int64(l.bulk + l.tail)
	for lo := int64(0); lo < total; lo += engine.ExpireBudget {
		hi := min(lo+engine.ExpireBudget, total)
		vs := make([]engine.SortVerdict, 0, hi-lo)
		for id := lo; id < hi; id++ {
			title := v.Title(id, spec.Seed, id < int64(l.bulk))
			cats := []int64{}
			if strings.Contains(title, denseMarker) {
				cats = append(cats, dense)
			}
			if strings.Contains(title, sparseMarker) {
				cats = append(cats, sparse)
			}
			vs = append(vs, engine.SortVerdict{ID: id, Categories: cats, Tier: TierOf(id, spec.Seed)})
		}
		if err := st.Write(ctx, func(tx *engine.Tx) error {
			_, stale, err := tx.ApplySorts(ctx, tv, vs)
			if err == nil && stale {
				err = errors.New("the tree moved during the build")
			}
			return err
		}); err != nil {
			return fmt.Errorf("categories %d..%d: %w", lo, hi, err)
		}
	}
	return nil
}

// prepareAll runs job (generating article i's body, then engine.Prepare) for
// i in [0, n) in a pool, one gzip writer each.
func prepareAll(n int, job func(i int, gz *gzip.Writer) (*engine.Prepared, error)) ([]*engine.Prepared, error) {
	out := make([]*engine.Prepared, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	workers := runtime.GOMAXPROCS(0)
	for w := range workers {
		wg.Go(func() {
			gz := gzip.NewWriter(nil)
			for i := w; i < n; i += workers {
				out[i], errs[i] = job(i, gz)
			}
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// calibrationWords is the word-count grid calibrateBodies measures: past
// its end the model extrapolates its last segment (by then about 3 bytes of
// member per word).
var calibrationWords = []int{1, 10, 30, 60, 100, 150, 200, 300, 450, 700, 1000, 1500, 2000, 3000, 5000, 10000, 30000}

// calibrationSample is how many articles calibrateBodies averages per grid
// point.
const calibrationSample = 16

// bodyModel maps a member size to a Body word count: the mean member size of
// sample articles at each calibrationWords count.
type bodyModel struct{ words, size []float64 }

// calibrateBodies measures the model once per build, through engine.Prepare,
// over calibrationSample articles spread across the bulk's n ids (mk builds
// one with a given word count). It is deterministic, so the same spec still
// builds the same store.
func calibrateBodies(n int, mk func(id int64, words int) engine.ArticleData) (bodyModel, error) {
	m := bodyModel{words: make([]float64, len(calibrationWords)), size: make([]float64, len(calibrationWords))}
	gz := gzip.NewWriter(nil)
	for i, w := range calibrationWords {
		total := 0
		for k := range calibrationSample {
			p, err := engine.Prepare(mk(int64(k*n/calibrationSample), w), gz)
			if err != nil {
				return m, err
			}
			total += len(p.Member)
		}
		m.words[i], m.size[i] = float64(w), float64(total)/calibrationSample
		if i > 0 && m.size[i] <= m.size[i-1] {
			return m, fmt.Errorf("body calibration: %d words compress to %.0f B, no more than %d words' %.0f B",
				w, m.size[i], calibrationWords[i-1], m.size[i-1])
		}
	}
	return m, nil
}

// wordsFor is the word count whose member the model puts at size bytes:
// linear between grid points, the last segment extended past the grid, and
// one word below it.
func (m bodyModel) wordsFor(size int) int {
	t := float64(size)
	k := min(max(sort.SearchFloat64s(m.size, t), 1), len(m.size)-1)
	w := m.words[k-1] + (t-m.size[k-1])*(m.words[k]-m.words[k-1])/(m.size[k]-m.size[k-1])
	return max(1, int(math.Round(w)))
}

// applyBacklog derives the backlog from a caught-up store in dir: batched
// MarkRead calls (5,000 ids each) bring every live article to "unread with
// probability 0.2", churning the partial indexes and the hit mirror as
// production's marks do.
func applyBacklog(ctx context.Context, dir string, spec Spec) error {
	st, err := engine.Open(ctx, dir, engine.Options{Mode: engine.Migrate})
	if err != nil {
		return err
	}
	defer st.Close()
	var toUnread, toRead []int64
	cursor := int64(engine.MaxCursorID)
	for {
		var p engine.Page
		if err := st.Read(ctx, func(tx *engine.Tx) (err error) {
			p, err = tx.ListPage(ctx, engine.PageQuery{Lane: engine.Lane{Kind: engine.LaneAll},
				Cursor: engine.Cursor{Kind: engine.CursorBefore, ID: cursor}, Limit: engine.MaxPageLimit})
			return err
		}); err != nil {
			return err
		}
		for _, c := range p.Cards {
			unread := unitDraw(spec.Seed, c.ID, 31) < 0.2
			switch {
			case unread && c.Read:
				toUnread = append(toUnread, c.ID)
			case !unread && !c.Read:
				toRead = append(toRead, c.ID)
			}
		}
		if !p.MoreOlder {
			break
		}
		cursor = p.Cards[len(p.Cards)-1].ID
	}
	for _, batch := range []struct {
		ids  []int64
		read bool
	}{{toUnread, false}, {toRead, true}} {
		for lo := 0; lo < len(batch.ids); lo += 5000 {
			ids := batch.ids[lo:min(lo+5000, len(batch.ids))]
			if err := st.Write(ctx, func(tx *engine.Tx) error { _, err := tx.MarkRead(ctx, ids, batch.read); return err }); err != nil {
				return err
			}
		}
	}
	return nil
}

// Key is spec's cache entry name: s<schema>-g<generator>-<fp12>-<dist>-<n>.
// The fingerprint is sha256 over a fresh store's sqlite_schema (its DDL and
// the FTS5 arguments, read through SQLite), Fold over the vocabulary and the
// gated tokens (the index stores Fold(title): a Fold change must rebuild) and
// GeneratorVersion.
func Key(ctx context.Context, spec Spec) (string, error) {
	tmp, err := os.MkdirTemp("", "drr-perf-key-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	st, err := engine.Open(ctx, tmp, engine.Options{Mode: engine.Migrate})
	if err != nil {
		return "", err
	}
	if err := st.Close(); err != nil {
		return "", err
	}
	h := sha256.New()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(tmp, engine.FileName)+"?mode=ro")
	if err != nil {
		return "", err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT type, name, coalesce(sql, '') FROM sqlite_schema ORDER BY name`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var typ, name, ddl string
		if err := rows.Scan(&typ, &name, &ddl); err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%s\x00%s\n", typ, name, ddl)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	v := newVocab(spec.Seed)
	for _, w := range append(v.words, "De", "LA", "Con", "des", denseMarker, sparseMarker) {
		fmt.Fprintf(h, "%s\n", engine.Fold(w))
	}
	for _, q := range bodyQuantiles {
		fmt.Fprintf(h, "quantile %g %g\n", q.q, q.size)
	}
	fmt.Fprintf(h, "calibration %v para %d\n", calibrationWords, paraWords)
	fmt.Fprintf(h, "generator %d seed %d feeds %d\n", GeneratorVersion, spec.Seed, spec.Feeds)
	fp := hex.EncodeToString(h.Sum(nil))[:12]
	return fmt.Sprintf("s%d-g%d-%s-%s-%d", engine.SchemaVersion, GeneratorVersion, fp, spec.Dist, spec.Articles), nil
}

// Cached returns spec's store under root, building it when missing: in a
// root/.tmp-* dir, renamed into place when complete, so a present entry is a
// complete one. A backlog entry is a Clone of the caught-up entry plus
// applyBacklog. The caller holds root/.lock (make's flock), so no live build
// owns a .tmp-* dir: each call first removes the ones a killed build left
// (about 4 GB each at 1M rows).
//
// An entry's directory mtime is its last use: a hit stamps it, and a build
// drops every entry unused for CacheTTL once its own is in place (D117), so
// a schema or generator bump does not leak a store forever, while worktrees on
// different schemas do not evict each other's.
func Cached(ctx context.Context, root string, spec Spec) (string, error) {
	stale, err := filepath.Glob(filepath.Join(root, ".tmp-*"))
	if err != nil {
		return "", err
	}
	for _, d := range stale {
		if err := os.RemoveAll(d); err != nil {
			return "", err
		}
	}
	key, err := Key(ctx, spec)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(root, key)
	if _, err := os.Stat(filepath.Join(dst, engine.FileName)); err == nil {
		now := time.Now()
		if err := os.Chtimes(dst, now, now); err != nil {
			return "", err
		}
		return dst, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	// The caught-up source first: its own call clears .tmp-* dirs, so it
	// must not run while this call's is live.
	var src string
	if spec.Dist == Backlog {
		up := spec
		up.Dist = CaughtUp
		if src, err = Cached(ctx, root, up); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, ".tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	build := filepath.Join(tmp, "store")
	if spec.Dist == Backlog {
		if err := Clone(ctx, src, build); err != nil {
			return "", err
		}
		if err := applyBacklog(ctx, build, spec); err != nil {
			return "", err
		}
	} else if err := Build(ctx, build, spec); err != nil {
		return "", err
	}
	if err := os.Rename(build, dst); err != nil {
		return "", err
	}
	if err := evictUnused(root); err != nil {
		return "", err
	}
	return dst, nil
}

// CacheTTL is how long a cache entry may go unused before a build drops it.
const CacheTTL = 14 * 24 * time.Hour

// evictUnused removes the cache entries under root whose last use (directory
// mtime) is older than CacheTTL. Only entry-shaped names (Key's "s<schema>-g…")
// are touched, never the lock or a .tmp-* dir.
func evictUnused(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-CacheTTL)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "s") || !strings.Contains(e.Name(), "-g") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if fi.ModTime().Before(cutoff) {
			if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// backuper is modernc's connection, which can run SQLite's online backup.
type backuper interface {
	NewBackup(dstURI string) (*sqlite.Backup, error)
}

// Clone copies the store in src to dst (created): drr.db through SQLite's
// online backup API on a dedicated read-only connection (no code copies a
// SQLite file byte-wise, spec §2.3), so the clone keeps the source's exact
// page layout, FTS5 segments and tombstones, the article bodies included
// (D74, the storage-collapse spec §2.2); assets/ is copied, never linked (an
// expiry sweep unlinks assets).
func Clone(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(src, engine.FileName)+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.Raw(func(dc any) error {
		b, ok := dc.(backuper)
		if !ok {
			return fmt.Errorf("driver connection %T cannot back up", dc)
		}
		bk, err := b.NewBackup(filepath.Join(dst, engine.FileName))
		if err != nil {
			return err
		}
		for {
			more, err := bk.Step(-1)
			if err != nil {
				_ = bk.Finish()
				return err
			}
			if !more {
				break
			}
		}
		return bk.Finish()
	}); err != nil {
		return fmt.Errorf("backup %s: %w", src, err)
	}
	return copyTree(filepath.Join(src, "assets"), filepath.Join(dst, "assets"))
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, err := os.ReadFile(p) //nolint:gosec // G122: the perf cache's own tree
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o640)
	})
}

// Stats describes a store for the probe's report, read on a dedicated
// read-only connection.
type Stats struct {
	SQLiteVersion      string
	Articles, Feeds    int64
	DBBytes, BodyBytes int64
	FTSSegments        int64
	Unread             int64
}

// ReadStats reads s's Stats from the store in dir.
func ReadStats(ctx context.Context, dir string) (Stats, error) {
	var s Stats
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		return s, err
	}
	defer db.Close()
	for q, dst := range map[string]any{
		`SELECT sqlite_version()`:                                                    &s.SQLiteVersion,
		`SELECT count(*) FROM articles`:                                              &s.Articles,
		`SELECT count(*) FROM feeds`:                                                 &s.Feeds,
		`SELECT count(DISTINCT segid) FROM articles_fts_idx`:                         &s.FTSSegments,
		`SELECT coalesce(sum(unread), 0) FROM feeds`:                                 &s.Unread,
		`SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`: &s.DBBytes,
		`SELECT coalesce(sum(length(body)), 0) FROM bodies`:                          &s.BodyBytes,
	} {
		if err := db.QueryRowContext(ctx, q).Scan(dst); err != nil {
			return s, fmt.Errorf("%s: %w", q, err)
		}
	}
	return s, nil
}

// MatchCount is how many titles match an FTS5 expression (the probe's µs per
// match), on a dedicated read-only connection.
func MatchCount(ctx context.Context, dir, match string) (int64, error) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=ro")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int64
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM articles_fts WHERE articles_fts MATCH ?`, match).Scan(&n)
	return n, err
}
