// Package importer is `drr import srr` (spec §6; the step-4 design): a
// one-shot, read-only import of a format-v3 srr store into a new drr data
// dir. It snapshots the source consistently (snapshot.go), builds the store
// in <dir>/.import through the engine's import contract (build.go), verifies
// it (verify.go) and publishes it by renames (dir.go, dir_linux.go). It never
// opens <dir> through drr's store session, never runs an ingest, pipe or asset
// command, and imports only the standard library, drr/engine,
// drr/internal/srrimport, drr/mod and golang.org/x/sys/unix
// (TestImporterImportAllowlist).
package importer

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"runtime"
	"time"

	"drr/engine"
)

// DefaultSample is how many members V4 compares unless told otherwise
// (design §13.2 Q5); 0 compares every article.
const DefaultSample = 1000

// Options configures Run.
type Options struct {
	// From is the srr store root (db.gz, manifest/, data/, …); read-only.
	From string
	// Dir is the drr data dir to build: it must exist and hold no drr
	// store; a failed import's leftovers there are cleared.
	Dir string
	// Sample is how many members are compared with their srr lines; 0 means
	// every article. Negative is treated as 0.
	Sample int
	// Workers bounds the parallel member preparation and asset copies; ≤ 0
	// means GOMAXPROCS.
	Workers int
	// Batch is the imported articles per InsertArticles write; ≤ 0 means
	// DefaultBatch.
	Batch int
	// Out receives the text report of a successful import; nil discards it.
	Out io.Writer
	// Engine is passed to engine.Open for the new store: its Mode only.
	Engine engine.Options
	// Now is the import time (a watch rule's fallback since); nil = time.Now.
	Now func() time.Time
	// Seed pins the sample's RNG; 0 picks a random one, printed in the report.
	Seed uint64

	// Test seams (design §2.1, §3.1, §4.3, §5, §8.5).
	afterManifest func(attempt int)
	afterConfig   func(attempt int)
	beforeCopy    func(key string)
	beforeVerify  func(sample []sampled)
	buildHook     func(point string) error
	publishHook   func(after string) error
}

// Run imports the srr store at opt.From into opt.Dir (spec §6): the directory
// protocol of design §2 around the snapshot, the build and the verification.
// It writes the report to opt.Out and returns it. A refusal writes nothing;
// a failure after the leftovers deletion leaves <dir>/.import for inspection.
func Run(ctx context.Context, opt Options) (*Report, error) {
	if opt.Workers <= 0 {
		opt.Workers = runtime.GOMAXPROCS(0)
	}
	if opt.Batch <= 0 {
		opt.Batch = DefaultBatch
	}
	opt.Sample = max(opt.Sample, 0)
	if opt.Out == nil {
		opt.Out = io.Discard
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Seed == 0 {
		var b [8]byte
		_, _ = rand.Read(b[:])
		opt.Seed = binary.LittleEndian.Uint64(b[:]) | 1
	}
	var (
		s     *snapshot
		b     *built
		v     *verification
		times [4]time.Time // snapshot, build, verify, publish start
	)
	times[0] = time.Now()
	warnings, err := runProtocol(opt.Dir, opt.From, protocol{
		preflight: func() error {
			var err error
			s, err = takeSnapshot(opt.From, snapshotSeams{afterManifest: opt.afterManifest, afterConfig: opt.afterConfig})
			times[1] = time.Now()
			return err
		},
		build: func(importDir string) (func() error, error) {
			eopt := opt.Engine
			eopt.Mode = engine.Migrate // the import creates the store (D101)
			st, err := engine.Open(ctx, importDir, eopt)
			if err != nil {
				return nil, fmt.Errorf("create the store in %s: %w", importDir, err)
			}
			b, err = build(ctx, st, opt.From, s, buildOptions{
				batch: opt.Batch, workers: opt.Workers, sample: opt.Sample, seed: opt.Seed,
				now: opt.Now().Unix(), beforeCopy: opt.beforeCopy, hook: opt.buildHook,
			})
			times[2] = time.Now()
			if err == nil {
				v, err = verify(ctx, st, opt.From, s, b, verifyOptions{sample: opt.Sample, beforeVerify: opt.beforeVerify})
			}
			if err == nil && opt.buildHook != nil {
				err = opt.buildHook("verified")
			}
			times[3] = time.Now()
			return st.Close, err
		},
		publishHook: opt.publishHook,
	})
	if err != nil {
		return nil, err
	}
	rep := report(opt, s, b, v, warnings)
	rep.SnapshotTime = times[1].Sub(times[0])
	rep.BuildTime = times[2].Sub(times[1])
	rep.VerifyTime = times[3].Sub(times[2])
	rep.PublishTime = time.Since(times[3])
	if _, err := rep.WriteTo(opt.Out); err != nil {
		return rep, fmt.Errorf("write the report: %w", err)
	}
	return rep, nil
}

// report assembles the Report of a successful import.
func report(opt Options, s *snapshot, b *built, v *verification, publishWarnings []string) *Report {
	r := &Report{
		From: opt.From, Dir: opt.Dir,
		Version: s.root.Version, Manifest: s.root.ManifestNum, RootT: s.root.FetchedAt, Restarts: s.restarts,
		Feeds: len(s.ids), FeedsSeq: -1,
		Lines: b.lines, DataLines: b.dataLines, DeltaLines: b.deltaLines, Imported: b.imported,
		SkippedBelow: b.skippedBelow, SkippedRemoved: b.skippedRemoved,
		DecreasesWalk: b.decWalk.n, DecreasesImported: b.decImported.n,
		FirstDecreasesWalk: b.decWalk.first, FirstDecreasesImported: b.decImported.first,
		ArticlesSeq: int64(s.man.TotalArticles) - 1, FetchedAt: b.stamp,
		Recipes: b.recipes, DedupDays: s.cfg.DedupDays, Rules: v.rules, Hits: v.hits, DroppedRules: s.dropped,
		SeenRows: b.seenRows, SeenDropped: b.seenDropped, FeedStates: b.feedStates,
		KeysCopied: b.keysCopied, BytesCopied: b.bytesCopied, Missing: b.missing,
		Sampled: v.sampled, SampledOf: v.of, Seed: opt.Seed, CheckWarnings: v.checkWarnings,
		AssetsTime: b.assets,
	}
	if n := len(s.ids); n > 0 {
		r.FirstFeed, r.LastFeed, r.FeedsSeq = s.ids[0], s.ids[n-1], s.ids[n-1]
	}
	r.Warnings = append(r.Warnings, s.warnings...)
	if b.stamp != s.root.FetchedAt {
		r.Warnings = append(r.Warnings, fmt.Sprintf("fetched_at is %d, above srr's root t %d: the manifest's fetched_at or an imported a is later (IMP-k)", b.stamp, s.root.FetchedAt))
	}
	r.Warnings = append(r.Warnings, publishWarnings...)
	return r
}
