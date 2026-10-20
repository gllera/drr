package importer

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"drr/engine"
	"drr/internal/srrimport"
)

// DefaultBatch is how many imported articles one InsertArticles write takes
// (D66-imp-n): bounded memory and a bounded WAL, at no cost — a failed import
// is discarded whole anyway.
const DefaultBatch = 1000

// ErrVerify marks a failed verification (design §5, V1–V7): the source and
// the built store disagree. main maps it to exit 4 (errValidation).
var ErrVerify = errors.New("import verification failed")

// progressEvery is how many imported articles one progress log line covers.
const progressEvery = 10000

// maxDecreases caps the decreases of `a` the report lists (it counts them all).
const maxDecreases = 20

// Decrease is one decrease of fetched_at (`a`) along the walk: the line at
// Chron carries A, below the previous line's Prev.
type Decrease struct{ Chron, A, Prev int64 }

// MissingAsset is one reference to an asset key whose file was missing at
// copy time: the key's row exists with size 0 and adds nothing to ab (spec §6).
type MissingAsset struct {
	ID   int64
	Feed int
	Key  string
}

// decreases counts decreases of `a` and keeps the first maxDecreases.
type decreases struct {
	n     int
	first []Decrease
}

func (d *decreases) add(chron, a, prev int64) {
	d.n++
	if len(d.first) < maxDecreases {
		d.first = append(d.first, Decrease{Chron: chron, A: a, Prev: prev})
	}
}

// sampled is one reservoir entry: an imported id and its raw srr line.
type sampled struct {
	id  int64
	raw []byte
}

// segment is one live delta segment and its line count (design §5 V1).
type segment struct {
	key   string
	lines int
}

// buildOptions are Run's options as the build reads them.
type buildOptions struct {
	batch, workers int
	// sample is the reservoir size; 0 keeps none (verify then re-walks).
	sample int
	seed   uint64
	// now is the import time: a kept rule's since when no imported article
	// reaches its floor (spec §6).
	now int64
	// beforeCopy runs right before an asset key's source is opened (a seam).
	beforeCopy func(key string)
	// hook is the build-fault seam: setup, copy:N, batch:N, final.
	hook func(point string) error
}

func (o buildOptions) fire(point string) error {
	if o.hook == nil {
		return nil
	}
	return o.hook(point)
}

// built is what the build wrote, for the verification and the report.
type built struct {
	lines, dataLines, deltaLines int
	segments                     []segment
	imported                     int
	skippedBelow, skippedRemoved int
	maxA                         int64
	// lastID is the highest imported id, −1 for none.
	lastID                int64
	decWalk, decImported  decreases
	since                 map[string]int64
	keysCopied            int
	bytesCopied           int64
	missing               []MissingAsset
	seenRows, seenDropped int
	feedStates            int
	recipes               int
	stamp                 int64
	sample                []sampled
	assets                time.Duration
}

// pending is one imported article waiting for its batch.
type pending struct {
	id int64
	ad engine.ArticleData
}

// lineFunc receives each srr line in chron order. raw is the line without
// its newline, a sub-slice of the object's bytes: clone it to keep it.
type lineFunc func(chron int64, raw []byte, ln srrimport.Line) error

// walkSource reads keys in order — one object in memory at a time — and calls
// fn for every line, numbering them from chron (design §4.2: chron is the
// ordinal over names.data in list order, then names.deltas; never a directory
// listing). It returns the next chron and each object's line count. It checks
// ctx before every object, so a cancelled import (SIGINT, design §6.1) stops
// even where no line is imported and no batch is flushed.
func walkSource(ctx context.Context, from string, keys []string, chron int64, fn lineFunc) (int64, []int, error) {
	counts := make([]int, len(keys))
	for i, key := range keys {
		if err := ctx.Err(); err != nil {
			return chron, nil, err
		}
		data, err := srrimport.ReadGz(from, key)
		if errors.Is(err, fs.ErrNotExist) {
			return chron, nil, fmt.Errorf("srr %s is gone: srr's GC reclaimed an object of the snapshot, so the import outlived the --keep-manifests window; re-run (or stop srr's fetch loop): %w", key, err)
		}
		if err != nil {
			return chron, nil, fmt.Errorf("srr %s: %w", key, err)
		}
		raws, lines, err := srrimport.Lines(data)
		if err != nil {
			return chron, nil, fmt.Errorf("srr %s: %w", key, err)
		}
		if len(raws) != len(lines) {
			return chron, nil, fmt.Errorf("srr %s: %d raw lines for %d decoded ones", key, len(raws), len(lines))
		}
		for j := range lines {
			if err := fn(chron, bytes.TrimRight(raws[j], "\n"), lines[j]); err != nil {
				return chron, nil, err
			}
			chron++
		}
		counts[i] = len(lines)
	}
	return chron, counts, nil
}

// build fills the open, fresh store st from the snapshot (design §4): W1, the
// walk in batches, W2.
func build(ctx context.Context, st *engine.Store, from string, s *snapshot, o buildOptions) (*built, error) {
	b := &built{since: map[string]int64{}, lastID: -1}
	if err := writeSetup(ctx, st, s, o.now, b); err != nil {
		return nil, fmt.Errorf("import the feeds, recipes, seen pool and watch rules: %w", err)
	}
	if err := o.fire("setup"); err != nil {
		return nil, err
	}
	bd := &builder{
		ctx: ctx, st: st, from: from, s: s, o: o, b: b,
		handled: map[string]bool{}, missingKeys: map[string]bool{},
		rng: rand.New(rand.NewPCG(o.seed, o.seed^0x9e3779b97f4a7c15)), //nolint:gosec // G404: a verification sample, not a secret
	}
	var dataKeys, deltaKeys []string
	if s.man.Names != nil {
		dataKeys, deltaKeys = s.man.Names.DataKeys(), s.man.Names.DeltaKeys()
	}
	chron, counts, err := walkSource(ctx, from, dataKeys, 0, bd.line)
	if err != nil {
		return nil, err
	}
	for _, n := range counts {
		b.dataLines += n
	}
	if _, counts, err = walkSource(ctx, from, deltaKeys, chron, bd.line); err != nil {
		return nil, err
	}
	for i, n := range counts {
		b.deltaLines += n
		b.segments = append(b.segments, segment{key: deltaKeys[i], lines: n})
	}
	b.lines = b.dataLines + b.deltaLines
	if err := bd.flush(); err != nil {
		return nil, err
	}
	if err := writeFinal(ctx, st, s, o.now, b); err != nil {
		return nil, fmt.Errorf("write the watch rules' since, the sequences and fetched_at: %w", err)
	}
	if err := o.fire("final"); err != nil {
		return nil, err
	}
	return b, nil
}

// writeSetup is W1 (design §4.1): the store dedup default, every recipe
// verbatim (default included), every manifest feed with its srr id (0
// included, ascending, created_at 0: D5, D48), the seen pool of those feeds
// verbatim (no eviction: D66-imp-g), and each kept watch rule with a
// placeholder since — the rows must exist before InsertArticles compiles its
// matchers.
func writeSetup(ctx context.Context, st *engine.Store, s *snapshot, now int64, b *built) error {
	return st.Write(ctx, func(tx *engine.Tx) error {
		if err := tx.SetDedupDays(ctx, s.cfg.DedupDays); err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(s.cfg.Recipes)) {
			r := s.cfg.Recipes[name]
			if err := tx.PutRecipe(ctx, name, engine.Recipe{Ingest: r.Ingest, Pipe: r.Pipe, Secrets: r.Secrets}); err != nil {
				return fmt.Errorf("recipe %q: %w", name, err)
			}
		}
		b.recipes = len(s.cfg.Recipes)
		for _, id := range s.ids {
			p, c, fst := s.man.Feeds[id], s.cfg.Feeds[id], s.seen.Feeds[id]
			fid := id
			if _, err := tx.InsertFeed(ctx, engine.NewFeed{
				ID: &fid,
				FeedConfig: engine.FeedConfig{
					URL: p.URL, Title: p.Title, Tag: p.Tag, NoTitle: p.NoTitle, ExpireDays: p.ExpireDays,
					Recipe: c.Recipe, Ingest: c.Ingest, Pipe: c.Pipe, Secrets: c.Secrets,
					DedupDays: c.DedupDays, DedupTitle: c.DedupTitle,
				},
				FetchState: engine.FetchState{
					ETag: fst.ETag, LastModified: fst.LastModified,
					Watermark: p.Watermark, FetchError: p.FetchError, LastOK: p.LastOK,
					FailStreak: p.FailStreak, LastNew: p.LastNew,
				},
			}); err != nil {
				return fmt.Errorf("feed %d: %w", id, err)
			}
			if fst.ETag != "" || fst.LastModified != "" || len(fst.BG) > 0 {
				b.feedStates++
			}
		}
		type day struct {
			feed int
			day  int64
		}
		groups := map[day][]uint32{}
		// The window rows (D92) are srr's bg; one that is also a sidecar entry
		// is the same row, so V5's count is the union per feed.
		pooled := map[int]map[uint32]bool{}
		for _, id := range s.ids {
			if len(s.seen.Feeds[id].BG) > 0 {
				pooled[id] = map[uint32]bool{}
			}
		}
		for _, e := range s.seen.Entries {
			if _, ok := s.man.Feeds[e.Feed]; !ok {
				b.seenDropped++
				continue
			}
			k := day{e.Feed, int64(e.Day)}
			groups[k] = append(groups[k], e.Hash)
			b.seenRows++
			if m := pooled[e.Feed]; m != nil {
				m[e.Hash] = true
			}
		}
		keys := slices.SortedFunc(maps.Keys(groups), func(x, y day) int {
			if x.feed != y.feed {
				return x.feed - y.feed
			}
			return int(x.day - y.day)
		})
		for _, k := range keys {
			if err := tx.StampSeen(ctx, k.feed, groups[k], k.day); err != nil {
				return fmt.Errorf("seen pool of feed %d: %w", k.feed, err)
			}
		}
		for _, id := range s.ids {
			bg := s.seen.Feeds[id].BG
			if len(bg) == 0 {
				continue
			}
			if err := tx.SetSeenWindow(ctx, id, bg, 0); err != nil {
				return fmt.Errorf("window of feed %d: %w", id, err)
			}
			for _, h := range bg {
				if !pooled[id][h] {
					pooled[id][h] = true
					b.seenRows++
				}
			}
		}
		for _, r := range s.rules {
			if err := tx.PutWatchRule(ctx, r.name, r.spec, now); err != nil {
				return fmt.Errorf("watch rule %q: %w", r.name, err)
			}
		}
		return nil
	})
}

// writeFinal is W2 (design §4.4): each kept rule's since (the a of the first
// imported article at or above its floor, else the import time), the
// articles sequence at srr's total_art − 1 (a no-op at −1: D42), and the
// stamp max(root t, the manifest's fetched_at, the highest imported a)
// (IMP-k).
func writeFinal(ctx context.Context, st *engine.Store, s *snapshot, now int64, b *built) error {
	for _, r := range s.rules {
		if _, ok := b.since[r.name]; !ok {
			b.since[r.name] = now
		}
	}
	b.stamp = max(s.root.FetchedAt, s.man.FetchedAt, b.maxA)
	return st.Write(ctx, func(tx *engine.Tx) error {
		for _, r := range s.rules {
			if err := tx.PutWatchRule(ctx, r.name, r.spec, b.since[r.name]); err != nil {
				return fmt.Errorf("watch rule %q: %w", r.name, err)
			}
		}
		// A walk longer than total_art (a corrupt source) has already
		// allocated ids past total_art − 1: keep the sequence there, and let
		// V1 and V3 report it rather than fail on "ids are never reused".
		if err := tx.SetSequence(ctx, "articles", max(int64(s.man.TotalArticles)-1, b.lastID)); err != nil {
			return err
		}
		return tx.SetFetchedAt(ctx, b.stamp)
	})
}

// builder is the walk's state.
type builder struct {
	ctx  context.Context
	st   *engine.Store
	from string
	s    *snapshot
	o    buildOptions
	b    *built

	batch   []pending
	batches int
	// prevA / prevImportedA are the last `a` of any line / of an imported
	// one; hasA / hasImportedA say whether one was seen.
	prevA, prevImportedA int64
	hasA, hasImportedA   bool
	// handled holds every asset key already copied or found missing;
	// missingKeys the missing ones.
	handled, missingKeys map[string]bool
	rng                  *rand.Rand
}

// line applies the skip rule to one srr line (spec §6; design §4.2): it is
// imported iff its feed is in the manifest and chron ≥ that feed's add_idx.
// A compaction tombstone at an imported position fails (D66-imp-i).
func (bd *builder) line(chron int64, raw []byte, ln srrimport.Line) error {
	b := bd.b
	if bd.hasA && ln.FetchedAt < bd.prevA {
		b.decWalk.add(chron, ln.FetchedAt, bd.prevA)
	}
	bd.prevA, bd.hasA = ln.FetchedAt, true
	f, ok := bd.s.man.Feeds[ln.FeedID]
	switch {
	case !ok:
		b.skippedRemoved++
		return nil
	case chron < int64(f.AddIdx):
		b.skippedBelow++
		return nil
	case ln.Tombstone:
		return fmt.Errorf("%w: chron %d (feed %d) is a compaction tombstone at or above the feed's add_idx %d: the srr store is corrupt",
			ErrVerify, chron, ln.FeedID, f.AddIdx)
	}
	if bd.hasImportedA && ln.FetchedAt < bd.prevImportedA {
		b.decImported.add(chron, ln.FetchedAt, bd.prevImportedA)
	}
	bd.prevImportedA, bd.hasImportedA = ln.FetchedAt, true
	b.imported++
	if b.imported%progressEvery == 0 {
		slog.Info("drr import srr: walking the srr store", "imported", b.imported, "chron", chron)
	}
	b.lastID = chron
	b.maxA = max(b.maxA, ln.FetchedAt)
	for _, r := range bd.s.rules {
		if _, set := b.since[r.name]; !set && chron >= r.floor {
			b.since[r.name] = ln.FetchedAt
		}
	}
	bd.offer(chron, raw)
	bd.batch = append(bd.batch, pending{id: chron, ad: engine.ArticleData{
		FeedID: ln.FeedID, FetchedAt: ln.FetchedAt, Published: ln.Published, Title: ln.Title,
		Link: ln.Link, Content: ln.Content, Lang: ln.Lang,
	}})
	if len(bd.batch) >= bd.o.batch {
		return bd.flush()
	}
	return nil
}

// offer is reservoir sampling (algorithm R) over the imported articles: the
// one offered is the b.imported-th.
func (bd *builder) offer(id int64, raw []byte) {
	k := bd.o.sample
	switch {
	case k <= 0:
	case len(bd.b.sample) < k:
		bd.b.sample = append(bd.b.sample, sampled{id: id, raw: bytes.Clone(raw)})
	default:
		if j := bd.rng.Int64N(int64(bd.b.imported)); j < int64(k) {
			bd.b.sample[j] = sampled{id: id, raw: bytes.Clone(raw)}
		}
	}
}

// flush writes one batch (design §4.3): members prepared in parallel, the
// batch's new asset keys copied, then one write — StatAssets over the copied
// tree, cross-checked against the copy's missing set, and InsertArticles
// with every row read and srr's rule floors.
func (bd *builder) flush() error {
	if len(bd.batch) == 0 {
		return nil
	}
	if err := bd.ctx.Err(); err != nil {
		return err
	}
	bd.batches++
	preps, err := prepareAll(bd.batch, bd.o.workers)
	if err != nil {
		return err
	}
	var keys []string
	for _, p := range preps {
		keys = append(keys, p.Keys...)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	t0 := time.Now()
	if err := bd.copyAssets(keys); err != nil {
		return err
	}
	bd.b.assets += time.Since(t0)
	if err := bd.o.fire(fmt.Sprintf("copy:%d", bd.batches)); err != nil {
		return err
	}
	arts := make([]engine.NewArticle, len(bd.batch))
	for i, p := range preps {
		arts[i] = engine.NewArticle{ID: bd.batch[i].id, Prep: p, Read: true}
		for _, k := range p.Keys {
			if bd.missingKeys[k] {
				bd.b.missing = append(bd.b.missing, MissingAsset{ID: bd.batch[i].id, Feed: p.Article.FeedID, Key: k})
			}
		}
	}
	var want []string
	for _, k := range keys {
		if bd.missingKeys[k] {
			want = append(want, k)
		}
	}
	err = bd.st.Write(bd.ctx, func(tx *engine.Tx) error {
		sizes, missing, err := tx.StatAssets(bd.ctx, keys)
		if err != nil {
			return err
		}
		slices.Sort(missing)
		if !slices.Equal(missing, want) {
			return fmt.Errorf("%w: StatAssets finds %v missing where the copy found %v: an asset copy bug", ErrVerify, missing, want)
		}
		return tx.InsertArticles(bd.ctx, arts, sizes, engine.InsertOptions{RuleFloor: bd.s.floors})
	})
	if err != nil {
		return fmt.Errorf("insert articles %d–%d: %w", bd.batch[0].id, bd.batch[len(bd.batch)-1].id, err)
	}
	bd.batch = bd.batch[:0]
	return bd.o.fire(fmt.Sprintf("batch:%d", bd.batches))
}

// prepareAll encodes and compresses a batch in parallel (engine.Prepare,
// D2), each worker with its own gzip writer.
func prepareAll(batch []pending, workers int) ([]*engine.Prepared, error) {
	out := make([]*engine.Prepared, len(batch))
	workers = max(1, min(workers, len(batch)))
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			gz := gzip.NewWriter(io.Discard)
			for i := w; i < len(batch); i += workers {
				p, err := engine.Prepare(batch[i].ad, gz)
				if err != nil {
					errs[w] = fmt.Errorf("article %d: %w", batch[i].id, err)
					return
				}
				out[i] = p
			}
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// copyResult is one key's copy outcome.
type copyResult struct {
	size    int64
	missing bool
	err     error
}

// copyAssets copies every key of keys this import has not handled yet from
// the srr store into the store's assets/ (design §4.3; D66-imp-j), with
// workers copiers. A key no imported article references is never seen here,
// so it is never copied (spec §6).
func (bd *builder) copyAssets(keys []string) error {
	var todo []string
	for _, k := range keys {
		if !bd.handled[k] {
			todo = append(todo, k)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	res := make([]copyResult, len(todo))
	workers := max(1, min(bd.o.workers, len(todo)))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := w; i < len(todo); i += workers {
				if bd.o.beforeCopy != nil {
					bd.o.beforeCopy(todo[i])
				}
				res[i].size, res[i].missing, res[i].err = copyAsset(bd.from, bd.st.Dir(), todo[i])
			}
		})
	}
	wg.Wait()
	for i, k := range todo {
		r := res[i]
		if r.err != nil {
			return r.err
		}
		bd.handled[k] = true
		if r.missing {
			bd.missingKeys[k] = true
			continue
		}
		bd.b.keysCopied++
		bd.b.bytesCopied += r.size
	}
	return nil
}

// copyAsset copies one key from the srr store into dst (the store's dir). It
// opens the source O_NOFOLLOW|O_NONBLOCK and then fstats the fd, so there is
// no check-then-open window and a FIFO cannot hang the open: ENOENT at open
// is a missing key (srr's expiry may unlink one at any moment), a symlink at
// the key (ELOOP) or a non-regular file refuses. Intermediate directories
// may be symlinks (assets/ on another disk). The copy is a temp file renamed
// into place at 0640; syncfs at publish makes it durable.
func copyAsset(from, dst, key string) (size int64, missing bool, err error) {
	src, err := engine.AssetPath(from, key)
	if err != nil {
		return 0, false, err
	}
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, true, nil
	case errors.Is(err, syscall.ELOOP):
		return 0, false, fmt.Errorf("srr asset %s is a symlink: refusing to follow it", key)
	case err != nil:
		return 0, false, fmt.Errorf("srr asset %s: %w", key, err)
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return 0, false, fmt.Errorf("srr asset %s: %w", key, err)
	}
	if !fi.Mode().IsRegular() {
		return 0, false, fmt.Errorf("srr asset %s is not a regular file (%s)", key, fi.Mode().Type())
	}
	out, err := engine.AssetPath(dst, key)
	if err != nil {
		return 0, false, err
	}
	dir := filepath.Dir(out)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return 0, false, fmt.Errorf("copy %s: %w", key, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(out)+".tmp-*")
	if err != nil {
		return 0, false, fmt.Errorf("copy %s: %w", key, err)
	}
	n, err := io.Copy(tmp, in)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o640)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), out)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return 0, false, fmt.Errorf("copy %s: %w", key, err)
	}
	return n, false, nil
}
