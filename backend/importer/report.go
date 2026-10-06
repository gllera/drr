package importer

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// Report is what one successful `drr import srr` did (design §5): the
// figures stdout prints, warnings included.
type Report struct {
	From, Dir string
	// Version, Manifest and RootT are the snapshot's root: v, m, t.
	Version, Manifest int
	RootT             int64
	Restarts          int
	// Feeds is the imported feed count, FirstFeed..LastFeed their id range.
	Feeds, FirstFeed, LastFeed int
	// Lines is the walk's total (DataLines + DeltaLines); Imported of them
	// became articles, the rest were skipped.
	Lines, DataLines, DeltaLines, Imported int
	SkippedBelow, SkippedRemoved           int
	// DecreasesWalk counts decreases of `a` along the whole walk (spec §6's
	// metric); DecreasesImported among imported rows (D1's concern). Each
	// list holds the first 20.
	DecreasesWalk, DecreasesImported           int
	FirstDecreasesWalk, FirstDecreasesImported []Decrease
	// ArticlesSeq is the articles sequence (srr's total_art − 1, −1 for
	// none); FeedsSeq the highest imported feed id (−1 for none).
	ArticlesSeq int64
	FeedsSeq    int
	FetchedAt   int64
	Recipes     int
	DedupDays   int
	Rules       int
	Hits        int64
	// DroppedRules names the watch rules dropped for having only a pattern
	// or only a floor (each also has a warning).
	DroppedRules []string
	SeenRows     int
	SeenDropped  int
	FeedStates   int
	KeysCopied   int
	BytesCopied  int64
	// Missing lists every reference to a key whose file was missing at copy
	// time, per article.
	Missing       []MissingAsset
	Sampled       int
	SampledOf     int
	Seed          uint64
	CheckWarnings int
	// Warnings are the pre-flight's and the publish's non-fatal findings.
	Warnings []string

	SnapshotTime, BuildTime, AssetsTime, VerifyTime, PublishTime time.Duration
}

// WriteTo prints the report as text (design §5).
func (r *Report) WriteTo(w io.Writer) (int64, error) {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("drr import srr: %s (v%d, m=%d, t=%d) → %s", r.From, r.Version, r.Manifest, r.RootT, r.Dir)
	p("  snapshot   %d restarts", r.Restarts)
	if r.Feeds > 0 {
		p("  feeds      %d (ids %d–%d)", r.Feeds, r.FirstFeed, r.LastFeed)
	} else {
		p("  feeds      0")
	}
	p("  articles   %d of %d lines (data %d, deltas %d); skipped: %d below add_idx, %d of removed feeds;",
		r.Imported, r.Lines, r.DataLines, r.DeltaLines, r.SkippedBelow, r.SkippedRemoved)
	p("             a decreases: %d along the walk, %d among imported rows", r.DecreasesWalk, r.DecreasesImported)
	for _, d := range r.FirstDecreasesWalk {
		p("             walk: chron %d has a = %d below the previous line's %d", d.Chron, d.A, d.Prev)
	}
	for _, d := range r.FirstDecreasesImported {
		p("             imported: article %d has a = %d below the previous imported row's %d", d.Chron, d.A, d.Prev)
	}
	p("  sequences  articles %d, feeds %d; fetched_at %d", r.ArticlesSeq, r.FeedsSeq, r.FetchedAt)
	p("  recipes    %d; store dedup default %s", r.Recipes, dedupText(r.DedupDays))
	dropped := "none"
	if len(r.DroppedRules) > 0 {
		dropped = strings.Join(r.DroppedRules, ", ")
	}
	p("  watch      %d rules (%d hits); dropped: %s", r.Rules, r.Hits, dropped)
	p("  seen       %d rows (%d of absent feeds dropped); %d feeds with etag/last_modified/bg", r.SeenRows, r.SeenDropped, r.FeedStates)
	p("  assets     %d keys copied (%d bytes); %d missing", r.KeysCopied, r.BytesCopied, len(r.Missing))
	for _, m := range r.Missing {
		p("             missing: article %d (feed %d) references %s", m.ID, m.Feed, m.Key)
	}
	p("  verify     counts OK; %d of %d members equal their srr lines (seed %#x); store check OK (%d warnings)",
		r.Sampled, r.SampledOf, r.Seed, r.CheckWarnings)
	for _, w := range r.Warnings {
		p("  warning    %s", w)
	}
	p("  time       snapshot %.1fs  build %.1fs (assets %.1fs)  verify %.1fs  publish %.1fs",
		r.SnapshotTime.Seconds(), r.BuildTime.Seconds(), r.AssetsTime.Seconds(), r.VerifyTime.Seconds(), r.PublishTime.Seconds())
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}

func dedupText(d int) string {
	if d == 0 {
		return "unset (30 days)"
	}
	return fmt.Sprintf("%d days", d)
}
